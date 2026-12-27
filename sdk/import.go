package packfs

import (
	"archive/zip"
	"context"
	"errors"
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
	if o.Pull || o.Prepared != nil || !Valid(remote) || o.PartMiB != 0 && (o.PartMiB < 5 || o.PartMiB > 64) {
		return empty, Invalid
	}
	entries, err := zipEntries(ctx, z.File, remote, o.Exclude)
	if err != nil {
		return empty, err
	}
	// Multipart uploads need random access for part retries. Stage only
	// large entries and never use an archive name as a local path.
	var dir string
	for i := range entries {
		v := &entries[i]
		if v.Directory || v.Size <= SmallFile {
			continue
		}
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		if dir == "" {
			dir, err = os.MkdirTemp("", "packfs-import-")
			if err != nil {
				return empty, err
			}
			defer os.RemoveAll(dir)
		}
		v.local, err = stageBlob(dir, v.archive)
		if err != nil {
			return empty, err
		}
	}
	items, err := inspectEntries(ctx, entries, o)
	if err != nil {
		return empty, err
	}
	o.Prepared = &Inventory{local: local, remote: remote, items: items}
	return c.Sync(ctx, local, remote, o)
}

// Include implicit directories. Check the complete selection before reading data.
func zipEntries(ctx context.Context, files []*zip.File, remote string, exclude func(string) bool) ([]item, error) {
	entries := []item{{File: File{Path: remote, Directory: true}}}
	// True marks a directory, false a file. An absent key has no entry.
	dirs := map[string]bool{remote: true}
	var count, explicitDirs int
	var total uint64
entries:
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := strings.TrimSuffix(f.Name, "/")
		if name == "" || !Valid("/"+name) || !filepath.IsLocal(filepath.FromSlash(name)) {
			return nil, Invalid
		}
		if exclude != nil {
			for p := name; p != "."; p = path.Dir(p) {
				if exclude(p) {
					continue entries
				}
			}
		}
		full := path.Join(remote, name)
		if !Valid(full) {
			return nil, Invalid
		}
		if f.UncompressedSize64 > 64<<30-total {
			return nil, TooLarge
		}
		total += f.UncompressedSize64
		if f.Mode().IsDir() {
			explicitDirs++
			if explicitDirs > MaxDirectories {
				return nil, TooManyDirs
			}
		} else {
			if !f.Mode().IsRegular() {
				return nil, Invalid
			}
			if _, exists := dirs[full]; exists {
				return nil, Invalid
			}
			count++
			if count > MaxFiles {
				return nil, TooManyFiles
			}
			dirs[full] = false
			entries = append(entries, item{File: File{Path: full, Size: int64(f.UncompressedSize64), Executable: f.Mode()&0111 != 0}, archive: f})
			full = path.Dir(full)
		}
		for ; full != remote; full = path.Dir(full) {
			if dir, ok := dirs[full]; ok {
				if !dir {
					return nil, Invalid
				}
				break
			}
			if len(entries)-count > MaxDirectories {
				return nil, TooManyDirs
			}
			dirs[full] = true
			entries = append(entries, item{File: File{Path: full, Directory: true}})
		}
	}
	return entries, nil
}

func stageBlob(dir string, f *zip.File) (string, error) {
	r, err := f.Open()
	if err != nil {
		return "", err
	}
	defer r.Close()
	w, err := os.CreateTemp(dir, "blob-")
	if err != nil {
		return "", err
	}
	n, err := io.Copy(w, io.LimitReader(r, int64(f.UncompressedSize64)+1))
	if err = errors.Join(err, w.Close()); err != nil {
		return "", err
	}
	if n != int64(f.UncompressedSize64) {
		return "", Invalid
	}
	return w.Name(), nil
}
