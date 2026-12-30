package tree

import (
	"bytes"
	"compress/flate"
	"context"
	"errors"
	"io"
	"math/rand"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func putDiskFiles(t *testing.T, tr *Tree, files ...[]byte) *Tx {
	t.Helper()
	ctx := t.Context()
	u := packfs.Upload{Operation: packfs.Operation{Path: "/", Token: packfs.Token()}, FileCount: len(files)}
	for i, data := range files {
		f := &packfs.File{Path: "/" + string(rune('a'+i)), Size: int64(len(data)), Digest: packfs.Hash(data)}
		u.Parts = append(u.Parts, packfs.Part{Kind: "blob", File: f, Size: f.Size, Digest: f.Digest})
	}
	ticket, e := tr.Begin(ctx, u)
	ok(t, e)
	for i, data := range files {
		ok(t, tr.Put(ctx, ticket.ID, i, bytes.NewReader(data)))
	}
	rev, e := tr.Finish(ctx, ticket.ID)
	ok(t, e)
	x, e := tr.Open(ctx, rev.ID)
	ok(t, e)
	return x
}

func verifyDiskFile(t *testing.T, x *Tx, path string, data []byte) string {
	t.Helper()
	v, e := x.Lookup(path)
	ok(t, e)
	var got bytes.Buffer
	ok(t, x.File(&got, v))
	if !bytes.Equal(got.Bytes(), data) {
		t.Fatal("content changed", path)
	}
	return v.Data[0].Key
}

func TestAdaptiveDiskBlobs(t *testing.T) {
	if useBlocks(packfs.SmallFile) || !useBlocks(packfs.SmallFile+1) || !useBlocks(8<<30) || useBlocks(8<<30+1) {
		t.Fatal("disk size limits")
	}
	tr := &Tree{DB: store.Disk(t.TempDir()), Root: "adaptive", Keep: 2}
	random := make([]byte, packfs.SmallFile+93)
	_, e := rand.New(rand.NewSource(42)).Read(random)
	ok(t, e)
	mixed := bytes.Clone(random)
	clear(mixed[:8192])
	text := bytes.Repeat([]byte("source text\n"), 120000)
	x := putDiskFiles(t, tr, random, mixed, text)
	if blocked(verifyDiskFile(t, x, "/a", random)) || blocked(verifyDiskFile(t, x, "/b", mixed)) {
		t.Fatal("retained an unprofitable recipe")
	}
	if !blocked(verifyDiskFile(t, x, "/c", text)) {
		t.Fatal("did not compress text")
	}
}

func TestDiskChunkSharing(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		tr := &Tree{DB: store.Disk(t.TempDir()), Root: "root", Keep: 1, ReuseChunks: reuse}
		a := bytes.Repeat([]byte("A"), 5*maxChunk+257)
		copy(a[257:], "ustar")
		copy(a[136:], "preserve original")
		b := bytes.Clone(a)
		b[len(b)-1] = 'B'
		x := putDiskFiles(t, tr, a, b)
		read := func(path string, data []byte) recipe {
			k := verifyDiskFile(t, x, path, data)
			r, e := x.recipe(k)
			ok(t, e)
			if r.FormatVersion != recipeVersion || len(r.Blocks) < 5 {
				t.Fatal("incomplete chunk recipe")
			}
			return r
		}
		ra, rb := read("/a", a), read("/b", b)
		if (ra.Blocks[0] == rb.Blocks[0]) != reuse {
			t.Fatal("unexpected sharing", reuse)
		}
		if ra.Blocks[1] != ra.Blocks[2] {
			t.Fatal("duplicate in-flight chunks")
		}
		ok(t, x.Remove("/a", false, false))
		_, e := x.Commit(packfs.Token(), "")
		ok(t, e)
		for _, age := range []time.Duration{3 * time.Hour, 48 * time.Hour} {
			_, e = tr.Collect(t.Context(), time.Now().Add(age))
			ok(t, e)
		}
		x, e = tr.Open(t.Context(), "")
		ok(t, e)
		verifyDiskFile(t, x, "/b", b)
	}
}

type encoderTestDisk struct {
	store.Disk
	onRead func()
}

func (d *encoderTestDisk) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if d.onRead != nil {
		d.onRead()
	}
	return d.Disk.Get(ctx, key, off, n)
}

func TestPendingBlockReuse(t *testing.T) {
	tr := &Tree{DB: store.Disk(t.TempDir()), Root: "pending"}
	x, err := tr.Open(t.Context(), "")
	ok(t, err)
	w := blockWriter{x: x, known: map[string]block{}, key: "uploads/" + ID() + "/" + ID()}
	defer w.release()
	chunk := bytes.Repeat([]byte("x"), maxChunk)
	for range 8 {
		ok(t, w.feed(chunk))
	}
	for w.done < w.issued {
		ok(t, w.consume())
	}
	if w.issued != 1 || len(w.Blocks) != 8 || w.Blocks[0].Key != w.key {
		t.Fatal("unexpected chunk work", w.issued, w.Blocks)
	}
	for _, v := range w.Blocks {
		if v != w.Blocks[0] {
			t.Fatal("duplicate was not reused")
		}
	}
}

func TestDiskEncoderBudget(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(8))
	// Leave one reservation free. The wide path must hold it while reading.
	if !extraEncoders.TryAcquire(2 * extraJobs) {
		t.Fatal("encoder slots unavailable")
	}
	defer extraEncoders.Release(2 * extraJobs)
	db := &encoderTestDisk{Disk: store.Disk(t.TempDir())}
	tr := &Tree{DB: db, Root: "ring"}
	x, err := tr.Open(t.Context(), "")
	ok(t, err)
	// Each chunk differs only at the start. Repeat the first chunk while
	// its encoder is in flight, then wrap the ring and add a short tail.
	data := make([]byte, 10*maxChunk+17)
	for i := range 10 {
		data[i*maxChunk] = byte(i + 1)
	}
	copy(data[257:], "ustar")
	copy(data[136:], "retain these bytes")
	copy(data[7*maxChunk:], data[:maxChunk])
	file := packfs.File{Path: "/source.tar", Size: int64(len(data)), Digest: packfs.Hash(data)}
	id := ID()
	ok(t, store.Save(t.Context(), db, tr.Key(partKey(id, 0)), data, ""))
	encode := func(digest string) []block {
		t.Helper()
		part := packfs.Part{Kind: "blob", File: &file, Size: file.Size, Digest: digest}
		db.onRead = func() {
			db.onRead = nil
			if extraEncoders.TryAcquire(extraJobs) {
				extraEncoders.Release(extraJobs)
				t.Fatal("encoder reservation missing during staging read")
			}
		}
		v := Entry{File: file}
		err := x.diskBlob(x, id, 0, []packfs.Part{part}, &v, nil)
		if digest != file.Digest {
			if !errors.Is(err, Bad) || len(v.Data) != 0 {
				t.Fatal("accepted corrupt staging data", err)
			}
			return nil
		}
		ok(t, err)
		var out bytes.Buffer
		ok(t, x.File(&out, v))
		if !bytes.Equal(out.Bytes(), data) {
			t.Fatal("restored bytes changed")
		}
		r, err := x.recipe(v.Data[0].Key)
		ok(t, err)
		if len(r.Blocks) != 11 || r.Blocks[0] != r.Blocks[7] {
			t.Fatal("lost chunk reuse across the ring")
		}
		for i := range r.Blocks {
			r.Blocks[i].Key = ""
		}
		return r.Blocks
	}
	encode(packfs.Hash(nil))
	if !extraEncoders.TryAcquire(extraJobs) {
		t.Fatal("leaked encoder slots after checksum failure")
	}
	extraEncoders.Release(extraJobs)
	wide := encode(file.Digest)
	if !extraEncoders.TryAcquire(extraJobs) {
		t.Fatal("leaked encoder slots after success")
	}
	defer extraEncoders.Release(extraJobs)
	if !slices.Equal(wide, encode(file.Digest)) {
		t.Fatal("fallback changed encoded layout")
	}
}

func TestDiskRecipeMetadata(t *testing.T) {
	tr := &Tree{DB: store.Disk(t.TempDir()), Root: "versions", Keep: 2}
	ctx := t.Context()
	x, e := tr.Open(ctx, "")
	ok(t, e)
	// Seed a legacy DEFLATE block at the same boundary as the first
	// chunk of the upload below. Later writes must keep its exact range.
	source := bytes.Repeat([]byte("A"), maxChunk)
	var buf bytes.Buffer
	zw, e := flate.NewWriter(&buf, flate.DefaultCompression)
	ok(t, e)
	_, e = zw.Write(source)
	ok(t, e)
	ok(t, zw.Close())
	key := "uploads/" + ID() + "/" + ID()
	ok(t, store.Save(ctx, tr.DB, tr.Key(key), buf.Bytes(), ""))
	old := block{Key: key, Size: len(source), Length: buf.Len(), Hash: packfs.Hash(source)}
	v := Entry{File: packfs.File{Path: "/a", Size: int64(len(source)), Digest: old.Hash}}
	save := func(version int, b block) {
		k := "uploads/" + ID() + ".blocks"
		ok(t, store.Save(ctx, tr.DB, tr.Key(k), JSON(recipe{FormatVersion: version, Blocks: []block{b}}), ""))
		v.Data = []Segment{{Key: k, Length: v.Size}}
	}
	for _, version := range []int{0, 1} {
		save(version, old)
		var got bytes.Buffer
		ok(t, x.File(&got, v))
		if !bytes.Equal(got.Bytes(), source) {
			t.Fatal("legacy file changed")
		}
	}
	ok(t, x.Set(v))
	_, e = x.Commit(packfs.Token(), "")
	ok(t, e)
	data := append(bytes.Clone(source), bytes.Repeat([]byte("B"), maxChunk)...)
	x = putDiskFiles(t, tr, data)
	r, e := x.recipe(verifyDiskFile(t, x, "/a", data))
	ok(t, e)
	if len(r.Blocks) != 2 || r.Blocks[0] != old || r.Blocks[1].Codec != "zstd" || r.FormatVersion != recipeVersion {
		t.Fatal("expected one reused DEFLATE chunk and one Zstandard chunk", r.Blocks)
	}
	for _, tc := range []struct {
		version int
		codec   string
	}{{-1, ""}, {recipeVersion + 1, ""}, {0, "zstd"}, {1, "zstd"}, {recipeVersion, "unknown"}} {
		b := old
		b.Codec = tc.codec
		save(tc.version, b)
		if _, e = x.recipe(v.Data[0].Key); !errors.Is(e, errMetadata) {
			t.Fatal("accepted invalid codec or version", tc, e)
		}
	}
	v.Path = "/bad"
	ok(t, x.Set(v))
	_, e = x.Commit(packfs.Token(), "")
	ok(t, e)
	if _, e = tr.Collect(t.Context(), time.Now().Add(48*time.Hour)); !errors.Is(e, errMetadata) {
		t.Fatal("GC accepted invalid recipe", e)
	}
}
