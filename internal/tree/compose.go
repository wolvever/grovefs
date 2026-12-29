package tree

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"strings"

	"github.com/wolvever/packfs/internal/store"
)

// A copied record must match the local ZIP header we would emit. In
// particular, a data descriptor, extra field or hidden gap breaks a run.
func canonical(b []byte, v Entry, name string) bool {
	s := v.Data[0]
	first := s.Offset - 30 - int64(len(name))
	if first < 0 {
		return false
	}
	var h [30]byte
	le := binary.LittleEndian
	le.PutUint32(h[:], 0x04034b50)
	le.PutUint16(h[4:], 20)
	le.PutUint16(h[8:], s.Method)
	le.PutUint32(h[14:], v.CRC)
	le.PutUint32(h[18:], uint32(s.Length))
	le.PutUint32(h[22:], uint32(v.Size))
	le.PutUint16(h[26:], uint16(len(name)))
	return bytes.Equal(b[first:first+30], h[:]) && string(b[first+30:s.Offset]) == name
}

type run struct {
	part    store.Part
	entries []Entry
}

func groups(rows []Entry, minimum int64) ([]run, []Entry) {
	sortForArchive(rows)
	var runs []run
	var tail []Entry
	for _, v := range rows {
		if len(v.Data) != 1 || v.Data[0].RawName == "" || v.Data[0].RawName != v.Path[1:] {
			tail = append(tail, v)
			continue
		}
		s := v.Data[0]
		off := s.Offset - 30 - int64(len(s.RawName))
		n := len(runs)
		if n == 0 || runs[n-1].part.Key != s.Key || runs[n-1].part.Off+runs[n-1].part.Size != off {
			runs = append(runs, run{part: store.Part{Key: s.Key, Off: off}})
		}
		r := &runs[len(runs)-1]
		r.part.Size += s.Offset + s.Length - off
		r.entries = append(r.entries, v)
	}
	var copyable []run
	for _, r := range runs {
		if r.part.Size >= minimum {
			copyable = append(copyable, r)
		} else {
			tail = append(tail, r.entries...)
		}
	}
	sortForArchive(tail)
	return copyable, tail
}

// A logical offset includes copied bytes. The temporary file contains only
// new headers, fragments and the final central directory.
type literals struct {
	file                     *os.File
	logical, physical, start int64
	skip                     bool
	parts                    []store.Part
}

func (w *literals) Write(b []byte) (int, error) {
	n := len(b)
	var e error
	if !w.skip {
		n, e = w.file.Write(b)
		w.physical += int64(n)
	}
	w.logical += int64(n)
	return n, e
}
func (w *literals) finish() {
	for w.start < w.physical {
		n := min(w.physical-w.start, int64(64<<20))
		if w.physical-w.start-n < 5<<20 {
			n = w.physical - w.start
		}
		w.parts = append(w.parts, store.Part{Off: w.start, Size: n})
		w.start += n
	}
}

// Keep copy requests well below the provider's maximum part size. Leave a
// legal final copy range even when another ZIP record follows this one.
func (w *literals) copyRange(key string, off, n, minimum int64) {
	const maxCopy = 1 << 30
	for n > 0 {
		size := min(n, int64(maxCopy))
		if n > size && n-size < minimum {
			size = n - minimum
		}
		w.parts = append(w.parts, store.Part{Key: key, Off: off, Size: size})
		off += size
		n -= size
	}
}
func rawHeader(v Entry, name string) zip.FileHeader {
	if v.Symlink != "" {
		raw := []byte(v.Symlink)
		h := zip.FileHeader{
			Name:               name,
			ReaderVersion:      20,
			CRC32:              crc32.ChecksumIEEE(raw),
			UncompressedSize64: uint64(len(raw)),
			CompressedSize64:   uint64(len(raw)),
			Method:             zip.Store,
		}
		h.SetMode(os.ModeSymlink | 0777)
		return h
	}
	h := zip.FileHeader{Name: name, ReaderVersion: 20, CRC32: v.CRC, UncompressedSize64: uint64(v.Size)}
	h.SetMode(0644)
	if v.Executable {
		h.SetMode(0755)
	}
	if v.Directory {
		h.Name += "/"
		h.SetMode(os.ModeDir | 0755)
	}
	for _, s := range v.Data {
		h.Method = s.Method
		h.CompressedSize64 += uint64(s.Length)
	}
	return h
}

// Zip maintains central offsets, including ZIP64. Discard placeholder bytes
// for copied regions below the buffered writer. Flush at each boundary.
func (x *Tx) compose(c store.Composer, f *os.File, key string, idx *archiveIndex) error {
	rows, e := x.Scan("/", "", 0)
	if e != nil {
		return e
	}
	runs, tail := groups(rows, c.Minimum())
	w := &literals{file: f}
	z := zip.NewWriter(w)
	zero := make([]byte, 64<<10)
	var cached string
	var data []byte
	emit := func(v Entry, copyRecord bool) error {
		h := rawHeader(v, v.Path[1:])
		dst, e := z.CreateRaw(&h)
		if e != nil {
			return e
		}
		if e = z.Flush(); e != nil {
			return e
		}
		off := w.logical
		if v.Symlink != "" {
			if _, e = dst.Write([]byte(v.Symlink)); e != nil {
				return e
			}
			if e = z.Flush(); e != nil {
				return e
			}
			idx.Entries = append(idx.Entries, v)
			return nil
		}
		for _, s := range v.Data {
			if copyRecord {
				for left := s.Length; left > 0; left -= int64(len(zero)) {
					if _, e = dst.Write(zero[:min(int64(len(zero)), left)]); e != nil {
						return e
					}
				}
			} else if s.Offset == 0 && s.Length >= 2*c.Minimum() {
				// Coalesce the small ZIP header with a leading slice of the blob.
				lead := max(int64(0), c.Minimum()-(w.physical-w.start))
				if lead > 0 {
					if e = x.stream(dst, Segment{Key: s.Key, Length: lead}); e != nil {
						return e
					}
				}
				if e = z.Flush(); e != nil {
					return e
				}
				w.finish()
				w.skip = true
				for left := s.Length - lead; left > 0; left -= int64(len(zero)) {
					if _, e = dst.Write(zero[:min(int64(len(zero)), left)]); e != nil {
						return e
					}
				}
				if e = z.Flush(); e != nil {
					return e
				}
				w.skip = false
				w.copyRange(x.Key(s.Key), lead, s.Length-lead, c.Minimum())
			} else if s.Offset == 0 || strings.HasPrefix(s.Key, "archives/") {
				if e = x.stream(dst, s); e != nil {
					return e
				}
			} else {
				if s.Key != cached {
					data, _, e = store.Read(x.ctx, x.DB, x.Key(s.Key))
					if e != nil {
						return e
					}
					cached = s.Key
				}
				if s.Offset+s.Length > int64(len(data)) {
					return io.ErrUnexpectedEOF
				}
				if _, e = dst.Write(data[s.Offset : s.Offset+s.Length]); e != nil {
					return e
				}
			}
		}
		if e = z.Flush(); e != nil {
			return e
		}
		if !v.Directory {
			v.Data = []Segment{{Key: key, Offset: off, Length: w.logical - off, Method: h.Method}}
			if copyRecord {
				v.Data[0].RawName = v.Path[1:]
			}
		}
		idx.Entries = append(idx.Entries, v)
		return nil
	}
	for _, r := range runs {
		before := w.logical
		w.skip = true
		for _, v := range r.entries {
			if e = emit(v, true); e != nil {
				return e
			}
		}
		if w.logical-before != r.part.Size {
			return errors.New("ZIP record span mismatch")
		}
		w.skip = false
		r.part.Key = x.Key(r.part.Key)
		w.parts = append(w.parts, r.part)
	}
	for _, v := range tail {
		if e = emit(v, false); e != nil {
			return e
		}
	}
	if e = z.Close(); e != nil {
		return e
	}
	w.finish()
	if len(w.parts) > 10000 {
		return errors.New("too many archive parts")
	}
	if len(w.parts) == 1 {
		if _, e = f.Seek(0, 0); e != nil {
			return e
		}
		return x.DB.Put(x.ctx, x.Key(key), f, w.physical, "")
	}
	return c.Compose(x.ctx, x.Key(key), f, w.parts)
}
