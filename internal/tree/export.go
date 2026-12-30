package tree

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"sort"
	"strings"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func (x *Tx) stream(w io.Writer, s Segment) error {
	if blocked(s.Key) {
		return x.streamBlocks(w, s)
	}
	r, _, e := x.DB.Get(x.ctx, x.Key(s.Key), s.Offset, s.Length)
	if e != nil {
		return e
	}
	defer r.Close()
	_, e = io.CopyN(w, r, s.Length)
	return e
}
func (x *Tx) File(w io.Writer, v Entry) error {
	if v.Directory || v.Symlink != "" {
		return Bad
	}
	if x.Cache == nil || v.Size > api.SmallFile || len(v.Data) != 1 {
		return x.readFile(w, v)
	}
	s := v.Data[0]
	key := fmt.Sprintf("file:%s:%d:%d:%s", x.Key(s.Key), s.Offset, s.Length, v.Digest)
	data, err := x.Cache.get(x.ctx, key, func() ([]byte, error) {
		var buf bytes.Buffer
		buf.Grow(int(v.Size))
		if e := x.readFile(&buf, v); e != nil {
			return nil, e
		}
		if int64(buf.Len()) != v.Size || api.Hash(buf.Bytes()) != v.Digest {
			return nil, fmt.Errorf("invalid stored file")
		}
		return buf.Bytes(), nil
	})
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}
func (x *Tx) readFile(w io.Writer, v Entry) error {
	if v.Directory || v.Symlink != "" {
		return Bad
	}
	if len(v.Data) == 1 && v.Data[0].Method == zip.Deflate {
		return x.inflate(w, v)
	}
	for _, s := range v.Data {
		if e := x.stream(w, s); e != nil {
			return e
		}
	}
	return nil
}

// WriteZIP reuses encoded bytes even when a file has moved.
func (x *Tx) WriteZIP(w io.Writer, dir string, rows []Entry) error {
	sortForZIP(rows)
	z := zip.NewWriter(w)
	var cached string
	var data []byte
	var start int64
	for i, v := range rows {
		if v.Symlink != "" {
			raw := []byte(v.Symlink)
			h := zip.FileHeader{
				Name:               strings.TrimPrefix(strings.TrimPrefix(v.Path, dir), "/"),
				CRC32:              crc32.ChecksumIEEE(raw),
				UncompressedSize64: uint64(len(raw)),
				CompressedSize64:   uint64(len(raw)),
				Method:             zip.Store,
			}
			h.SetMode(fs.ModeSymlink | 0777)
			out, e := z.CreateRaw(&h)
			if e != nil {
				return e
			}
			if _, e = out.Write(raw); e != nil {
				return e
			}
			continue
		}
		h := zip.FileHeader{Name: strings.TrimPrefix(strings.TrimPrefix(v.Path, dir), "/"), CRC32: v.CRC, UncompressedSize64: uint64(v.Size)}
		h.SetMode(0644)
		if v.Executable {
			h.SetMode(0755)
		}
		if v.Directory {
			h.Name += "/"
			h.SetMode(0755 | 1<<31)
		}
		for _, s := range v.Data {
			h.Method = s.Method
			h.CompressedSize64 += uint64(s.Length)
		}
		out, e := z.CreateRaw(&h)
		if e != nil {
			return e
		}
		for _, s := range v.Data {
			if s.Offset == 0 || s.Length > 8<<20 {
				if e = x.stream(out, s); e != nil {
					return e
				}
				continue
			}
			if s.Length == 0 {
				continue
			}
			if s.Key != cached || s.Offset < start || s.Offset+s.Length > start+int64(len(data)) {
				start = s.Offset
				_, end := packWindow(s, rows[i+1:])
				data, e = x.cached(s.Key, start, end-start)
				if e != nil {
					return e
				}
				cached = s.Key
			}
			if s.Offset+s.Length-start > int64(len(data)) {
				return fmt.Errorf("truncated pack %s", s.Key)
			}
			s.Offset -= start
			if _, e = out.Write(data[s.Offset : s.Offset+s.Length]); e != nil {
				return e
			}
		}
	}
	return z.Close()
}

// Both selection encodings read the same pack ranges in physical order.
// The count includes the first segment.
func packWindow(s Segment, rest []Entry) (count int, end int64) {
	count, end = 1, s.Offset+s.Length
	for _, next := range rest {
		if len(next.Data) != 1 {
			break
		}
		p := next.Data[0]
		if p.Key != s.Key || p.Offset-end > 32<<10 || p.Offset+p.Length-s.Offset > 8<<20 {
			break
		}
		end = max(end, p.Offset+p.Length)
		count++
	}
	return count, end
}

func (x *Tx) inflate(w io.Writer, v Entry) error {
	s := v.Data[0]
	r, _, e := x.DB.Get(x.ctx, x.Key(s.Key), s.Offset, s.Length)
	if e != nil {
		return e
	}
	defer r.Close()
	dec := flate.NewReader(r)
	defer dec.Close()
	n, e := io.Copy(w, io.LimitReader(dec, v.Size+1))
	if e != nil {
		return e
	}
	if n != v.Size {
		return io.ErrUnexpectedEOF
	}
	return nil
}
func sortForZIP(rows []Entry) {
	key := func(v Entry) string {
		if len(v.Data) == 0 {
			return ""
		}
		return v.Data[0].Key
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := key(rows[i]), key(rows[j])
		if a != b {
			return a < b
		}
		if a != "" && rows[i].Data[0].Offset != rows[j].Data[0].Offset {
			return rows[i].Data[0].Offset < rows[j].Data[0].Offset
		}
		return rows[i].Path < rows[j].Path
	})
}

// DownloadTarget takes the entry already resolved in this revision.
// A shared pack, a chunk recipe or a partial object must stay behind PackFS.
func (x *Tx) DownloadTarget(v Entry) (api.Target, error) {
	s, ok := x.DB.(store.SignedReader)
	if !ok || len(v.Data) != 1 {
		return api.Target{}, nil
	}
	part := v.Data[0]
	if part.Offset != 0 || part.Length != v.Size || part.Method != zip.Store ||
		part.PackBytes != 0 || blocked(part.Key) {
		return api.Target{}, nil
	}
	u, err := s.SignGet(x.ctx, x.Key(part.Key))
	return toTarget(u, false), mapStoreErr(err)
}
