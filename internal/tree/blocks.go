package tree

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"

	"github.com/wolvever/packfs/internal/store"
	g "github.com/wolvever/packfs/sdk"
)

// On disk, group compressed chunks in immutable packs. Each recipe refers
// directly to byte ranges, so reading a file never replays old revisions.
const (
	minChunk     = 64 << 10
	maxChunk     = 1 << 20
	maxBlockPack = 8 << 20
)

type block struct {
	Key, Hash            string
	Offset, Length, Size int
}
type recipe struct {
	FormatVersion int `json:"formatVersion,omitempty"`
	Blocks        []block
	Headers       []byte `json:"headers,omitempty"`
}

func (x *Tx) recipe(key string) (recipe, error) {
	data, err := x.cached(key, 0, -1)
	if err != nil {
		return recipe{}, err
	}
	var r recipe
	if json.Unmarshal(data, &r) != nil || r.FormatVersion < 0 || r.FormatVersion > metadataVersion || len(r.Blocks) == 0 || len(r.Headers)%24 != 0 {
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
	for _, b := range r.Blocks {
		folder, id, ok := strings.Cut(strings.TrimPrefix(b.Key, "uploads/"), "/")
		if !ok || !revisionID(folder) || !revisionID(id) || b.Length < 1 || b.Size < b.Length || b.Size > maxChunk || b.Offset < 0 || b.Offset > maxBlockPack-b.Length || !validDigest(b.Hash) || !strings.HasPrefix(b.Key, "uploads/") {
			return recipe{}, errMetadata
		}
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
	jobs         [4]*chunkJob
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

// Each job owns one source chunk and one deflater. Writes and references
// are assembled by the caller in source order, even on duplicate inputs.
type chunkJob struct {
	wait       sync.WaitGroup
	raw        []byte
	compressed bytes.Buffer
	enc        *flate.Writer
	pos        int
	err        error
}

var chunkJobs = sync.Pool{New: func() any {
	return &chunkJob{raw: make([]byte, 0, maxChunk)}
}}

func (job *chunkJob) encode() {
	job.compressed.Reset()
	if job.enc == nil {
		job.enc, job.err = flate.NewWriter(&job.compressed, flate.DefaultCompression)
		if job.err != nil {
			return
		}
	} else {
		job.enc.Reset(&job.compressed)
	}
	if _, job.err = job.enc.Write(job.raw); job.err == nil {
		job.err = job.enc.Close()
	}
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
	job := w.jobs[w.done%len(w.jobs)]
	job.wait.Wait()
	w.done++
	if job.err != nil {
		return job.err
	}
	if err := w.x.ctx.Err(); err != nil {
		return err
	}
	b := &w.Blocks[job.pos]
	if earlier, ok := w.known[b.Hash]; ok {
		*b = earlier
		return nil
	}
	body := job.raw
	if job.compressed.Len() < len(body) {
		body = job.compressed.Bytes()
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
		if w.issued-w.done == len(w.jobs) {
			if err := w.consume(); err != nil {
				return err
			}
		}
		i := w.issued % len(w.jobs)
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
// to try Deflate. Short reads take the full path. A missed opportunity
// only costs space: the verifier still checks all input bytes.
func tryDeflate(data []byte) bool {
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
		w.raw = !tryDeflate(data)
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
	w.FormatVersion = metadataVersion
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

func (x *Tx) streamBlocks(dst io.Writer, s Segment) error {
	r, err := x.recipe(s.Key)
	if err != nil {
		return err
	}
	var pos int64
	var key string
	var pack []byte
	var dec io.ReadCloser
	data := make([]byte, maxChunk)
	for _, b := range r.Blocks {
		if err := x.ctx.Err(); err != nil {
			return err
		}
		var e error
		if key != b.Key {
			pack, e = x.cached(b.Key, 0, -1)
			if e != nil {
				return e
			}
			key = b.Key
		}
		if b.Offset+b.Length > len(pack) {
			return io.ErrUnexpectedEOF
		}
		packed := pack[b.Offset : b.Offset+b.Length]
		buf := data[:b.Size]
		if b.Length == b.Size {
			copy(buf, packed)
		} else {
			rd := bytes.NewReader(packed)
			if dec == nil {
				dec = flate.NewReader(rd)
			} else if e = dec.(flate.Resetter).Reset(rd, nil); e != nil {
				return e
			}
			_, e = io.ReadFull(dec, buf)
			closeErr := dec.Close()
			if e != nil {
				return e
			}
			if closeErr != nil {
				return closeErr
			}
		}
		if g.Hash(buf) != b.Hash {
			return errors.New("stored chunk checksum mismatch")
		}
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
		pos += int64(len(buf))
		if pos > s.Length {
			return Bad
		}
		if _, e = dst.Write(buf); e != nil {
			return e
		}
	}
	if pos != s.Length || len(r.Headers) != 0 {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// Bound the per-file recipe. Larger streams keep the existing raw path.
func useBlocks(size int64) bool { return size > g.SmallFile && size <= 8<<30 }
