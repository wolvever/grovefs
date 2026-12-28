package tree

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"runtime"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
	"github.com/wolvever/packfs/internal/store"
	g "github.com/wolvever/packfs/sdk"
	"golang.org/x/sync/semaphore"
)

// On disk, group compressed chunks in immutable packs. Each recipe refers
// directly to byte ranges, so reading a file never replays old revisions.
const (
	recipeVersion = 2
	minChunk      = 64 << 10
	maxChunk      = 1 << 20
	maxBlockPack  = 8 << 20
)

type block struct {
	Key, Hash            string
	Codec                string `json:"codec,omitempty"`
	Offset, Length, Size int
}
type recipe struct {
	FormatVersion int `json:"formatVersion,omitempty"`
	Blocks        []block
	Headers       []byte `json:"headers,omitempty"`
	HeaderHash    string `json:"headerSHA256,omitempty"`
}

func (x *Tx) recipe(key string) (recipe, error) {
	data, err := x.cached(key, 0, -1)
	if err != nil {
		return recipe{}, err
	}
	var r recipe
	if json.Unmarshal(data, &r) != nil || r.FormatVersion < 0 || r.FormatVersion > recipeVersion || len(r.Blocks) == 0 || len(r.Headers)%24 != 0 {
		return recipe{}, errMetadata
	}
	if r.FormatVersion == 0 {
		var legacy struct {
			Format json.RawMessage `json:"formatVersion"`
		}
		if json.Unmarshal(data, &legacy) != nil || legacy.Format != nil {
			return recipe{}, errMetadata
		}
	}
	// Readers, reuse and GC must reject malformed references alike.
	var total int64
	for _, b := range r.Blocks {
		folder, id, ok := strings.Cut(strings.TrimPrefix(b.Key, "uploads/"), "/")
		if !ok || !revisionID(folder) || !revisionID(id) || b.Length < 1 || b.Size < b.Length || b.Size > maxChunk || b.Offset < 0 || b.Offset > maxBlockPack-b.Length || !validDigest(b.Hash) || !strings.HasPrefix(b.Key, "uploads/") {
			return recipe{}, errMetadata
		}
		// Empty selects the original raw or DEFLATE representation. A
		// new recipe may reference a mix of old and new immutable packs.
		if b.Codec != "" && (r.FormatVersion < 2 || b.Codec != "zstd" || b.Length >= b.Size) {
			return recipe{}, errMetadata
		}
		total += int64(b.Size)
	}
	// Normalized chunk digests cover zeros where these bytes belong.
	// Legacy recipes predate the separate checksum.
	if (r.HeaderHash != "" || r.FormatVersion >= 2 && len(r.Headers) > 0) && r.HeaderHash != g.Hash(r.Headers) {
		return recipe{}, errMetadata
	}
	var prev int64 = -1
	for h := r.Headers; len(h) > 0; h = h[24:] {
		offset := int64(binary.LittleEndian.Uint32(h)) * 512
		if offset <= prev || offset+512 > total {
			return recipe{}, errMetadata
		}
		prev = offset
	}
	return r, nil
}

// A boundary depends on recent bytes, so an insertion does not shift all
// subsequent chunks. SHA-256 identifies content.
var gear = func() (g [256]uint64) {
	x := uint64(0x61c8864680b583eb)
	for i := range g {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		g[i] = x
	}
	return
}()

type blockWriter struct {
	x *Tx
	recipe
	known        map[string]block
	folder, key  string
	packed       bytes.Buffer
	shared       map[string]block
	jobs         [8]*chunkJob
	wide         bool
	issued, done int
	probe, raw   bool
	chunk        []byte
	roll         uint64
	sector       [512]byte
	used         int
	number       uint32
}

func (w *blockWriter) flush() error {
	if w.packed.Len() == 0 {
		return nil
	}
	if err := store.Save(w.x.ctx, w.x.DB, w.x.Key(w.key), w.packed.Bytes(), ""); err != nil {
		return err
	}
	w.packed.Reset()
	w.key = w.folder + ID()
	return nil
}

// Each job owns one source chunk and one encoder. Writes and references
// are assembled by the caller in source order, even on duplicate inputs.
type chunkJob struct {
	wait       sync.WaitGroup
	raw        []byte
	compressed []byte
	enc        *zstd.Encoder
	pos        int
	err        error
}

var chunkJobs = sync.Pool{New: func() any {
	return &chunkJob{raw: make([]byte, 0, maxChunk)}
}}

func (job *chunkJob) encode() {
	if job.enc == nil {
		job.enc, job.err = zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1),
			zstd.WithWindowSize(maxChunk), zstd.WithSingleSegment(true),
			zstd.WithLowerEncoderMem(true), zstd.WithEncoderLevel(zstd.SpeedDefault))
		if job.err != nil {
			return
		}
	}
	job.compressed = job.enc.EncodeAll(job.raw, job.compressed[:0])
}

// The normal queue has four slots. Large writes may borrow four more to
// keep the encoder busy while the oldest chunk is still in flight. Limit
// the extra chunk buffers and encoders across simultaneous requests.
const extraJobs = 4

var extraEncoders = semaphore.NewWeighted(3 * extraJobs)

func (w *blockWriter) width() int {
	if w.wide {
		return len(w.jobs)
	}
	return len(w.jobs) - extraJobs
}

func (w *blockWriter) release() {
	for _, job := range w.jobs {
		if job != nil {
			job.wait.Wait()
			chunkJobs.Put(job)
		}
	}
}

func (w *blockWriter) consume() error {
	job := w.jobs[w.done%w.width()]
	job.wait.Wait()
	w.done++
	if job.err != nil {
		return job.err
	}
	if err := w.x.ctx.Err(); err != nil {
		return err
	}
	b := &w.Blocks[job.pos]
	body := job.raw
	if len(job.compressed) < len(body) {
		body = job.compressed
		b.Codec = "zstd"
	}
	if w.packed.Len()+len(body) > maxBlockPack {
		if err := w.flush(); err != nil {
			return err
		}
	}
	b.Key, b.Offset, b.Length = w.key, w.packed.Len(), len(body)
	w.packed.Write(body)
	w.known[b.Hash] = *b
	return nil
}

func (w *blockWriter) save() error {
	if len(w.chunk) == 0 {
		return nil
	}
	sum := g.Hash(w.chunk)
	b, ok := w.known[sum]
	if !ok {
		b, ok = w.shared[sum]
	}
	if !ok {
		// A matching chunk may still be encoding. Finish its slot before
		// reusing its location. The ring holds at most eight pending jobs.
		for j := w.done; j < w.issued; j++ {
			if w.Blocks[w.jobs[j%w.width()].pos].Hash != sum {
				continue
			}
			for w.done <= j {
				if err := w.consume(); err != nil {
					return err
				}
			}
			b, ok = w.known[sum]
			break
		}
	}
	if !ok {
		if w.issued-w.done == w.width() {
			if err := w.consume(); err != nil {
				return err
			}
		}
		i := w.issued % w.width()
		job := w.jobs[i]
		if job == nil {
			job = chunkJobs.Get().(*chunkJob)
			w.jobs[i] = job
		}
		job.pos = len(w.Blocks)
		b = block{Hash: sum, Size: len(w.chunk)}
		job.raw, w.chunk = w.chunk, job.raw[:0]
		job.wait.Go(job.encode)
		w.issued++
	}
	w.Blocks = append(w.Blocks, b)
	w.chunk = w.chunk[:0]
	w.roll = 0
	return nil
}

func (w *blockWriter) feed(data []byte) error {
	if w.chunk == nil && len(data) > 0 {
		w.chunk = make([]byte, 0, maxChunk)
	}
	for len(data) > 0 {
		// The first possible boundary is minChunk. Each left shift
		// removes one bit, so only the last 64 bytes can affect it.
		start := max(0, minChunk-64-len(w.chunk))
		n := min(len(data), maxChunk-len(w.chunk))
		roll := w.roll
		for i := start; i < n; i++ {
			roll = (roll << 1) + gear[data[i]]
			if roll&0x3ffff == 0 && len(w.chunk)+i+1 >= minChunk {
				n = i + 1
				break
			}
		}
		w.roll = roll
		w.chunk = append(w.chunk, data[:n]...)
		data = data[n:]
		if len(w.chunk) == maxChunk || len(w.chunk) >= minChunk && roll&0x3ffff == 0 {
			if err := w.save(); err != nil {
				return err
			}
		}
	}
	return nil
}

// Repeated four-byte strings in the first 8 KiB are a cheap signal
// to try compression. Short reads take the full path. A missed opportunity
// only costs space: the verifier still checks all input bytes.
func tryCompression(data []byte) bool {
	if len(data) < 8192 {
		return true
	}
	var seen [1024]uint32
	repeats := 0
	for i := range 8192 - 3 {
		v := binary.LittleEndian.Uint32(data[i:])
		j := v * 0x9e3779b1 >> 22
		if seen[j] == v {
			repeats++
			if repeats == 16 {
				return true
			}
		}
		seen[j] = v
	}
	return false
}

func (w *blockWriter) Write(data []byte) (int, error) {
	n := len(data)
	if err := w.x.ctx.Err(); err != nil {
		return 0, err
	}
	if w.probe {
		w.probe = false
		w.raw = !tryCompression(data)
	}
	if w.raw {
		return n, nil
	}
	for len(data) > 0 {
		k := copy(w.sector[w.used:], data)
		data = data[k:]
		w.used += k
		if w.used != 512 {
			continue
		}
		// Git rewrites mtime and checksum in each ustar header. Save the
		// original bytes before chunking. Even false matches are reversible.
		if len(w.Headers) < 2<<20 && string(w.sector[257:262]) == "ustar" {
			w.Headers = binary.LittleEndian.AppendUint32(w.Headers, w.number)
			w.Headers = append(w.Headers, w.sector[136:156]...)
			clear(w.sector[136:156])
		}
		if err := w.feed(w.sector[:]); err != nil {
			return n - len(data), err
		}
		w.number++
		w.used = 0
	}
	return n, nil
}

func blocked(key string) bool { return strings.HasSuffix(key, ".blocks") }

func (x *Tx) diskBlob(base *Tx, id string, first int, parts []g.Part, v *Entry, shared map[string]block) error {
	folder := "uploads/" + id + "/"
	w := blockWriter{x: x, shared: shared, known: make(map[string]block), key: folder + ID(), folder: folder}
	if v.Size >= maxBlockPack && runtime.GOMAXPROCS(0) >= len(w.jobs) && extraEncoders.TryAcquire(extraJobs) {
		w.wide = true
		defer extraEncoders.Release(extraJobs)
	}
	defer w.release()
	// A single staged part is already a valid standalone object. Keep
	// it if the sample or the actual savings do not justify a recipe.
	adaptive := len(parts) == 1 && v.Size < maxBlockPack
	w.probe = adaptive
	// Only reuse extents reachable from the original head.
	// Collection changes the head generation, so a racing commit must retry.
	old, err := base.Lookup(v.Path)
	if err != nil && !errors.Is(err, Missing) {
		return err
	}
	if len(old.Data) == 1 && blocked(old.Data[0].Key) {
		r, e := x.recipe(old.Data[0].Key)
		if e != nil {
			return e
		}
		for _, b := range r.Blocks {
			w.known[b.Hash] = b
		}
	}
	crc, err := newVerifier(nil, parts).verifyBlob(x.ctx, x.Tree, id, first, parts, nil, &w)
	if err != nil {
		return err
	}
	if err = w.feed(w.sector[:w.used]); err != nil {
		return err
	}
	if err = w.save(); err != nil {
		return err
	}
	for w.done < w.issued {
		if err = w.consume(); err != nil {
			return err
		}
	}
	w.FormatVersion = recipeVersion
	if len(w.Headers) > 0 {
		w.HeaderHash = g.Hash(w.Headers)
	}
	metadata := JSON(w.recipe)
	if adaptive && (w.raw || int64(w.packed.Len()+len(metadata)) >= v.Size-v.Size/32) {
		v.CRC = crc
		v.Data = []Segment{{Key: partKey(id, first), Length: v.Size}}
		return nil
	}
	if err = w.flush(); err != nil {
		return err
	}
	key := folder + ID() + ".blocks"
	if err = store.Save(x.ctx, x.DB, x.Key(key), metadata, ""); err != nil {
		return err
	}
	// Only share blocks after verification and persistence. The map dies
	// with the upload. No other transaction can publish or collect these keys.
	if shared != nil {
		for _, b := range w.Blocks {
			if len(shared) >= 4096 {
				break
			}
			shared[b.Hash] = b
		}
	}
	v.CRC = crc
	v.Data = []Segment{{Key: key, Length: v.Size}}
	return nil
}

// Each reader already needs one chunk. Limit extra 1 MiB buffers across all
// readers and fall back to serial decoding under load. Never wait for space
// while holding a writer that another request may need.
const maxExtraDecoders = 24

var extraDecoders = semaphore.NewWeighted(maxExtraDecoders)

type blockDecoder struct {
	ready sync.WaitGroup
	src   bytes.Reader
	dec   io.ReadCloser
	zstd  *zstd.Decoder
	raw   []byte
	err   error
}

func (d *blockDecoder) decode(b block, src []byte) error {
	if d.raw == nil {
		d.raw = make([]byte, maxChunk)
	}
	d.raw = d.raw[:b.Size]
	if b.Codec == "zstd" {
		if err := d.decodeZstd(src); err != nil {
			return err
		}
	} else if b.Length == b.Size {
		copy(d.raw, src)
	} else {
		d.src.Reset(src)
		defer d.src.Reset(nil)
		if d.dec == nil {
			d.dec = flate.NewReader(&d.src)
		} else if err := d.dec.(flate.Resetter).Reset(&d.src, nil); err != nil {
			return err
		}
		// A full destination alone cannot distinguish a clean end from a
		// truncated stream or extra decoded bytes.
		_, err := io.ReadFull(d.dec, d.raw)
		if err == nil {
			var tail [1]byte
			if n, end := d.dec.Read(tail[:]); n != 0 || end != io.EOF || d.src.Len() != 0 {
				err = Bad
			}
		}
		closeErr := d.dec.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	if g.Hash(d.raw) != b.Hash {
		return errors.New("stored chunk checksum mismatch")
	}
	return nil
}

func (x *Tx) streamBlocks(dst io.Writer, s Segment) error {
	return x.decodeBlocks(dst, s, 4)
}

func (x *Tx) decodeBlocks(dst io.Writer, s Segment, workers int) error {
	r, err := x.recipe(s.Key)
	if err != nil {
		return err
	}
	n := min(workers, len(r.Blocks), runtime.GOMAXPROCS(0))
	if n > 1 && extraDecoders.TryAcquire(int64(n-1)) {
		defer extraDecoders.Release(int64(n - 1))
	} else {
		n = 1
	}
	slots := make([]blockDecoder, n)
	defer func() {
		for i := range slots {
			slots[i].ready.Wait()
			if slots[i].zstd != nil {
				slots[i].zstd.Close()
			}
		}
	}()

	var pos int64
	// Drain the ring before changing packs. Concurrent jobs share one
	// immutable pack even when old chunks come from several revisions.
	for len(r.Blocks) > 0 {
		if err = x.ctx.Err(); err != nil {
			return err
		}
		key := r.Blocks[0].Key
		pack, e := x.cached(key, 0, -1)
		if e != nil {
			return e
		}
		end := 1
		for end < len(r.Blocks) && r.Blocks[end].Key == key {
			end++
		}
		width := min(n, end)
		for i := 0; i < end+width; i++ {
			slot := &slots[i%width]
			if i >= width {
				slot.ready.Wait()
				if slot.err != nil {
					return slot.err
				}
				if err = x.ctx.Err(); err != nil {
					return err
				}
				if pos+int64(len(slot.raw)) > s.Length {
					return Bad
				}
				if err = r.restoreHeaders(slot.raw, pos); err != nil {
					return err
				}
				wrote, err := dst.Write(slot.raw)
				if err != nil {
					return err
				}
				if wrote != len(slot.raw) {
					return io.ErrShortWrite
				}
				pos += int64(wrote)
			}
			if i >= end {
				continue
			}
			b := r.Blocks[i]
			if b.Offset+b.Length > len(pack) {
				return io.ErrUnexpectedEOF
			}
			src := pack[b.Offset : b.Offset+b.Length]
			if width == 1 {
				slot.err = slot.decode(b, src)
			} else {
				slot.ready.Go(func() { slot.err = slot.decode(b, src) })
			}
		}
		r.Blocks = r.Blocks[end:]
	}
	if pos != s.Length || len(r.Headers) != 0 {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// Restore original TAR bytes in output order after the normalized chunk
// passes verification. One header can straddle two chunks.
func (r *recipe) restoreHeaders(buf []byte, pos int64) error {
	for len(r.Headers) > 0 {
		start := int64(binary.LittleEndian.Uint32(r.Headers))*512 + 136 - pos
		if start >= int64(len(buf)) {
			break
		}
		if start <= -20 {
			return Bad
		}
		copy(buf[max(0, start):], r.Headers[4+max(0, -start):24])
		if start+20 > int64(len(buf)) {
			break
		}
		r.Headers = r.Headers[24:]
	}
	return nil
}

// Bound the per-file recipe. Larger streams keep the existing raw path.
func useBlocks(size int64) bool { return size > g.SmallFile && size <= 8<<30 }
