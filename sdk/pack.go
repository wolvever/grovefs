package packfs

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"path"
	"strings"
	"sync"
)

type packBuffer struct {
	left int64
	data []byte
}

func (b *packBuffer) Write(p []byte) (int, error) {
	if int64(len(p)) > b.left {
		b.left = -1
		b.data = nil
	} else {
		b.left -= int64(len(p))
		b.data = append(b.data, p...)
	}
	return len(p), nil
}

type counter int64

func (n *counter) Write(b []byte) (int, error) { *n += counter(len(b)); return len(b), nil }

type zipEncoder struct {
	buf        bytes.Buffer
	compressor *flate.Writer
}

var encoders = sync.Pool{New: func() any { return new(zipEncoder) }}

type packedEntry struct {
	header zip.FileHeader
	data   []byte
	err    error
}

// Each slot owns one byte beyond the expected size to detect growth.
// Compressed output replaces the source in that slot only if smaller.
func (c *zipEncoder) encode(root string, v item, out *packedEntry) error {
	name := strings.TrimPrefix(strings.TrimPrefix(v.Path, root), "/")
	if name == "" {
		name = path.Base(root)
	}
	var f io.ReadCloser
	var e error
	if v.archive != nil {
		f, e = v.archive.Open()
	} else {
		f, e = os.Open(v.local)
	}
	if e != nil {
		return e
	}
	n, e := io.ReadFull(f, out.data)
	f.Close()
	if e != nil && e != io.EOF && e != io.ErrUnexpectedEOF {
		return e
	}
	data := out.data[:n]
	if int64(n) != v.Size || Hash(data) != v.Digest {
		return errors.New("source changed during scan")
	}
	hd := &out.header
	*hd = zip.FileHeader{Name: name, ReaderVersion: 20, CRC32: crc32.ChecksumIEEE(data), UncompressedSize64: uint64(n)}
	if n >= 256 {
		c.buf.Reset()
		if c.compressor == nil {
			c.compressor, e = flate.NewWriter(&c.buf, flate.BestSpeed)
			if e != nil {
				return e
			}
		} else {
			c.compressor.Reset(&c.buf)
		}
		if _, e = c.compressor.Write(data); e != nil {
			return e
		}
		if e = c.compressor.Close(); e != nil {
			return e
		}
		if c.buf.Len() < n {
			hd.Method = zip.Deflate
			data = data[:c.buf.Len()]
			copy(data, c.buf.Bytes())
		}
	}
	hd.CompressedSize64 = uint64(len(data))
	hd.SetMode(0644)
	if v.Executable {
		hd.SetMode(0755)
	}
	out.data = data
	return nil
}

func pack(ctx context.Context, root string, files []item, dst io.Writer) (Part, error) {
	var n counter
	h := sha256.New()
	z := zip.NewWriter(io.MultiWriter(dst, &n, h))
	var arena []byte
	for len(files) > 0 {
		// Bound both the queued bytes and the wait for the next ordered write.
		count, size := 0, 0
		for _, v := range files {
			if v.Size < 0 || v.Size > SmallFile {
				return Part{}, Invalid
			}
			if count == 64 || size+int(v.Size)+1 > 4<<20 {
				break
			}
			count++
			size += int(v.Size) + 1
		}
		if cap(arena) < size {
			arena = make([]byte, min(4<<20, max(size, 2*cap(arena))))
		}
		entries := make([]packedEntry, count)
		offset := 0
		for i := range entries {
			end := offset + int(files[i].Size) + 1
			entries[i].data = arena[offset:end:end]
			offset = end
		}
		workers := (count + 7) / 8
		encode := func(worker int) {
			c := encoders.Get().(*zipEncoder)
			defer encoders.Put(c)
			for i := worker; i < count; i += workers {
				if ctx.Err() != nil {
					return
				}
				entries[i].err = c.encode(root, files[i], &entries[i])
				if entries[i].err != nil {
					return
				}
			}
		}
		if workers == 1 {
			encode(0)
		} else {
			var wg sync.WaitGroup
			for i := range workers {
				wg.Go(func() { encode(i) })
			}
			wg.Wait()
		}
		if err := ctx.Err(); err != nil {
			return Part{}, err
		}
		// CreateRaw retains each header until Close. The payload can be reused
		// immediately after Write. Keep archive order stable across retries.
		for i := range entries {
			entry := &entries[i]
			if entry.err != nil {
				return Part{}, entry.err
			}
			w, e := z.CreateRaw(&entry.header)
			if e != nil {
				return Part{}, e
			}
			if _, e = w.Write(entry.data); e != nil {
				return Part{}, e
			}
			entry.data = nil
		}
		files = files[count:]
	}
	if e := z.Close(); e != nil {
		return Part{}, e
	}
	return Part{Kind: "zip", Size: int64(n), Digest: hex.EncodeToString(h.Sum(nil))}, nil
}
