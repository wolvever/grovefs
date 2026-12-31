package packfs

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/klauspost/compress/flate"
	"github.com/wolvever/packfs/internal/codec"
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

const (
	smallPackEntries = 512
	windowEntries    = 1024
	windowBytes      = 12 << 20
)

var encoders = [2]sync.Pool{
	{New: func() any { return new(zipEncoder) }},
	{New: func() any { return new(zipEncoder) }},
}

type packedEntry struct {
	header zip.FileHeader
	data   []byte
	err    error
}

// Deferred named reads must see the same regular file before and after I/O.
func (v *item) checkOpenFile(f *os.File) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() != v.Size || st.ModTime().UnixNano() != v.modified ||
		identity(st) != v.identity || (st.Mode()&0111 != 0) != v.Executable {
		return errors.New("source changed during scan")
	}
	return nil
}

// Each slot owns one byte beyond the expected size to detect growth.
// Compressed output replaces the source in that slot only if smaller.
func (c *zipEncoder) encode(root string, v *item, out *packedEntry, level int) error {
	name := strings.TrimPrefix(strings.TrimPrefix(v.Path, root), "/")
	if name == "" {
		name = path.Base(root)
	}
	var f io.ReadCloser
	var source *os.File
	var e error
	if v.archive != nil {
		f, e = v.archive.Open()
	} else {
		file, err := os.Open(v.local)
		if err != nil {
			return err
		}
		if v.checkSource {
			if err := v.checkOpenFile(file); err != nil {
				file.Close()
				return err
			}
		}
		f = file
		source = file
	}
	if e != nil {
		return e
	}
	n, e := io.ReadFull(f, out.data)
	if v.checkSource && source != nil {
		if err := v.checkOpenFile(source); err != nil {
			f.Close()
			return err
		}
	}
	f.Close()
	if e != nil && e != io.EOF && e != io.ErrUnexpectedEOF {
		return e
	}
	data := out.data[:n]
	sum := sha256.Sum256(data)
	var encoded [sha256.Size * 2]byte
	hex.Encode(encoded[:], sum[:])
	if int64(n) != v.Size {
		return errors.New("source changed during scan")
	}
	if v.Digest == "" {
		v.Digest = string(encoded[:])
	} else if string(encoded[:]) != v.Digest {
		return errors.New("source changed during scan")
	}
	hd := &out.header
	*hd = zip.FileHeader{Name: name, ReaderVersion: 20, CRC32: crc32.ChecksumIEEE(data), UncompressedSize64: uint64(n)}
	if n >= 256 {
		// Large text edits recur in retained revisions. Borrow the dense
		// encoder for this member only. Retries inspect the same bytes.
		if level == flate.BestSpeed && n >= 64<<10 && bytes.IndexByte(data, 0) < 0 && utf8.Valid(data) {
			c = encoders[1].Get().(*zipEncoder)
			defer encoders[1].Put(c)
			level = 6
		}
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

func window(files []item, large bool) (count, size int) {
	entries, limit := 256, 4<<20
	if large {
		entries, limit = windowEntries, windowBytes
	}
	for _, v := range files {
		if v.Size < 0 || v.Size > SmallFile {
			return 0, 0
		}
		if count == entries || size+int(v.Size)+1 > limit {
			break
		}
		count++
		size += int(v.Size) + 1
	}
	return
}

func encodePack(ctx context.Context, root string, files []item, dst io.Writer, _ bool) (Part, error) {
	var n counter
	h := sha256.New()
	z := zip.NewWriter(io.MultiWriter(dst, &n, h))
	scratch, _ := packArenas.Get().(*[]byte)
	if scratch == nil {
		scratch = new([]byte)
	}
	arena := *scratch
	// Pick the default compression level per pack. Retries must make the
	// same choice even if they use different workers or cached buffers.
	level, poolIndex := flate.BestSpeed, 0
	largePack := len(files) > smallPackEntries
	if largePack {
		// Keep level six explicit. The alternate encoder defaults to five.
		level, poolIndex = 6, 1
	}
	codecs := &encoders[poolIndex]
	var pool [10]*zipEncoder
	defer func() {
		// Reuse arenas up to windowBytes across packs and uploads.
		if cap(arena) <= windowBytes {
			*scratch = arena
			packArenas.Put(scratch)
		}
		for _, c := range pool {
			if c != nil {
				codecs.Put(c)
			}
		}
	}()
	count, size := window(files, largePack)
	var order []int
	for len(files) > 0 {
		if count == 0 {
			return Part{}, Invalid
		}
		nextCount, nextSize := window(files[count:], largePack)
		if cap(arena) < size {
			limit := 4 << 20
			if largePack {
				limit = windowBytes
			}
			arena = make([]byte, min(limit, max(size, 2*cap(arena))))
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
		workers := min(8, (count+stride-1)/stride)
		// A single slow file delays emission of the entire window. Give the
		// largest files to workers first. Write the results in original order.
		large := largePack && count >= 32
		if large {
			workers = min(len(pool), runtime.GOMAXPROCS(0), (count+stride-1)/stride)
			if cap(order) < count {
				order = make([]int, windowEntries)
			}
			for i := range count {
				order[i] = i
			}
			slices.SortFunc(order[:count], func(i, j int) int { return int(files[j].Size - files[i].Size) })
		}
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
				if large {
					i = order[i]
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
			w, e := codec.CreateRawZIP(z, &entry.header)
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
