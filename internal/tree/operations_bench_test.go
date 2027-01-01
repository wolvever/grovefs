package tree

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

// Measure a real disk head with a warm view and 10,240 file rows.
// Keep the setup outside the timers and read the head on every lookup.
func BenchmarkOperations(b *testing.B) {
	ctx := b.Context()
	t := &Tree{DB: store.Disk(b.TempDir()), Root: "bench", Cache: NewCache(64 << 20)}
	h := Head{}
	id := ID()
	for range 32 {
		parent := ID()
		h.History = append(h.History, Receipt{Revision: packfs.Revision{ID: id, Parent: parent}, Token: ID(), Hash: packfs.Hash([]byte("op"))})
		id = parent
	}
	v := View{Revision: h.History[0].Revision, Counts: &Counts{Files: 10240}}
	save := func(key string, value []byte) {
		if err := store.Save(ctx, t.DB, t.Key(key), value, ""); err != nil {
			b.Fatal(err)
		}
	}
	for i := 0; i < 10240; i += pageSize {
		entries := make([]Entry, pageSize)
		for j := range entries {
			entries[j] = Entry{File: packfs.File{Path: fmt.Sprintf("/file%05d", i+j), Digest: packfs.Hash(nil)}}
		}
		p := &Page{Key: "pages/" + ID(), Max: entries[pageSize-1].Path}
		save(p.Key, JSON(entries))
		v.Pages = append(v.Pages, p)
	}
	save("views/"+v.ID, encodeView(v))
	save("head", encodeHead(h))
	x, e := t.Open(ctx, "")
	if e != nil {
		b.Fatal(e)
	}
	if rows, err := x.Scan("/", "", 0); err != nil || len(rows) != 10240 {
		b.Fatal(err, len(rows))
	}
	b.Run("Stat", func(b *testing.B) {
		for b.Loop() {
			y, e := t.Open(ctx, "")
			if e != nil {
				b.Fatal(e)
			}
			if _, e = y.Lookup("/file07500"); e != nil {
				b.Fatal(e)
			}
		}
	})
	for _, n := range []int{100, 10000} {
		b.Run(fmt.Sprintf("Scan%d", n), func(b *testing.B) {
			for b.Loop() {
				rows, err := x.Scan("/", "/file00075", n)
				if err != nil || len(rows) != n || rows[0].Path != "/file00076" {
					b.Fatal(err, len(rows))
				}
			}
		})
	}
}

// Exercise boundary detection on an unchanged blob. Exclude compression and disk writes.
func BenchmarkReusedBlocks(b *testing.B) {
	raw := bytes.Repeat([]byte("repeated input0123456789"), 1<<19)
	w := blockWriter{x: &Tx{ctx: b.Context()}, known: map[string]block{}}
	defer w.release()
	if e := w.feed(raw); e != nil {
		b.Fatal(e)
	}
	if e := w.save(); e != nil {
		b.Fatal(e)
	}
	for w.done < w.issued {
		if e := w.consume(); e != nil {
			b.Fatal(e)
		}
	}
	b.SetBytes(int64(len(raw)))
	for b.Loop() {
		w.chunk = w.chunk[:0]
		w.roll = 0
		w.Blocks = w.Blocks[:0]
		if err := w.feed(raw); err != nil {
			b.Fatal(err)
		}
		if err := w.save(); err != nil {
			b.Fatal(err)
		}
	}
}

// Reference the original byte-at-a-time algorithm. A different split would
// force clients to store new chunks when they next update old revisions.
func TestChunkBoundaries(t *testing.T) {
	var hash uint64
	raw := make([]byte, 3*maxChunk+103)
	rng := rand.New(rand.NewPCG(2, 9))
	for i := range raw {
		raw[i] = byte(rng.Uint32())
	}
	var expected []block
	w := blockWriter{known: map[string]block{}, chunk: make([]byte, 0, maxChunk)}
	start := 0
	for i, v := range raw {
		hash = hash<<1 + gear[v]
		n := i + 1 - start
		if n >= minChunk && (hash&0x3ffff == 0 || n == maxChunk) || i+1 == len(raw) {
			b := block{Size: n, Hash: packfs.Hash(raw[start : i+1])}
			expected = append(expected, b)
			w.known[b.Hash] = b
			start = i + 1
			hash = 0
		}
	}
	for _, step := range []int{1, 63, 512, minChunk - 1, minChunk + 1, len(raw)} {
		w.Blocks = nil
		for i := 0; i < len(raw); i += step {
			if err := w.feed(raw[i:min(len(raw), i+step)]); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.save(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(expected, w.Blocks) {
			t.Fatalf("split changed for step %d", step)
		}
	}
}

func TestOrderedScanIsolation(t *testing.T) {
	ctx := t.Context()
	db := &Tree{DB: store.Disk(t.TempDir()), Root: "data", Cache: NewCache(16 << 20)}
	writer, e := db.Open(ctx, "")
	ok(t, e)
	for i := range 601 {
		ok(t, writer.Set(Entry{File: packfs.File{Path: fmt.Sprintf("/d/%03d", i)}}))
	}
	ok(t, writer.Set(Entry{File: packfs.File{Path: "/da/other"}}))
	v, e := writer.Commit("", "")
	ok(t, e)
	a, e := db.Open(ctx, v.ID)
	ok(t, e)
	out, e := a.Scan("/d", "/d/510", 4)
	ok(t, e)
	if len(out) != 4 || out[0].Path != "/d/511" || out[3].Path != "/d/514" {
		t.Fatal(out)
	}
	out[0].Path = "mutated"
	ok(t, a.Remove("/d/511", false, false))
	ok(t, a.Set(Entry{File: packfs.File{Path: "/d/601"}}))
	current, e := a.Scan("/d", "/d/510", 0)
	ok(t, e)
	if len(current) != 90 || current[0].Path != "/d/512" || current[89].Path != "/d/601" {
		t.Fatal("stale edits")
	}
	other, e := db.Open(ctx, v.ID)
	ok(t, e)
	saved, e := other.Scan("/d", "/d/510", 0)
	ok(t, e)
	if len(saved) != 90 || saved[0].Path != "/d/511" || saved[89].Path != "/d/600" {
		t.Fatal("leaked edit")
	}
	// Interleave readers with edits on the same cached page. Each edit
	// must remain private until its transaction publishes a revision.
	for i := range 8 {
		t.Run(fmt.Sprintf("reader-%d", i), func(t *testing.T) {
			t.Parallel()
			tx, err := db.Open(t.Context(), v.ID)
			ok(t, err)
			ok(t, tx.Erase(fmt.Sprintf("/d/%03d", i)))
			own, err := tx.Scan("/d", "", 0)
			ok(t, err)
			if len(own) != 600 {
				t.Fatalf("private view contains %d entries", len(own))
			}
			check, err := db.Open(t.Context(), v.ID)
			ok(t, err)
			pub, err := check.Scan("/d", "", 0)
			ok(t, err)
			if len(pub) != 601 {
				t.Fatalf("saved view contains %d entries", len(pub))
			}
		})
	}
}

// BenchmarkVerifyPack includes entry checks and insertion into an empty view.
// It excludes archive creation and the final disk writes.
func BenchmarkVerifyPack(b *testing.B) {
	const count = 2048
	data := bytes.Repeat([]byte("fn sample() {} // comment\n"), 256)
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for i := range count {
		w, err := z.Create(fmt.Sprintf("source/%05d.go", i))
		if err != nil {
			b.Fatal(err)
		}
		if _, err = w.Write(data); err != nil {
			b.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(count * len(data)))
	for b.Loop() {
		x := Tx{Tree: &Tree{}, ctx: b.Context()}
		if err := x.unpack(buf.Bytes(), "pack", "/", false, make(map[string]bool)); err != nil {
			b.Fatal(err)
		}
		if x.Counts.Files != count {
			b.Fatal(x.Counts)
		}
	}
}

// Measure a checked read from a disk-backed block recipe. Stage the input once.
func BenchmarkBlockRead(b *testing.B) {
	name := os.Getenv("PACKFS_BENCH_FILE")
	if name == "" {
		b.Skip("set PACKFS_BENCH_FILE to a large input file")
	}
	buf, err := os.ReadFile(name)
	if err != nil {
		b.Fatal(err)
	}
	ctx := b.Context()
	tr := &Tree{DB: store.Disk(b.TempDir()), Root: "bench", Cache: NewCache(64 << 20)}
	tx, err := tr.Open(ctx, "")
	if err != nil {
		b.Fatal(err)
	}
	id := ID()
	file := packfs.File{Path: "/input", Digest: packfs.Hash(buf), Size: int64(len(buf))}
	entry := Entry{File: file}
	part := packfs.Part{Kind: "blob", Size: file.Size, Digest: file.Digest, File: &file}
	if err := store.Save(ctx, tr.DB, tr.Key(partKey(id, 0)), buf, file.Digest); err != nil {
		b.Fatal(err)
	}
	if err := tx.chunkBlob(tx, id, 0, []packfs.Part{part}, &entry, nil, false); err != nil {
		b.Fatal(err)
	}
	sum := sha256.Sum256(buf)
	b.SetBytes(file.Size)
	for b.Loop() {
		dst := sha256.New()
		if err := tx.streamBlocks(dst, entry.Data[0]); err != nil {
			b.Fatal(err)
		}
		if !bytes.Equal(dst.Sum(nil), sum[:]) {
			b.Fatal("wrong read digest")
		}
	}
}
