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
	return c.scan(x, rows, func(v Entry, raw []byte) error { return c.file(x, v, raw, nil) })
}

// Group nearby pack members for both integrity scans and snapshot exports.
// A non-nil slice holds the exact encoded bytes of one member.
func (c *contentCheck) scan(x *Tx, rows []Entry, visit func(Entry, []byte) error) error {
	sortForZIP(rows)
	for len(rows) > 0 {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		n := 1
		var window []byte
		s := selectionSegment(rows[0])
		if len(rows[0].Data) == 1 && s.Offset > 0 && !blocked(s.Key) && s.Length <= 8<<20 {
			var end int64
			n, end = packWindow(s, rows[1:])
			if end > s.Offset {
				var err error
				window, err = x.readSelection(s.Key, s.Offset, end-s.Offset, nil)
				if err != nil {
					return fmt.Errorf("verify content at revision %s path %q (pack %q): %w", x.ID, rows[0].Path, s.Key, err)
				}
			}
		}
		for _, v := range rows[:n] {
			var raw []byte
			if window != nil {
				part := v.Data[0]
				off := part.Offset - s.Offset
				raw = window[off : off+part.Length]
			}
			if err := visit(v, raw); err != nil {
				return fmt.Errorf("verify content at revision %s path %q: %w", x.ID, v.Path, err)
			}
		}
		rows = rows[n:]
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
