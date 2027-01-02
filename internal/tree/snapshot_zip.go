package tree

import (
	"archive/zip"
	"io"
	"io/fs"
	"strings"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/codec"
)

// WriteSnapshot writes a complete, verified ZIP of a staged or pinned view.
// The caller must discard the output on error. Read immutable pages in bounded
// batches and use a private cache so a warm server cannot hide damaged data.
func (x *Tx) WriteSnapshot(w io.Writer) error {
	tree := *x.Tree
	tree.Cache = NewCache(8 << 20)
	tx := *x
	tx.Tree = &tree
	z := zip.NewWriter(w)
	check := newContentCheck(x.ctx)
	var scan pageScan
	windows := checkedWindows{parallel: true}
	visit := func(v Entry, raw []byte) error { return check.snapshotMember(&tx, z, v, raw) }
	var last string
	var total Counts
	var remaining int64 = 64 << 30 // Same decoded byte limit as unpackZIP.
	for i, page := range tx.Pages {
		if err := x.ctx.Err(); err != nil {
			return err
		}
		if page.dirty || page.Key == "" {
			return errMetadata
		}
		rows, err := scan.next(&tx, tx.Pages[i:])
		if err != nil {
			return err
		}
		lastPath := rows[len(rows)-1].Path
		if !page.matches(rows[0].Path, lastPath) || rows[0].Path <= last {
			return errMetadata
		}
		last = lastPath
		for _, v := range rows {
			if v.Directory {
				total.Directories++
			} else {
				total.Files++
			}
			remaining -= v.Size + int64(len(v.Symlink))
			if remaining < 0 || total.Files > api.MaxFiles || total.Directories > api.MaxDirectories {
				return api.TooLarge
			}
			if sum, linked := strings.CutPrefix(selectionSegment(v).Key, sourcePrefix); linked && (!tx.Head.Linked || !ValidSource(sum, tx.SourceZIPs[sum])) {
				return errMetadata
			}
		}
		if err := windows.add(&tx, rows, visit); err != nil {
			return err
		}
	}
	if err := windows.flush(&tx, visit); err != nil {
		return err
	}
	if tx.Counts != nil && total != *tx.Counts {
		return errMetadata
	}
	if err := x.ctx.Err(); err != nil {
		return err
	}
	return z.Close()
}

func (c *contentCheck) snapshotMember(x *Tx, z *zip.Writer, v Entry, raw []byte) error {
	h := rawHeader("/", v)
	switch {
	case v.Symlink != "":
		// decodeEntries checked the target, scope and digest.
		h.SetMode(fs.ModeSymlink | 0777)
		dst, err := z.CreateHeader(&h)
		if err != nil {
			return err
		}
		_, err = io.WriteString(dst, v.Symlink)
		return err
	case v.Directory:
		_, err := z.CreateHeader(&h)
		return err
	case raw != nil:
		// Reuse the exact encoded bytes we checked. Never reopen the pack
		// between verification and writing the exported member.
		if err := c.file(x, v, raw, nil); err != nil {
			return err
		}
		dst, err := codec.CreateRawZIP(z, &h)
		if err != nil {
			return err
		}
		_, err = dst.Write(raw)
		return err
	default:
		// Direct objects, chunk recipes and large members stream through
		// the verifier and compressor together.
		if v.Size > 0 {
			h.Method = zip.Deflate
		}
		dst, err := z.CreateHeader(&h)
		if err != nil {
			return err
		}
		return c.file(x, v, nil, dst)
	}
}
