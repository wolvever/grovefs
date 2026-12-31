package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// CheckOutputDir checks an existing output directory, or the parent of a
// new one. Compare file identities to catch aliases on case-insensitive disks.
func (t Tree) CheckOutputDir(dir string) error {
	disk, ok := t.DB.(store.Disk)
	if !ok {
		return nil
	}
	root, err := os.Stat(string(disk))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	path, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	for {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if os.SameFile(info, root) {
			return errors.New("use an output directory outside the disk store")
		}
		if filepath.Dir(path) == path {
			return nil
		}
		path = filepath.Dir(path)
	}
}

type salvageRow struct {
	Object  string `json:"object"`
	SHA256  string `json:"sha256,omitempty"`
	Bytes   int64  `json:"bytes"`
	Index   *int   `json:"index,omitempty"`
	Hint    string `json:"hint,omitempty"`
	Frames  int    `json:"physicalFrames,omitempty"`
	Skipped string `json:"skipped,omitempty"`
}

type salvageRun struct {
	ctx       context.Context
	folder    string
	log       *json.Encoder
	entries   int
	remaining int64
	scratch   []byte
}

// Salvage preserves opaque objects first. ZIP names and frame order are
// hints only. A failed scan leaves partial results without inventory.jsonl.
func (t Tree) Salvage(ctx context.Context, out string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	prefix := t.Key("uploads/")
	if disk, ok := t.DB.(store.Disk); ok {
		// WalkDir skips symlink children, but it follows symlinks in an
		// ancestor of the walk root. Require a real uploads directory.
		root, err := filepath.EvalSymlinks(string(disk))
		if err != nil {
			return err
		}
		path := filepath.Join(root, filepath.FromSlash(prefix))
		actual, err := filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
		if actual != path {
			return errors.New("unexpected link in disk prefix")
		}
	}
	out = filepath.Clean(out)
	if err := t.CheckOutputDir(filepath.Dir(out)); err != nil {
		return err
	}
	if err := os.Mkdir(out, 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(out, "inventory.partial"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	run := salvageRun{
		ctx: ctx, folder: filepath.Join(out, "by-sha256"), log: json.NewEncoder(f),
		entries: api.MaxFiles, remaining: 1 << 30, scratch: make([]byte, 64<<10),
	}
	if err = os.Mkdir(run.folder, 0700); err != nil {
		return err
	}
	found := false
	err = t.DB.Walk(ctx, prefix, func(k string, _ time.Time) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		key, ok := strings.CutPrefix(k, prefix)
		batch, name, _ := strings.Cut(key, "/")
		if !ok || !revisionID(batch) {
			return Bad
		}
		if name == "plan" || blocked(name) {
			return nil
		}
		if !blockObjectID(strings.TrimSuffix(name, ".blob")) {
			return Bad
		}
		if d, ok := t.DB.(store.Disk); ok {
			info, err := os.Lstat(filepath.Join(string(d), filepath.FromSlash(k)))
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return errors.New("expected a regular disk object")
			}
		}
		r, _, err := t.DB.Get(ctx, k, 0, -1)
		if err != nil {
			return err
		}
		row := salvageRow{Object: key}
		err = run.save(r, &row, nil)
		if e := r.Close(); err == nil {
			err = e
		}
		if err != nil {
			return err
		}
		found = true
		return run.inspect(row)
	})
	if err != nil {
		return err
	}
	if !found {
		return errors.New("no payload objects found")
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(out, "inventory.jsonl"))
}

func (s *salvageRun) save(r io.Reader, row *salvageRow, member *zip.File) error {
	f, err := os.CreateTemp(s.folder, "candidate-")
	if err != nil {
		return err
	}
	defer closeTemp(f)
	h := sha256.New()
	crc := crc32.NewIEEE()
	if member != nil {
		r = io.TeeReader(io.LimitReader(r, int64(member.UncompressedSize64)+1), crc)
	}
	row.Bytes, err = io.CopyBuffer(io.MultiWriter(h, f), &zipMemberReader{&Tx{ctx: s.ctx}, r}, s.scratch)
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if member != nil {
		var ioErr *os.PathError
		if errors.As(err, &ioErr) {
			return err
		}
		if err != nil || uint64(row.Bytes) != member.UncompressedSize64 || crc.Sum32() != member.CRC32 {
			row.Skipped = "damaged member"
			return s.log.Encode(row)
		}
	}
	if err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	row.SHA256 = hex.EncodeToString(h.Sum(nil))
	path := filepath.Join(s.folder, row.SHA256)
	if _, err = os.Stat(path); errors.Is(err, os.ErrNotExist) {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return err
	}
	return s.log.Encode(row)
}

func (s *salvageRun) inspect(raw salvageRow) error {
	if raw.Bytes < 4 {
		return nil
	}
	row := salvageRow{Object: raw.Object}
	if raw.Bytes > api.PackLimit {
		row.Skipped = "large object"
		return s.log.Encode(row)
	}
	f, err := os.Open(filepath.Join(s.folder, raw.SHA256))
	if err != nil {
		return err
	}
	defer f.Close()
	var magic [4]byte
	if _, err = f.ReadAt(magic[:], 0); err != nil {
		return err
	}
	switch string(magic[:]) {
	case "\x28\xb5\x2f\xfd":
		data := make([]byte, raw.Bytes)
		if _, err := io.ReadFull(f, data); err != nil {
			return err
		}
		return s.frames(data, row)
	case "PK\x03\x04":
	default:
		return nil
	}
	z, err := zip.NewReader(f, raw.Bytes)
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		row.Skipped = "unreadable ZIP"
		return s.log.Encode(row)
	}
	for i, m := range z.File {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		row := salvageRow{Object: raw.Object, Index: &i}
		if s.entries == 0 {
			row.Skipped = "ZIP budget"
			return s.log.Encode(row)
		}
		s.entries--
		switch {
		case m.Mode().IsDir():
			continue
		case m.Name == "" || !api.Valid("/"+m.Name) || !m.Mode().IsRegular() || m.Flags&1 != 0 || m.Method != zip.Store && m.Method != zip.Deflate:
			row.Skipped = "unsupported member"
		case max(m.CompressedSize64, m.UncompressedSize64) > uint64(s.remaining):
			row.Skipped = "ZIP budget"
		default:
			s.remaining -= int64(max(m.CompressedSize64, m.UncompressedSize64))
			r, err := m.Open()
			if err == nil {
				row.Hint = m.Name
				err = s.save(r, &row, m)
				r.Close()
				if err != nil {
					return err
				}
				continue
			}
			row.Skipped = "damaged member"
		}
		if err := s.log.Encode(row); err != nil {
			return err
		}
	}
	return nil
}

func (s *salvageRun) frames(data []byte, row salvageRow) error {
	d := blockDecoder{}
	defer func() {
		if d.zstd != nil {
			d.zstd.Close()
		}
	}()
	var result bytes.Buffer
	for len(data) > 0 {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		var h zstd.Header
		if h.Decode(data) != nil || !h.HasCheckSum || h.FrameContentSize == 0 || h.FrameContentSize > maxChunk {
			break
		}
		n := int(h.FrameContentSize)
		length := zstdFrameSize(data, n)
		if length == 0 {
			break
		}
		if s.entries == 0 || int64(n) > s.remaining || result.Len()+n > api.PackLimit {
			row.Skipped = "frame budget"
			return s.log.Encode(row)
		}
		s.entries--
		s.remaining -= int64(n)
		d.raw = make([]byte, n)
		if d.decodeZstd(data[:length]) != nil {
			break
		}
		result.Write(d.raw)
		row.Frames++
		data = data[length:]
	}
	if len(data) > 0 {
		row.Skipped = "invalid frame sequence"
		return s.log.Encode(row)
	}
	return s.save(&result, &row, nil)
}
