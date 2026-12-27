package packfs

import (
	"archive/zip"
	"context"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Import accepts an exported file tree or ZIP. Old provider IDs, metadata,
// and history have no meaning in this namespace.
func (c *Client) Import(ctx context.Context, local, remote string, o Options) (Plan, error) {
	var empty Plan
	st, e := os.Stat(local)
	if e != nil {
		return empty, e
	}
	if st.IsDir() {
		return c.Sync(ctx, local, remote, o)
	}
	z, e := zip.OpenReader(local)
	if e != nil {
		return empty, e
	}
	defer z.Close()
	// Count only the selected paths. An excluded dependency tree must not
	// consume the file budget or take space in the extraction directory.
	count, dirs := 0, 0
	selected := make([]*zip.File, 0, min(len(z.File), MaxFiles))
	var total uint64
entries:
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		if name == "" || !Valid("/"+name) || !filepath.IsLocal(filepath.FromSlash(name)) {
			return empty, Invalid
		}
		if o.Exclude != nil {
			for p := name; p != "."; p = path.Dir(p) {
				if o.Exclude(p) {
					continue entries
				}
			}
		}
		if f.FileInfo().IsDir() {
			if dirs++; dirs > MaxDirectories {
				return empty, TooManyDirs
			}
		} else if count++; count > MaxFiles {
			return empty, TooManyFiles
		}
		if f.UncompressedSize64 > 64<<30-total {
			return empty, TooLarge
		}
		total += f.UncompressedSize64
		selected = append(selected, f)
	}
	dir, e := os.MkdirTemp("", "packfs-import-")
	if e != nil {
		return empty, e
	}
	defer os.RemoveAll(dir)
	for _, f := range selected {
		name := strings.TrimSuffix(f.Name, "/")
		dest := filepath.Join(dir, filepath.FromSlash(name))
		if f.FileInfo().IsDir() {
			if e = os.MkdirAll(dest, 0755); e != nil {
				return empty, e
			}
			continue
		}
		if !f.Mode().IsRegular() {
			return empty, Invalid
		}
		if e = os.MkdirAll(filepath.Dir(dest), 0755); e != nil {
			return empty, e
		}
		r, e := f.Open()
		if e != nil {
			return empty, e
		}
		w, e := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600|f.Mode().Perm()&0111)
		if e != nil {
			r.Close()
			return empty, e
		}
		n, e := io.Copy(w, io.LimitReader(r, int64(f.UncompressedSize64)+1))
		r.Close()
		if err := w.Close(); e == nil {
			e = err
		}
		if e != nil {
			return empty, e
		}
		if n != int64(f.UncompressedSize64) {
			return empty, Invalid
		}
	}
	return c.Sync(ctx, dir, remote, o)
}
