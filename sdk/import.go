package packfs

import (
	"archive/zip"
	"context"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/wolvever/packfs/internal/codec"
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
	codec.RegisterFastFlate(&z.Reader)
	if o.Pull || o.Prepared != nil || !Valid(remote) || o.PartMiB != 0 && (o.PartMiB < 5 || o.PartMiB > 64) {
		return empty, Invalid
	}
	entries, skipped, err := zipEntries(ctx, z.File, remote, o.Exclude)
	if err != nil {
		return empty, err
	}
	// Multipart uploads need random access for part retries. Stage only
	// large entries and never use an archive name as a local path.
	var dir string
	tempBase := sdkTempDir(o.CacheDir)
	for i := range entries {
		v := &entries[i]
		if v.Directory || v.Symlink != "" || v.Size <= SmallFile {
			continue
		}
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		if dir == "" {
			dir, err = os.MkdirTemp(tempBase, "packfs-import-")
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
	o.Prepared = &Inventory{local: local, remote: remote, items: items, Skipped: skipped}
	return c.Sync(ctx, local, remote, o)
}

// Include implicit directories. Check the complete selection before reading data.
func zipEntries(ctx context.Context, files []*zip.File, remote string, exclude func(string) bool) ([]item, int, error) {
	entries := []item{{File: File{Path: remote, Directory: true}}}
	// A member can declare its parent directory after the first child,
	// but an explicit directory entry must occur only once.
	const (
		implicitDir = iota + 1
		explicitDir
		regular
	)
	dirs := map[string]uint8{remote: explicitDir}
	var count, skipped int
	var total uint64
entries:
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, skipped, err
		}
		name := strings.TrimSuffix(f.Name, "/")
		if name == "" || !Valid("/"+name) || !filepath.IsLocal(filepath.FromSlash(name)) {
			return nil, skipped, Invalid
		}
		if exclude != nil {
			for p := name; p != "."; p = path.Dir(p) {
				if exclude(p) {
					skipped++
					continue entries
				}
			}
		}
		full := path.Join(remote, name)
		if !Valid(full) {
			return nil, skipped, Invalid
		}
		if f.UncompressedSize64 > 64<<30-total {
			return nil, skipped, TooLarge
		}
		total += f.UncompressedSize64
		mode := f.Mode()
		if mode.IsDir() {
			if dirs[full] == explicitDir || f.UncompressedSize64 != 0 || f.CRC32 != 0 {
				return nil, skipped, Invalid
			}
		} else {
			if dirs[full] != 0 {
				return nil, skipped, Invalid
			}
			count++
			if count > MaxFiles {
				return nil, skipped, TooManyFiles
			}
			v := File{Path: full}
			switch {
			case mode&os.ModeSymlink != 0:
				target, err := codec.ZIPLink(f)
				if err != nil || !SafeSymlink(remote, full, target) {
					return nil, skipped, Invalid
				}
				v.Symlink, v.Digest = target, Hash([]byte(target))
			case mode.IsRegular() && (f.Method == zip.Deflate || f.Method == zip.Store):
				v.Size, v.Executable = int64(f.UncompressedSize64), mode&0111 != 0
			default:
				return nil, skipped, Invalid
			}
			dirs[full] = regular
			entries = append(entries, item{File: v, archive: f})
		}
		parent := full
		if !mode.IsDir() {
			parent = path.Dir(full)
		}
		for ; parent != remote; parent = path.Dir(parent) {
			if kind := dirs[parent]; kind != 0 {
				if kind == regular {
					return nil, skipped, Invalid
				}
				break
			}
			if len(entries)-count > MaxDirectories {
				return nil, skipped, TooManyDirs
			}
			dirs[parent] = implicitDir
			entries = append(entries, item{File: File{Path: parent, Directory: true}})
		}
		if mode.IsDir() {
			dirs[full] = explicitDir
		}
	}
	return entries, skipped, nil
}

// archive/zip skips the checksum when a member without a data descriptor
// declares a zero CRC. The server checks that case too.
func openMember(f *zip.File) (io.ReadCloser, error) {
	r, err := f.Open()
	if err != nil || f.CRC32 != 0 || f.UncompressedSize64 == 0 || f.Flags&8 != 0 {
		return r, err
	}
	return &zeroCRCReader{ReadCloser: r}, nil
}

type zeroCRCReader struct {
	io.ReadCloser
	sum uint32
}

func (r *zeroCRCReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.sum = crc32.Update(r.sum, crc32.IEEETable, p[:n])
	if err == io.EOF && r.sum != 0 {
		err = zip.ErrChecksum
	}
	return n, err
}

func stageBlob(dir string, f *zip.File) (string, error) {
	r, err := openMember(f)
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
