package tree

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"runtime"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/codec"
	"github.com/wolvever/packfs/internal/store"
	"golang.org/x/sync/semaphore"
)

// On disk, group compressed chunks in immutable packs. Each recipe refers
// directly to byte ranges, so reading a file never replays old revisions.
const (
	recipeVersion = 2
	minChunk      = api.MinChunk
	maxChunk      = api.MaxChunk
	maxBlockPack  = api.MaxBlockPack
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

func blockObjectID(s string) bool {
	if revisionID(s) {
		return true
	}
	if len(s) == 0 || len(s) > 10 {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s == "0" || s[0] != '0'
}

// Bind a stored recipe to its relative key so a backup can move to a
// different storage prefix. Replay packs keep their original JSON bytes.
func (x *Tx) storedRecipe(key string, raw []byte) []byte {
	if x.recording() || x.rebuilding != nil {
		raw = bytes.Clone(raw)
	}
	return checkedRecord(key, raw)
}

func (x *Tx) recipe(key string) (recipe, error) {
	data, err := x.cached(key, 0, -1)
	if err != nil {
		return recipe{}, metadataReadError(key, err)
	}
	var r recipe
	if !validRecord(key, data) || json.Unmarshal(data, &r) != nil || r.FormatVersion < 0 || r.FormatVersion > recipeVersion || len(r.Blocks) == 0 || len(r.Headers)%24 != 0 {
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
		if !ok || !revisionID(folder) || !blockObjectID(id) || b.Length < 1 || b.Size < b.Length || b.Size > maxChunk || b.Offset < 0 || b.Offset > maxBlockPack-b.Length || !validDigest(b.Hash) || !strings.HasPrefix(b.Key, "uploads/") {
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
	if (r.HeaderHash != "" || r.FormatVersion >= 2 && len(r.Headers) > 0) && r.HeaderHash != api.Hash(r.Headers) {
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

// Reuse the SDK Gear table so client chunk negotiation matches server recipes.
var gear = codec.GearTable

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
	sum := api.Hash(w.chunk)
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
		if len(w.Headers)+24 <= 2<<20 && string(w.sector[257:262]) == "ustar" {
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

func (x *Tx) diskBlob(base *Tx, id string, first int, parts []api.Part, v *Entry, shared map[string]block) error {
	return x.chunkBlob(base, id, first, parts, v, shared, true)
}

func (x *Tx) chunkBlob(base *Tx, id string, first int, parts []api.Part, v *Entry, shared map[string]block, adaptive bool) error {
	folder := "uploads/" + id + "/"
	w := blockWriter{x: x, shared: shared, known: make(map[string]block), key: folder + ID(), folder: folder}
	if v.Size >= maxBlockPack && runtime.GOMAXPROCS(0) >= len(w.jobs) && extraEncoders.TryAcquire(extraJobs) {
		w.wide = true
		defer extraEncoders.Release(extraJobs)
	}
	defer w.release()
	// A single staged part is already a valid standalone object. Keep
	// it if the sample or the actual savings do not justify a recipe.
	adaptive = adaptive && len(parts) == 1 && v.Size < maxBlockPack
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
		w.HeaderHash = api.Hash(w.Headers)
	}
	key := folder + ID() + ".blocks"
	metadata := JSON(w.recipe)
	stored := x.storedRecipe(key, metadata)
	if adaptive && (w.raw || int64(w.packed.Len()+len(stored)) >= v.Size-v.Size/32) {
		v.CRC = crc
		v.Data = []Segment{{Key: partKey(id, first), Length: v.Size}}
		return nil
	}
	if err = w.flush(); err != nil {
		return err
	}
	if err = store.Save(x.ctx, x.DB, x.Key(key), stored, ""); err != nil {
		return err
	}
	if x.recording() {
		if err := x.replay.recipe(key, metadata); err != nil {
			return err
		}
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

// A decoder owns up to 1 MiB of output plus its codec's workspace. Reuse
// them across reads without pinning memory when the pool is idle.
var idleDecoders = sync.Pool{New: func() any { return new(blockDecoder) }}

func (d *blockDecoder) release() {
	d.ready.Wait()
	if d.err == nil {
		idleDecoders.Put(d)
	} else if d.zstd != nil {
		d.zstd.Close()
	}
}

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
	if api.Hash(d.raw) != b.Hash {
		return errors.New("stored chunk checksum mismatch")
	}
	return nil
}

func (x *Tx) streamBlocks(dst io.Writer, s Segment) error {
	return x.decodeBlocks(dst, s, 4)
}

// Limit the read itself. The cache budget only applies after a load, and
// valid chunk offsets can still point into an oversized replacement object.
func (x *Tx) blockPack(key string) ([]byte, error) {
	return x.cachedRange(key, 0, -1, func() ([]byte, error) {
		r, _, err := x.DB.Get(x.ctx, x.Key(key), 0, -1)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(r, maxBlockPack+1))
		err = finishRead(r, err)
		if len(data) > maxBlockPack {
			return nil, errors.New("stored chunk pack exceeds size limit")
		}
		return data, err
	})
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
	slots := make([]*blockDecoder, n)
	for i := range slots {
		slots[i] = idleDecoders.Get().(*blockDecoder)
	}
	defer func() {
		for _, slot := range slots {
			slot.release()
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
		pack, e := x.blockPack(key)
		if e != nil {
			return e
		}
		end := 1
		for end < len(r.Blocks) && r.Blocks[end].Key == key {
			end++
		}
		width := min(n, end)
		for i := 0; i < end+width; i++ {
			slot := slots[i%width]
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
func useBlocks(size int64) bool { return size > api.SmallFile && size <= api.MaxChunkFile }

func validateHeaders(headers []byte, headerHash string, total int64) error {
	if len(headers) == 0 {
		if headerHash != "" {
			return Bad
		}
		return nil
	}
	if len(headers)%24 != 0 || len(headers) > 2<<20 {
		return Bad
	}
	if headerHash != api.Hash(headers) {
		return Bad
	}
	var prev int64 = -1
	for h := headers; len(h) > 0; h = h[24:] {
		offset := int64(binary.LittleEndian.Uint32(h)) * 512
		if offset <= prev || offset+512 > total {
			return Bad
		}
		prev = offset
	}
	return nil
}

func (x *Tx) baseChunkMap(filePath string, reuseAll bool) (map[string]block, error) {
	known := make(map[string]block)
	if x == nil || x.ID == "0" {
		return known, nil
	}
	load := func(v Entry) error {
		if len(v.Data) != 1 || !blocked(v.Data[0].Key) {
			return nil
		}
		r, err := x.recipe(v.Data[0].Key)
		if err != nil {
			return err
		}
		for _, b := range r.Blocks {
			if len(known) >= 65536 {
				break
			}
			if _, exists := known[b.Hash]; !exists {
				known[b.Hash] = b
			}
		}
		return nil
	}
	old, err := x.Lookup(filePath)
	if err == nil {
		if err = load(old); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, Missing) {
		return nil, err
	}
	if reuseAll {
		scanned := 0
		for _, p := range x.Pages {
			if scanned >= 16 || len(known) >= 4096 {
				break
			}
			if err = x.load(p); err != nil {
				return nil, err
			}
			for _, row := range p.ordered {
				if row.Path == filePath || len(row.Data) != 1 || !blocked(row.Data[0].Key) {
					continue
				}
				scanned++
				if err = load(row); err != nil {
					return nil, err
				}
				if scanned >= 16 || len(known) >= 4096 {
					break
				}
			}
		}
	}
	return known, nil
}

// KnownChunks reports which candidate chunk digests already exist in verified
// recipes of the specified base revision inside this root.
func (t *Tree) KnownChunks(ctx context.Context, req api.ChunkQuery) (api.ChunkKnown, error) {
	var out api.ChunkKnown
	if !api.Valid(req.Path) || len(req.Hashes) > 100000 {
		return out, Bad
	}
	if req.Base == "" || req.Base == "0" || len(req.Hashes) == 0 {
		out.Known = []string{}
		return out, nil
	}
	if !revisionID(req.Base) {
		return out, Bad
	}
	base, err := t.Open(ctx, req.Base)
	if err != nil {
		return out, err
	}
	known, err := base.baseChunkMap(req.Path, t.ReuseChunks)
	if err != nil {
		return out, err
	}
	seen := make(map[string]struct{})
	out.Known = make([]string, 0)
	for _, h := range req.Hashes {
		if !validDigest(h) {
			return api.ChunkKnown{}, Bad
		}
		if _, dup := seen[h]; dup {
			continue
		}
		if _, ok := known[h]; ok {
			seen[h] = struct{}{}
			out.Known = append(out.Known, h)
		}
	}
	return out, nil
}

// verifyAndSaveChunked validates client-negotiated chunk recipes against verified
// chunkpack bytes and base recipes, writes the immutable .blocks recipe, and
// verifies full-file SHA-256 in a single decode pass unless TrustClientSHA256 is enabled.
func (x *Tx) verifyAndSaveChunked(base *Tx, id string, cf api.ChunkFile, parts []api.Part, loadPack func(int) ([]byte, error), v *Entry, shared map[string]block) error {
	if err := validateHeaders(cf.Headers, cf.HeaderHash, cf.File.Size); err != nil {
		return err
	}
	known, err := base.baseChunkMap(cf.File.Path, x.ReuseChunks)
	if err != nil {
		return err
	}
	var dec blockDecoder
	defer func() {
		if dec.zstd != nil {
			dec.zstd.Close()
		}
	}()
	fullVerify := !x.TrustClientSHA256
	h := sha256.New()
	crc := crc32.NewIEEE()
	restorer := recipe{Headers: cf.Headers}
	var pos int64
	var lastBaseKey string
	var lastBasePack []byte

	blocks := make([]block, len(cf.Blocks))
	var total int64
	for i, cb := range cf.Blocks {
		if err := x.ctx.Err(); err != nil {
			return err
		}
		if cb.Size < 1 || cb.Size > maxChunk || !validDigest(cb.Hash) {
			return Bad
		}
		total += int64(cb.Size)
		if cb.PackPart == -1 {
			b, ok := known[cb.Hash]
			if !ok && shared != nil {
				b, ok = shared[cb.Hash]
			}
			if !ok || b.Size != cb.Size {
				return Conflict
			}
			blocks[i] = b
			if fullVerify {
				srcPack := lastBasePack
				if b.Key != lastBaseKey {
					srcPack, err = x.blockPack(b.Key)
					if err != nil {
						return err
					}
					lastBaseKey = b.Key
					lastBasePack = srcPack
				}
				if b.Offset < 0 || b.Length < 1 || b.Offset > len(srcPack)-b.Length {
					return io.ErrUnexpectedEOF
				}
				if err := dec.decode(b, srcPack[b.Offset:b.Offset+b.Length]); err != nil {
					return err
				}
				if err := restorer.restoreHeaders(dec.raw, pos); err != nil {
					return err
				}
				h.Write(dec.raw)
				crc.Write(dec.raw)
				pos += int64(len(dec.raw))
			}
			continue
		}
		if cb.PackPart < 0 || cb.PackPart >= len(parts) || parts[cb.PackPart].Kind != "chunkpack" {
			return Bad
		}
		pack, err := loadPack(cb.PackPart)
		if err != nil {
			return err
		}
		if cb.Length < 1 || cb.Length > cb.Size || cb.Offset < 0 || cb.Offset > len(pack)-cb.Length {
			return Bad
		}
		if cb.Codec != "" && (cb.Codec != "zstd" || cb.Length >= cb.Size) {
			return Bad
		}
		b := block{
			Key:    partKey(id, cb.PackPart),
			Hash:   cb.Hash,
			Codec:  cb.Codec,
			Offset: cb.Offset,
			Length: cb.Length,
			Size:   cb.Size,
		}
		if err := dec.decode(b, pack[b.Offset:b.Offset+b.Length]); err != nil {
			return Bad
		}
		if fullVerify {
			if err := restorer.restoreHeaders(dec.raw, pos); err != nil {
				return err
			}
			h.Write(dec.raw)
			crc.Write(dec.raw)
			pos += int64(len(dec.raw))
		}
		blocks[i] = b
	}
	if total != cf.File.Size {
		return Bad
	}
	if fullVerify {
		if pos != cf.File.Size || len(restorer.Headers) != 0 || hex.EncodeToString(h.Sum(nil)) != cf.File.Digest {
			return Bad
		}
		v.CRC = crc.Sum32()
		v.Verification = ""
	} else {
		v.CRC = cf.CRC
		v.Verification = "chunks"
	}
	r := recipe{
		FormatVersion: recipeVersion,
		Blocks:        blocks,
		Headers:       cf.Headers,
		HeaderHash:    cf.HeaderHash,
	}
	key := "uploads/" + id + "/" + ID() + ".blocks"
	metadata := JSON(r)
	if err := store.Save(x.ctx, x.DB, x.Key(key), x.storedRecipe(key, metadata), ""); err != nil {
		return err
	}
	if x.recording() {
		if err := x.replay.recipe(key, metadata); err != nil {
			return err
		}
	}
	seg := Segment{Key: key, Length: cf.File.Size}
	if shared != nil {
		for _, b := range blocks {
			if len(shared) >= 4096 {
				break
			}
			shared[b.Hash] = b
		}
	}
	v.Data = []Segment{seg}
	return nil
}
