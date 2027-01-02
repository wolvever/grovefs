package tree

import (
	"archive/zip"
	"bytes"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/codec"
	"github.com/wolvever/packfs/internal/store"
	"golang.org/x/sync/errgroup"
)

func (x *Tx) stream(w io.Writer, s Segment) error {
	if blocked(s.Key) {
		return x.streamBlocks(w, s)
	}
	r, e := x.payload(s.Key, s.Offset, s.Length)
	if e != nil {
		return e
	}
	_, e = io.Copy(w, r)
	return finishRead(r, e)
}
func (x *Tx) File(w io.Writer, v Entry) error {
	if v.Directory || v.Symlink != "" || v.Size < 0 {
		return Bad
	}
	// Disabling the cache must not disable verification of bounded files.
	if v.Size > api.SmallFile || len(v.Data) == 0 {
		return x.readFile(w, v)
	}
	var data []byte
	var err error
	if x.Cache == nil || len(v.Data) != 1 {
		buf := scanBuffers.Get().(*bytes.Buffer)
		buf.Reset()
		defer releaseScanBuffer(buf)
		data, err = x.verifySmall(buf, v)
	} else {
		data, err = x.smallBytes(v)
	}
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

// CanRange limits seekable reads to a single verified, bounded file.
func (v Entry) CanRange() bool {
	return !v.Directory && v.Symlink == "" && v.Verification == "" &&
		v.Size > 0 && v.Size <= api.SmallFile && len(v.Data) == 1
}

// SmallReader verifies one bounded file before serving a byte range. Each
// reader has its own position even when the immutable bytes are cached.
func (x *Tx) SmallReader(v Entry) (*bytes.Reader, error) {
	if !v.CanRange() {
		return nil, Bad
	}
	b, err := x.smallBytes(v)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(b), nil
}

func (x *Tx) verifySmall(buf *bytes.Buffer, v Entry) ([]byte, error) {
	// Buffer.ReadFrom reserves MinRead bytes before it probes for EOF.
	// Leave room for that probe so the last read cannot double the buffer.
	buf.Grow(int(v.Size) + bytes.MinRead)
	if err := x.readFile(buf, v); err != nil {
		return nil, err
	}
	if int64(buf.Len()) != v.Size || !matchesDigest(buf.Bytes(), v.Digest) {
		return nil, fmt.Errorf("invalid stored file")
	}
	return buf.Bytes(), nil
}

func (x *Tx) smallBytes(v Entry) ([]byte, error) {
	s := v.Data[0]
	// Include the full decoding contract. A warm hit skips verification.
	var fields [80]byte
	b := strconv.AppendInt(fields[:0], s.Offset, 10)
	b = strconv.AppendInt(append(b, ':'), s.Length, 10)
	b = strconv.AppendInt(append(b, ':'), v.Size, 10)
	b = strconv.AppendUint(append(b, ':'), uint64(s.Method), 10)
	key := "file:" + string(b) + ":" + x.Key(s.Key) + ":" + v.Digest
	return memo(x.Cache, x.ctx, key, func() ([]byte, int, error) {
		data, err := x.readMember(v, s)
		return data, cap(data), err
	})
}

// Read straight into the cache entry. Leave the EOF probe to ExactRange,
// so medium members avoid a second size class for the probe. Keep the
// streaming path for block recipes and large fills. The extra capacity
// costs little there and direct reads slowed down 1 MiB misses.
func (x *Tx) readMember(v Entry, s Segment) ([]byte, error) {
	if blocked(s.Key) || v.Size > 256<<10 {
		return x.verifySmall(new(bytes.Buffer), v)
	}
	if s.Method != zip.Deflate && (s.Method != zip.Store || s.Length != v.Size) {
		return nil, Bad
	}
	r, err := x.payload(s.Key, s.Offset, s.Length)
	if err != nil {
		return nil, err
	}
	data := make([]byte, v.Size)
	if s.Method == zip.Deflate {
		dec := store.ExactRange(codec.OpenFlate(r), v.Size)
		_, err = io.ReadFull(dec, data)
		err = finishRead(dec, err)
	} else {
		_, err = io.ReadFull(r, data)
	}
	// ReadFull can suppress an error delivered with the last byte.
	// Closing the exact range also checks for that error.
	if err = finishRead(r, err); err != nil {
		return nil, err
	}
	if !matchesDigest(data, v.Digest) {
		return nil, fmt.Errorf("invalid stored file")
	}
	return data, nil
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

func rawHeader(dir string, v Entry) zip.FileHeader {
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
	return h
}

// WriteZIP reuses encoded bytes even when a file has moved.
func (x *Tx) WriteZIP(w io.Writer, dir string, rows []Entry) error {
	sortForZIP(rows)
	z := zip.NewWriter(w)
	var batch packBatch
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
			out, e := codec.CreateRawZIP(z, &h)
			if e != nil {
				return e
			}
			if _, e = out.Write(raw); e != nil {
				return e
			}
			continue
		}
		h := rawHeader(dir, v)
		out, e := codec.CreateRawZIP(z, &h)
		if e != nil {
			return e
		}
		for _, s := range v.Data {
			if s.Length > 8<<20 || s.Offset == 0 && (s.Length > 32<<10 || len(v.Data) != 1 || blocked(s.Key)) {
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
				count, end := packWindow(s, rows[i+1:])
				data, e = batch.take(x, rows[i:], count, end, false)
				if e == nil && data == nil {
					data, e = x.readSelection(s.Key, start, end-start, nil)
				}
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

// After many small edits, adjacent windows often belong to different
// objects. Fetch up to six small windows together (192 KiB of payload).
// Both encodings consume them in pack order. Large ranges keep streaming.
type packBatch [][]byte

func (b *packBatch) take(x *Tx, rows []Entry, count int, end int64, snapshot bool) ([]byte, error) {
	if len(*b) == 0 {
		if len(rows) == count {
			return nil, nil
		}
		limit := int64(32 << 10)
		if snapshot {
			limit = 256 << 10 // At most 1.5 MiB for a full verified export.
		}
		var spans [6]Segment
		n := 0
		for n < len(spans) && len(rows) > 0 && len(rows[0].Data) == 1 {
			s := rows[0].Data[0]
			if s.Length <= 0 || blocked(s.Key) || strings.HasPrefix(s.Key, sourcePrefix) {
				break
			}
			if n > 0 {
				count, end = packWindow(s, rows[1:])
			}
			// Leave the last window for a possible cross-page merge.
			// Whole objects still need the separate read-to-EOF check.
			if snapshot && (s.Offset <= 0 || count == len(rows)) {
				break
			}
			if end-s.Offset > limit {
				break
			}
			s.Length = end - s.Offset
			spans[n] = s
			n++
			rows = rows[count:]
		}
		if n < 2 {
			return nil, nil
		}
		tasks, ctx := errgroup.WithContext(x.ctx)
		reader := *x
		reader.ctx = ctx
		data := make(packBatch, n)
		for i, s := range spans[:n] {
			tasks.Go(func() error {
				var err error
				data[i], err = reader.readSelection(s.Key, s.Offset, s.Length, nil)
				return err
			})
		}
		if err := tasks.Wait(); err != nil {
			return nil, err
		}
		*b = data
	}
	data := (*b)[0]
	*b = (*b)[1:]
	return data, nil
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
	r, e := x.payload(s.Key, s.Offset, s.Length)
	if e != nil {
		return e
	}
	dec := codec.OpenFlate(r)
	n, e := io.Copy(w, io.LimitReader(dec, v.Size+1))
	e = finishRead(r, finishRead(dec, e))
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

func wholeObject(v Entry) bool {
	if len(v.Data) != 1 {
		return false
	}
	s := v.Data[0]
	return s.Offset == 0 && s.Length == v.Size && s.Method == zip.Store && s.PackBytes == 0 && !blocked(s.Key)
}

// DownloadTarget takes the entry already resolved in this revision.
// A shared pack, a chunk recipe or a partial object must stay behind PackFS.
func (x *Tx) DownloadTarget(v Entry) (api.Target, error) {
	s, ok := x.DB.(store.SignedReader)
	if !ok || !wholeObject(v) {
		return api.Target{}, nil
	}
	u, err := s.SignGet(x.ctx, x.Key(v.Data[0].Key))
	return toTarget(u, false), mapStoreErr(err)
}
