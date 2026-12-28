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
	"sync/atomic"

	"golang.org/x/sync/errgroup"
)

// Keep completed chunks in place. Charge the unused tail to the same
// budget so two concurrently uploaded archives cannot exceed the limit.
type packBuffer struct {
	left   int64
	chunks [][]byte
}

func (b *packBuffer) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		last := len(b.chunks) - 1
		if last < 0 || len(b.chunks[last]) == cap(b.chunks[last]) {
			if b.left <= 0 {
				b.chunks = nil
				b.left = -1
				break
			}
			// Keep short packs small and double until the chunk size stabilizes.
			size := min(b.left, int64(4096)<<min(last+1, 6))
			b.left -= size
			b.chunks = append(b.chunks, make([]byte, 0, size))
			last++
		}
		buf := b.chunks[last]
		m := min(len(p), cap(buf)-len(buf))
		b.chunks[last] = append(buf, p[:m]...)
		p = p[m:]
	}
	return n, nil
}

func (b *packBuffer) reader() io.Reader {
	if len(b.chunks) == 1 {
		return bytes.NewReader(b.chunks[0])
	}
	readers := make([]io.Reader, len(b.chunks))
	for i, c := range b.chunks {
		readers[i] = bytes.NewReader(c)
	}
	return io.MultiReader(readers...)
}

type counter int64

func (n *counter) Write(b []byte) (int, error) { *n += counter(len(b)); return len(b), nil }

type zipEncoder struct {
	buf        bytes.Buffer
	compressor *flate.Writer
}

const windowEntries = 256

var encoders = [2]sync.Pool{
	{New: func() any { return new(zipEncoder) }},
	{New: func() any { return new(zipEncoder) }},
}

type packedEntry struct {
	header zip.FileHeader
	data   []byte
	err    error
}

// Each slot owns one byte beyond the expected size to detect growth.
// Compressed output replaces the source in that slot only if smaller.
func (c *zipEncoder) encode(root string, v *item, out *packedEntry, level int) error {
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
	sum := sha256.Sum256(data)
	var encoded [sha256.Size * 2]byte
	hex.Encode(encoded[:], sum[:])
	if int64(n) != v.Size || string(encoded[:]) != v.Digest {
		return errors.New("source changed during scan")
	}
	hd := &out.header
	*hd = zip.FileHeader{Name: name, ReaderVersion: 20, CRC32: crc32.ChecksumIEEE(data), UncompressedSize64: uint64(n)}
	if n >= 256 {
		c.buf.Reset()
		if c.compressor == nil {
			c.compressor, e = flate.NewWriter(&c.buf, level)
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

var packArenas sync.Pool

func pack(ctx context.Context, root string, files []item, dst io.Writer) (Part, error) {
	return encodePack(ctx, root, files, dst, false)
}

// The next window hashes independent source reads. The encoder reopens
// each file and checks that its bytes still match the first read.
func hashWindow(ctx context.Context, files []item) error {
	var jobs errgroup.Group
	for i := range min(8, len(files)) {
		jobs.Go(func() error {
			for j := i; j < len(files); j += 8 {
				if e := ctx.Err(); e != nil {
					return e
				}
				v := &files[j]
				if v.Digest != "" {
					continue
				}
				f, e := os.Open(v.local)
				if e != nil {
					return e
				}
				v.Digest, e = digest(io.LimitReader(f, v.Size+1))
				f.Close()
				if e != nil {
					return e
				}
			}
			return nil
		})
	}
	return jobs.Wait()
}

func window(files []item) (count, size int) {
	for _, v := range files {
		if v.Size < 0 || v.Size > SmallFile {
			return 0, 0
		}
		if count == windowEntries || size+int(v.Size)+1 > 4<<20 {
			break
		}
		count++
		size += int(v.Size) + 1
	}
	return
}

func encodePack(ctx context.Context, root string, files []item, dst io.Writer, pipeline bool) (Part, error) {
	var n counter
	h := sha256.New()
	z := zip.NewWriter(io.MultiWriter(dst, &n, h))
	scratch, _ := packArenas.Get().(*[]byte)
	if scratch == nil {
		scratch = new([]byte)
	}
	arena := *scratch
	// Pick a compression level once per pack. Retries must make the
	// same choice even if they use different workers or cached buffers.
	level, poolIndex := flate.BestSpeed, 0
	if len(files) > 2*windowEntries {
		level, poolIndex = flate.DefaultCompression, 1
	}
	codecs := &encoders[poolIndex]
	var pool [8]*zipEncoder
	defer func() {
		// Keep buffers for typical source files. Drop large batches.
		if cap(arena) <= 1<<20 {
			*scratch = arena
			packArenas.Put(scratch)
		}
		for _, c := range pool {
			if c != nil {
				codecs.Put(c)
			}
		}
	}()
	var lookahead sync.WaitGroup
	var hashErr error
	defer lookahead.Wait()
	count, size := window(files)
	if pipeline && count > 0 {
		hashErr = hashWindow(ctx, files[:count])
	}
	for len(files) > 0 {
		lookahead.Wait()
		if hashErr != nil {
			return Part{}, hashErr
		}
		if count == 0 {
			return Part{}, Invalid
		}
		nextCount, nextSize := window(files[count:])
		if pipeline && nextCount > 0 {
			ahead := files[count : count+nextCount]
			lookahead.Go(func() { hashErr = hashWindow(ctx, ahead) })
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
		// Fresh deflaters cost more than the work on a short batch of
		// small files. Keep parallel reads for larger and denser batches.
		stride := 8
		if size <= 1<<20 {
			stride = 32
		}
		workers := min(len(pool), (count+stride-1)/stride)
		var next atomic.Uint32
		encode := func(worker int) {
			c := pool[worker]
			if c == nil {
				c = codecs.Get().(*zipEncoder)
				pool[worker] = c
			}
			for {
				i := int(next.Add(1) - 1)
				if i >= count || ctx.Err() != nil {
					return
				}
				entries[i].err = c.encode(root, &files[i], &entries[i], level)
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
		count, size = nextCount, nextSize
	}
	if e := z.Close(); e != nil {
		return Part{}, e
	}
	return Part{Kind: "zip", Size: int64(n), Digest: hex.EncodeToString(h.Sum(nil))}, nil
}
