package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"

	"github.com/wolvever/packfs/internal/codec"
)

// CheckContent reads the logical bytes of every retained file. Use a private
// cache for shared recipes and chunk packs. A warm server cache could hide
// damage to the underlying objects.
func (t Tree) CheckContent(ctx context.Context) error {
	return t.CheckAgainst(ctx, nil, true)
}

func newContentCheck(ctx context.Context) *contentCheck {
	return &contentCheck{
		ctx: ctx, seen: make(map[contentRef]bool), sha: sha256.New(), crc: crc32.NewIEEE(),
	}
}

// Only identical physical ranges with identical expectations can share a
// check. Equal digests at two different locations require two reads.
type contentRef struct {
	key, digest                     string
	offset, length, size, packBytes int64
	method                          uint16
	crc                             uint32
}

type contentCheck struct {
	ctx     context.Context
	seen    map[contentRef]bool
	sha     hash.Hash
	crc     hash.Hash32
	left    int64
	scratch [32 << 10]byte
}

func (c *contentCheck) Write(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	if int64(len(p)) > c.left {
		return 0, errors.New("content longer than expected")
	}
	c.left -= int64(len(p))
	c.sha.Write(p)
	return c.crc.Write(p)
}

func (c *contentCheck) page(x *Tx, entries []Entry) error {
	rows := make([]Entry, 0, len(entries))
	for _, v := range entries {
		if v.Directory || v.Symlink != "" {
			continue
		}
		if len(v.Data) == 1 {
			s := v.Data[0]
			ref := contentRef{s.Key, v.Digest, s.Offset, s.Length, v.Size, s.PackBytes, s.Method, v.CRC}
			if c.seen[ref] {
				continue
			}
			// Bound the deduplication index independently of retention.
			if len(c.seen) == 64<<10 {
				clear(c.seen)
			}
			c.seen[ref] = true
		}
		rows = append(rows, v)
	}
	var windows checkedWindows
	visit := func(v Entry, raw []byte) error { return c.file(x, v, raw, nil) }
	if err := windows.add(x, rows, visit); err != nil {
		return err
	}
	return windows.flush(x, visit)
}

// A ZIP pack can cover several metadata pages. Join adjacent or overlapping
// reads while retaining the exact per-page member order used by older writers.
// Never merge more than four windows or fetch a span larger than 8 MiB.
type checkedWindows struct {
	parallel   bool
	parts      [4][]Entry
	count      int
	key        string
	start, end int64
}

func (w *checkedWindows) add(x *Tx, rows []Entry, visit func(Entry, []byte) error) error {
	sortForZIP(rows)
	var batch packBatch
	for len(rows) > 0 {
		if err := x.ctx.Err(); err != nil {
			return err
		}
		s := selectionSegment(rows[0])
		n, end := 1, s.Offset
		if len(rows[0].Data) == 1 && s.Offset > 0 && !blocked(s.Key) && s.Length <= 8<<20 {
			n, end = packWindow(s, rows[1:])
		}
		if w.count != 0 {
			lo, hi := min(w.start, s.Offset), max(w.end, end)
			gap := hi - lo - (w.end - w.start) - (end - s.Offset)
			// Cross only small ZIP headers. Do not broaden sparse reads.
			if w.count == len(w.parts) || end == s.Offset || w.key != s.Key || hi-lo > 8<<20 || gap > 512 || gap > (w.end-w.start)/8 {
				if err := w.flush(x, visit); err != nil {
					return err
				}
			} else {
				w.start, w.end = lo, hi
			}
		}
		if end == s.Offset {
			for _, v := range rows[:n] {
				if err := visit(v, nil); err != nil {
					return memberError(x, v, err)
				}
			}
		} else {
			if w.parallel && w.count == 0 {
				data, err := batch.take(x, rows, n, end, true)
				if err != nil {
					return fmt.Errorf("read packs at revision %s: %w", x.ID, err)
				}
				if data != nil {
					if err := visitRange(x, rows[:n], data, s.Offset, visit); err != nil {
						return err
					}
					rows = rows[n:]
					continue
				}
			}
			if w.count == 0 {
				w.start, w.end, w.key = s.Offset, end, s.Key
			}
			w.parts[w.count] = rows[:n]
			w.count++
		}
		rows = rows[n:]
	}
	return nil
}

func memberError(x *Tx, v Entry, err error) error {
	return fmt.Errorf("verify content at revision %s path %q: %w", x.ID, v.Path, err)
}

func (w *checkedWindows) flush(x *Tx, visit func(Entry, []byte) error) error {
	if w.count == 0 {
		return nil
	}
	data, err := x.readSelection(w.key, w.start, w.end-w.start, nil)
	if err != nil {
		return fmt.Errorf("verify content at revision %s path %q (pack %q): %w", x.ID, w.parts[0][0].Path, w.key, err)
	}
	for _, rows := range w.parts[:w.count] {
		if err := visitRange(x, rows, data, w.start, visit); err != nil {
			return err
		}
	}
	*w = checkedWindows{parallel: w.parallel}
	return nil
}

func visitRange(x *Tx, rows []Entry, data []byte, start int64, visit func(Entry, []byte) error) error {
	for _, v := range rows {
		part := v.Data[0]
		off := part.Offset - start
		if err := visit(v, data[off:off+part.Length]); err != nil {
			return memberError(x, v, err)
		}
	}
	return nil
}

func (c *contentCheck) file(x *Tx, v Entry, raw []byte, out io.Writer) error {
	c.sha.Reset()
	c.crc.Reset()
	c.left = v.Size
	var dst io.Writer = c
	if out != nil {
		dst = io.MultiWriter(c, out)
	}
	s := selectionSegment(v)
	switch {
	case wholeObject(v):
		// A direct download exposes the whole object, including any extra
		// bytes beyond the recorded size. Read to EOF on this path.
		r, _, err := x.DB.Get(c.ctx, x.Key(s.Key), 0, -1)
		if err != nil {
			return err
		}
		_, err = io.CopyBuffer(dst, r, c.scratch[:])
		if err = finishRead(r, err); err != nil {
			return err
		}
	case raw == nil:
		if err := x.readFile(dst, v); err != nil {
			return err
		}
	default:
		if s.Method == zip.Deflate {
			r := codec.OpenFlate(bytes.NewReader(raw))
			defer r.Close()
			if _, err := io.CopyBuffer(dst, r, c.scratch[:]); err != nil {
				return err
			}
		} else if _, err := dst.Write(raw); err != nil {
			return err
		}
	}
	if c.left != 0 || hex.EncodeToString(c.sha.Sum(nil)) != v.Digest || c.crc.Sum32() != v.CRC {
		return errors.New("file size, SHA-256 or CRC32 mismatch")
	}
	return nil
}
