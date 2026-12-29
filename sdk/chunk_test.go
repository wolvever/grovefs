package packfs

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func TestChunkPlanBudget(t *testing.T) {
	var planned atomic.Int64
	if reserveChunkPlan(&planned, 257<<20) || !reserveChunkPlan(&planned, 240<<20) ||
		reserveChunkPlan(&planned, 32<<20) || !reserveChunkPlan(&planned, 16<<20) ||
		reserveChunkPlan(&planned, 1) || planned.Load() != 256<<20 {
		t.Fatalf("incorrect chunk budget: %d", planned.Load())
	}
}

func TestChunkScanAndMultipartSwitch(t *testing.T) {
	local := t.TempDir()
	name := filepath.Join(local, "input")
	content := bytes.Repeat([]byte("chunked"), 1<<20)
	if err := os.WriteFile(name, content, 0600); err != nil {
		t.Fatal(err)
	}
	when := time.Unix(1234567890, 0)
	if err := os.Chtimes(name, when, when); err != nil {
		t.Fatal(err)
	}
	o := Options{ChunkFiles: true, PartMiB: 5, chunkCandidate: true}
	files, _, err := inspect(t.Context(), local, "/", o)
	if err != nil {
		t.Fatal(err)
	}
	v := files["/input"]
	canRetain := (runtime.GOOS == "linux" || runtime.GOOS == "darwin") && v.identity[3] != 0
	if v.Digest != Hash(content) || (v.chunks != nil) != canRetain || v.chunks != nil && v.chunks.digest != v.Digest || len(v.partHashes) != 0 || v.checksum != nil {
		t.Fatal("unexpected chunk scan")
	}
	// Prepared inventories can be used for an ordinary multipart upload later.
	inv, err := Prepare(t.Context(), local, "/", o)
	if err != nil {
		t.Fatal(err)
	}
	part := inv.items["/input"]
	if len(part.partHashes) != 2 || part.checksum == nil || part.Digest != v.Digest {
		t.Fatal("missing multipart hashes")
	}
	opts := o
	opts.chunkCandidate = false
	unknown, _, err := inspect(t.Context(), local, "/", opts)
	if err != nil || unknown["/input"].chunks != nil || unknown["/input"].Digest != v.Digest {
		t.Fatal("uncached scan should compare only digests", err)
	}
	opts = o
	opts.Verify = true
	checked, _, err := inspect(t.Context(), local, "/", opts)
	if err != nil || checked["/input"].chunks != nil {
		t.Fatal("verification must rescan the source", err)
	}
	// The source could change between selection and send, even when the
	// server has every advertised chunk and no body needs another read.
	content[0] ^= 1
	if err := os.WriteFile(name, content, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(name, when, when); err != nil {
		t.Fatal(err)
	}
	if v.chunks == nil {
		// With weak timestamps push must run the ordinary digest check.
		_, err := (&Client{}).push(t.Context(), local, "/", o, files, []string{"/input"}, nil, Plan{})
		if err == nil || err.Error() != "source changed during chunking" {
			t.Fatalf("same-size rewrite escaped digest check: %v", err)
		}
		return
	}
	known := make(map[string]bool)
	for _, h := range v.chunks.hashes {
		known[h] = true
	}
	if _, _, err := buildChunkFile(t.Context(), name, v.File, *v.chunks, known, 0, t.TempDir(), 0); err == nil {
		t.Fatal("stale chunk plan accepted")
	}
}

func TestChunkPlanReadBoundaries(t *testing.T) {
	input := make([]byte, 3*MaxChunk+297)
	rand.New(rand.NewSource(7)).Read(input)
	// Place headers on both sides of the 32 KiB input buffer boundary.
	for _, i := range []int{0, 63, 64, 2321, 4300, 6101} {
		copy(input[i*512+257:], "ustar")
	}
	orig := bytes.Clone(input)
	plan, err := scanChunkPlan(t.Context(), bytes.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	var chunks []plannedChunk
	scanner := newChunkScanner(t.Context(), func(sum string, off int64, buf []byte) error {
		chunks = append(chunks, plannedChunk{sum, off, len(buf)})
		return nil
	})
	for data := input; len(data) != 0; {
		n := min(len(data), 509)
		if _, err := scanner.Write(data[:n]); err != nil {
			t.Fatal(err)
		}
		data = data[n:]
	}
	digest, crc, err := scanner.Finish()
	if err != nil || digest != Hash(orig) || plan.digest != digest || plan.crc != crc || !bytes.Equal(plan.headers, scanner.headers) || !reflect.DeepEqual(plan.chunks, chunks) || !bytes.Equal(input, orig) {
		t.Fatal("chunk plan changed with read size", err)
	}
	for i := 0; i < len(plan.headers); i += 24 {
		off := int(binary.LittleEndian.Uint32(plan.headers[i:]))*512 + 136
		if !bytes.Equal(input[off:off+20], plan.headers[i+4:i+24]) {
			t.Fatal("invalid header offset", off)
		}
	}
}

// Cross both the encoder ring and a pack boundary with raw, compressed,
// repeated and already known chunks. All references must stay in input order.
func TestChunkPackingWindowReuse(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	src := make([]byte, 0, 18*MaxChunk)
	var plan chunkedPlan
	for i := range 18 {
		chunk := make([]byte, MaxChunk-197*i)
		switch {
		case i == 17:
			chunk = src[:MaxChunk]
		case i%3 != 1:
			rng.Read(chunk)
		}
		plan.chunks = append(plan.chunks, plannedChunk{Hash(chunk), int64(len(src)), len(chunk)})
		src = append(src, chunk...)
	}
	plan.digest, plan.size = Hash(src), int64(len(src))
	f := File{Path: "/input", Digest: plan.digest, Size: plan.size}
	name := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(name, src, 0600); err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{plan.chunks[2].hash: true}
	cf, packs, err := buildChunkFile(t.Context(), name, f, plan, known, 5, t.TempDir(), 32<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(packs) != 2 || len(cf.Blocks) != len(plan.chunks) || cf.Blocks[0] != cf.Blocks[17] {
		t.Fatal("wrong chunk layout")
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	for i, b := range cf.Blocks {
		c := plan.chunks[i]
		if b.Hash != c.hash || b.Size != c.size {
			t.Fatal("wrong chunk order", i)
		}
		if known[c.hash] {
			if b.PackPart != -1 {
				t.Fatal("uploaded known chunk", i)
			}
			continue
		}
		raw := packs[b.PackPart-5].data[b.Offset : b.Offset+b.Length]
		if b.Codec == "zstd" {
			raw, err = dec.DecodeAll(raw, nil)
			if err != nil {
				t.Fatal(err)
			}
		}
		if !bytes.Equal(raw, src[c.offset:c.offset+int64(c.size)]) {
			t.Fatal("wrong chunk data", i)
		}
	}
	// A preceding file can leave room for exactly one pack in memory.
	dir := t.TempDir()
	_, tail, err := buildChunkFile(t.Context(), name, f, plan, known, 5, dir, packs[0].part.Size)
	if err != nil {
		t.Fatal(err)
	}
	if len(tail) != 2 || !bytes.Equal(tail[0].data, packs[0].data) || tail[1].data != nil || tail[1].path == "" {
		t.Fatal("upload exceeded its remaining memory budget")
	}
	onDisk, err := os.ReadFile(tail[1].path)
	if err != nil || !bytes.Equal(onDisk, packs[1].data) {
		t.Fatal("spilled chunk data changed", err)
	}
	tail[1].cleanup()
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Fatal("chunk spill left files behind", err)
	}
	src[plan.chunks[8].offset] ^= 1
	if err := os.WriteFile(name, src, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := buildChunkFile(t.Context(), name, f, plan, known, 0, t.TempDir(), 0); err == nil {
		t.Fatal("source changed during chunking")
	}
}

func TestChunkHeaderBudget(t *testing.T) {
	s := newChunkScanner(t.Context(), nil)
	s.headers = make([]byte, maxChunkHeaders/24*24)
	sector := make([]byte, 512)
	copy(sector[257:], "ustar")
	if _, err := s.Write(sector); err != nil {
		t.Fatal(err)
	}
	if len(s.headers) > maxChunkHeaders || !bytes.Equal(s.chunk, sector) {
		t.Fatal("last header exceeded recipe budget")
	}
}

// Measure encoding separately from scanning and the query for known chunks.
func BenchmarkChunkPack(b *testing.B) {
	name := os.Getenv("PACKFS_BENCH_FILE")
	if name == "" {
		b.Skip("set PACKFS_BENCH_FILE to a large input file")
	}
	plan, err := chunkPlan(b.Context(), name)
	if err != nil {
		b.Fatal(err)
	}
	f := File{Path: "/input", Digest: plan.digest, Size: plan.size}
	tmp := b.TempDir()
	b.SetBytes(f.Size)
	for b.Loop() {
		out, packs, err := buildChunkFile(b.Context(), name, f, plan, nil, 0, tmp, 32<<20)
		if err != nil {
			b.Fatal(err)
		}
		var n int64
		for _, p := range packs {
			n += p.part.Size
			p.cleanup()
		}
		if len(out.Blocks) != len(plan.chunks) {
			b.Fatal("incomplete pack")
		}
		b.ReportMetric(float64(n), "stored")
	}
}
