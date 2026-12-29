package packfs

import (
	"bytes"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestChunkScanAndMultipartSwitch(t *testing.T) {
	local := t.TempDir()
	name := filepath.Join(local, "input")
	content := bytes.Repeat([]byte("chunked"), 1<<20)
	if err := os.WriteFile(name, content, 0600); err != nil {
		t.Fatal(err)
	}
	o := Options{ChunkFiles: true, PartMiB: 5}
	files, _, err := inspect(t.Context(), local, "/", o)
	if err != nil {
		t.Fatal(err)
	}
	v := files["/input"]
	if v.Digest != Hash(content) || len(v.partHashes) != 0 || v.checksum != nil {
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
