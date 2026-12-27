package packfs

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Writes stay below the selected root. Do not follow an existing symlink
// during a delete or silently replace a tree with a file.
func (c *Client) pull(ctx context.Context, local, remote, rev string, src map[string]item, changed, remove []string, plan *Plan, allowFull bool) error {
	dir := local
	if !src[remote].Directory {
		dir = filepath.Dir(local)
	}
	if e := os.MkdirAll(dir, 0755); e != nil {
		return e
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return e
	}
	defer root.Close()
	relative := func(k string) string {
		if k == remote && !src[k].Directory {
			return filepath.Base(local)
		}
		if k == remote {
			return "."
		}
		return filepath.FromSlash(strings.TrimPrefix(strings.TrimPrefix(k, remote), "/"))
	}
	want := map[string]bool{}
	for _, k := range changed {
		rel := relative(k)
		if !filepath.IsLocal(rel) {
			return Invalid
		}
		if src[k].Directory {
			if rel != "." {
				if e = root.MkdirAll(rel, 0755); e != nil {
					return e
				}
			}
		} else {
			want[k] = true
		}
	}
	write := func(k string, copyTo func(io.Writer) error) error {
		v, ok := src[k]
		if !ok || !want[k] {
			return Invalid
		}
		name := relative(k)
		tmp := name + ".packfs-" + Token()
		f, e := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		defer root.Remove(tmp)
		h := sha256.New()
		e = copyTo(io.MultiWriter(f, h))
		if err := f.Close(); e == nil {
			e = err
		}
		if e != nil {
			return e
		}
		if hex.EncodeToString(h.Sum(nil)) != v.Digest {
			return errors.New("download checksum mismatch")
		}
		mode := fs.FileMode(0644)
		if v.Executable {
			mode = 0755
		}
		if e = root.Chmod(tmp, mode); e != nil {
			return e
		}
		if e = root.Rename(tmp, name); e != nil {
			return e
		}
		delete(want, k)
		return nil
	}
	var skipped int64
	for k, f := range src {
		if !f.Directory && !want[k] {
			skipped += f.Size
		}
	}
	full := allowFull && len(want) > 8 && len(want)*4 >= len(src) && skipped <= plan.Bytes && (skipped == 0 || skipped <= 8<<20)
	// Keep large objects on their signed data path even in a mixed directory.
	if remote != "/" || !strings.HasPrefix(rev, "arc-") || !full {
		for k := range want {
			if src[k].Size <= SmallFile {
				continue
			}
			if e = write(k, func(w io.Writer) error { return c.Download(ctx, k, rev, false, w) }); e != nil {
				return e
			}
			plan.Sent += src[k].Size
			full = false
		}
	}
	if full || len(want) >= 3 {
		f, e := os.CreateTemp("", "packfs-*.zip")
		if e != nil {
			return e
		}
		defer os.Remove(f.Name())
		defer f.Close()
		var names []string
		if !full {
			for k := range want {
				names = append(names, k)
			}
			slices.Sort(names)
		}
		for {
			if e = f.Truncate(0); e != nil {
				return e
			}
			if _, e = f.Seek(0, 0); e != nil {
				return e
			}
			if full {
				e = c.Download(ctx, remote, rev, true, f)
			} else {
				n := min(len(names), MaxEntries)
				for n > 1 && len(names[n-1])*n > 1<<20 {
					n /= 2
				}
				n = min(n, 1024)
				e = c.DownloadSelection(ctx, Selection{remote, rev, names[:n]}, f)
				names = names[n:]
			}
			if e != nil {
				return e
			}
			n, e := f.Seek(0, io.SeekEnd)
			if e != nil {
				return e
			}
			plan.Sent += n
			z, e := zip.NewReader(f, n)
			if e != nil {
				return e
			}
			for _, v := range z.File {
				k := path.Join(remote, v.Name)
				if !want[k] {
					continue
				}
				e = write(k, func(w io.Writer) error {
					r, e := v.Open()
					if e != nil {
						return e
					}
					defer r.Close()
					_, e = io.Copy(w, io.LimitReader(r, src[k].Size+1))
					return e
				})
				if e != nil {
					return e
				}
			}
			if len(names) == 0 {
				break
			}
		}
		if len(want) > 0 {
			return io.ErrUnexpectedEOF
		}
	} else {
		for k := range want {
			if e = write(k, func(w io.Writer) error {
				return c.stream(ctx, k, rev, false, w)
			}); e != nil {
				return e
			}
			plan.Sent += src[k].Size
		}
	}
	slices.Reverse(remove)
	for _, k := range remove {
		if k == remote {
			return Invalid
		}
		if e = root.Remove(relative(k)); e != nil && !errors.Is(e, fs.ErrNotExist) {
			return e
		}
	}
	return nil
}
