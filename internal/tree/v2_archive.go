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

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

// PrepareZIPV2 checks directory boundaries before the HTTP response starts.
// A ZIP exported for a subtree can then be imported at the same boundary.
func (x *Tx) PrepareZIPV2(dir string) (func(io.Writer) error, error) {
	rows, err := x.Scan(dir, "", 0)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.Symlink != "" && !packfs.SafeSymlink(dir, row.Path, row.Symlink) {
			return nil, Bad
		}
	}
	return func(w io.Writer) error { return x.WriteZIP(w, dir, rows) }, nil
}

func (x *Tx) readZipV2(key string, p packfs.Part, dir string, replace bool) error {
	r, _, err := x.DB.Get(x.ctx, x.Key(key), 0, -1)
	if err != nil {
		return err
	}
	defer r.Close()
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
	return x.unpackV2(f, n, key, dir, replace)
}

// Unpack a portable directory ZIP. This also accepts empty directories,
// safe symlinks and large members. The native small-file pack reader retains
// its tighter bounds and parallel verification.
func (x *Tx) unpackV2(src io.ReaderAt, n int64, key, dir string, replace bool) error {
	z, err := zip.NewReader(src, n)
	if err != nil {
		return Bad
	}
	packfs.RegisterFastFlate(z)
	if len(z.File) > packfs.MaxFiles+packfs.MaxDirectories {
		return packfs.TooLarge
	}
	if err := x.directoryV2(dir, replace); err != nil {
		return err
	}
	seen := make(map[string]bool, len(z.File))
	var total uint64
	h, checksum := sha256.New(), crc32.NewIEEE()
	digests := io.MultiWriter(h, checksum)
	scratch := make([]byte, 64<<10)
	for _, member := range z.File {
		if err := x.ctx.Err(); err != nil {
			return err
		}
		name := member.Name
		mode := member.Mode()
		if mode.IsDir() {
			name = strings.TrimSuffix(name, "/")
		}
		if !packfs.Valid("/"+name) || name == "" {
			return Bad
		}
		p := path.Join(dir, name)
		if !packfs.Valid(p) || seen[p] {
			return Bad
		}
		seen[p] = true
		if member.UncompressedSize64 > 64<<30-total {
			return packfs.TooLarge
		}
		total += member.UncompressedSize64
		v := Entry{File: packfs.File{Path: p}}
		switch {
		case mode.IsDir():
			if member.UncompressedSize64 != 0 || member.CRC32 != 0 {
				return Bad
			}
			v.Directory = true
		case mode&fs.ModeSymlink != 0:
			target, err := zipLinkV2(member)
			if err != nil || !packfs.SafeSymlink(dir, p, target) {
				return Bad
			}
			v.Symlink, v.Digest = target, packfs.Hash([]byte(target))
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
			length, err := io.CopyBuffer(digests, &zipMemberReader{x, io.LimitReader(r, v.Size+1)}, scratch)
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
		if err := x.Set(v); err != nil {
			return err
		}
	}
	return nil
}

func zipLinkV2(f *zip.File) (string, error) {
	if f.UncompressedSize64 > 2048 || f.Method != zip.Deflate && f.Method != zip.Store {
		return "", Bad
	}
	r, err := f.Open()
	if err != nil {
		return "", Bad
	}
	defer r.Close()
	buf, err := io.ReadAll(io.LimitReader(r, 2049))
	if err != nil || uint64(len(buf)) != f.UncompressedSize64 || crc32.ChecksumIEEE(buf) != f.CRC32 {
		return "", Bad
	}
	return string(buf), nil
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
