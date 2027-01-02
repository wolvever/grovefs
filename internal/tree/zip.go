package tree

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/codec"
	"github.com/wolvever/packfs/internal/store"
)

// PrepareDirectory checks subtree boundaries before starting a response.
// A framed GET uses Scan's lexical order for regular files. A ZIP still
// carries directories and links for clients without a pinned inventory.
func (x *Tx) PrepareDirectory(dir string, frames bool) (func(io.Writer) error, string, error) {
	rows, err := x.Scan(dir, "", 0)
	if err != nil {
		return nil, "", err
	}
	var files []Entry
	for _, row := range rows {
		if row.Symlink != "" && !api.SafeSymlink(dir, row.Path, row.Symlink) {
			return nil, "", Bad
		}
		if frames && !row.Directory {
			if row.Symlink != "" || len(files) >= api.MaxEntries || row.Size > 32<<10 {
				frames = false
			} else {
				files = append(files, row)
			}
		}
	}
	if frames && len(files) > 0 {
		if stream := x.PrepareSelection(files); stream != nil {
			return stream, api.SelectionMediaType, nil
		}
	}
	return func(w io.Writer) error { return x.WriteZIP(w, dir, rows) }, "application/zip", nil
}

func (x *Tx) importZIP(key string, p api.Part, dir string, replace bool) (err error) {
	r, _, err := x.DB.Get(x.ctx, x.Key(key), 0, -1)
	if err != nil {
		return err
	}
	defer func() { err = finishRead(r, err) }()
	f, err := os.CreateTemp(store.TempDir(x.DB), "packfs-zip-*")
	if err != nil {
		return err
	}
	defer closeTemp(f)
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, p.Size+1))
	if err != nil {
		return err
	}
	if n != p.Size || hex.EncodeToString(h.Sum(nil)) != p.Digest {
		return Bad
	}
	return x.unpackZIP(f, n, key, dir, replace)
}

// Hash writers consume the buffer before Write returns. Each concurrent
// verifier owns one buffer until the whole archive has been checked.
var zipScratch = sync.Pool{New: func() any { return new([64 << 10]byte) }}

// Unpack a portable directory ZIP. This also accepts empty directories,
// safe symlinks and large members. The native small-file pack reader retains
// its tighter bounds and parallel verification.
func (x *Tx) unpackZIP(src io.ReaderAt, n int64, key, dir string, replace bool) error {
	z, err := zip.NewReader(src, n)
	if err != nil {
		return Bad
	}
	codec.RegisterFastFlate(z)
	if x.replay.inline != nil {
		x.replay.members = len(z.File)
	}
	if len(z.File) > api.MaxFiles+api.MaxDirectories {
		return api.TooLarge
	}
	if err := x.prepareDirectory(dir, replace); err != nil {
		return err
	}
	seen := make(map[string]bool, len(z.File))
	var total uint64
	h, checksum := sha256.New(), crc32.NewIEEE()
	digests := io.MultiWriter(h, checksum)
	scratch := zipScratch.Get().(*[64 << 10]byte)
	defer zipScratch.Put(scratch)
	for _, member := range z.File {
		if err := x.ctx.Err(); err != nil {
			return err
		}
		name := member.Name
		mode := member.Mode()
		if mode.IsDir() {
			name = strings.TrimSuffix(name, "/")
		}
		if !api.Valid("/"+name) || name == "" {
			return Bad
		}
		p := path.Join(dir, name)
		if !api.Valid(p) || seen[p] {
			return Bad
		}
		seen[p] = true
		if member.UncompressedSize64 > 64<<30-total {
			return api.TooLarge
		}
		total += member.UncompressedSize64
		v := Entry{File: api.File{Path: p}}
		switch {
		case mode.IsDir():
			if member.UncompressedSize64 != 0 || member.CRC32 != 0 {
				return Bad
			}
			v.Directory = true
		case mode&fs.ModeSymlink != 0:
			target, err := codec.ZIPLink(member)
			if err != nil || !api.SafeSymlink(dir, p, target) {
				return Bad
			}
			v.Symlink, v.Digest = target, api.Hash([]byte(target))
		case mode.IsRegular():
			if member.Method != zip.Deflate && member.Method != zip.Store {
				return Bad
			}
			off, err := member.DataOffset()
			if err != nil || off <= 0 || off > n || member.CompressedSize64 > uint64(n-off) {
				return Bad
			}
			v.Size = int64(member.UncompressedSize64)
			v.Executable = mode&0111 != 0
			r, err := member.Open()
			if err != nil {
				return Bad
			}
			h.Reset()
			checksum.Reset()
			length, err := io.CopyBuffer(digests, &zipMemberReader{x, io.LimitReader(r, v.Size+1)}, scratch[:])
			_ = r.Close()
			if cancelErr := x.ctx.Err(); cancelErr != nil {
				return cancelErr
			}
			if err != nil || length != v.Size || checksum.Sum32() != member.CRC32 {
				return Bad
			}
			v.Digest, v.CRC = hex.EncodeToString(h.Sum(nil)), member.CRC32
			if v.Size != 0 {
				v.Data = []Segment{{
					Key: key, Offset: off, Length: int64(member.CompressedSize64), Method: member.Method, PackBytes: n,
				}}
			}
		default:
			return Bad
		}
		// A replayed merge may contain unchanged donors. Keep their
		// verified new ranges so a rebuild preserves the compact layout.
		if err := x.set(v, x.rebuilding != nil && !replace); err != nil {
			return err
		}
	}
	return nil
}

type zipMemberReader struct {
	tx *Tx
	r  io.Reader
}

func (r *zipMemberReader) Read(p []byte) (int, error) {
	if err := r.tx.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
