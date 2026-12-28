package tree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	g "github.com/wolvever/packfs/sdk"
)

func putDiskFiles(t *testing.T, tr *Tree, files ...[]byte) *Tx {
	t.Helper()
	ctx := t.Context()
	u := g.Upload{Operation: g.Operation{Path: "/", Token: g.Token()}, FileCount: len(files)}
	for i, data := range files {
		f := &g.File{Path: "/" + string(rune('a'+i)), Size: int64(len(data)), Digest: g.Hash(data)}
		u.Parts = append(u.Parts, g.Part{Kind: "blob", File: f, Size: f.Size, Digest: f.Digest})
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
	if useBlocks(g.SmallFile) || !useBlocks(g.SmallFile+1) || !useBlocks(8<<30) || useBlocks(8<<30+1) {
		t.Fatal("disk size limits")
	}
	tr := &Tree{DB: store.Disk(t.TempDir()), Root: "adaptive", Keep: 2}
	random := make([]byte, g.SmallFile+93)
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
			if r.FormatVersion != metadataVersion || len(r.Blocks) < 5 {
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
		_, e := x.Commit(g.Token(), "")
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
	file := g.File{Path: "/source.tar", Size: int64(len(data)), Digest: g.Hash(data)}
	id := ID()
	ok(t, store.Save(t.Context(), db, tr.Key(partKey(id, 0)), data, ""))
	encode := func(digest string) []block {
		t.Helper()
		part := g.Part{Kind: "blob", File: &file, Size: file.Size, Digest: digest}
		db.onRead = func() {
			db.onRead = nil
			if extraEncoders.TryAcquire(extraJobs) {
				extraEncoders.Release(extraJobs)
				t.Fatal("encoder reservation missing during staging read")
			}
		}
		v := Entry{File: file}
		err := x.diskBlob(x, id, 0, []g.Part{part}, &v, nil)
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
	encode(g.Hash(nil))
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
	data := bytes.Repeat([]byte("a"), g.SmallFile+1)
	x := putDiskFiles(t, tr, data)
	v, e := x.Lookup("/a")
	ok(t, e)
	v.Data = append([]Segment(nil), v.Data...)
	r, e := x.recipe(v.Data[0].Key)
	ok(t, e)
	// Write new keys to preserve immutable objects.
	for _, version := range []int{0, -1, metadataVersion + 1} {
		r.FormatVersion = version
		key := "uploads/" + ID() + ".blocks"
		ok(t, store.Save(t.Context(), tr.DB, tr.Key(key), JSON(r), ""))
		v.Data[0].Key = key
		var buf bytes.Buffer
		e = x.File(&buf, v)
		if version == 0 {
			ok(t, e)
			if !bytes.Equal(buf.Bytes(), data) {
				t.Fatal("legacy file changed")
			}
		} else if !errors.Is(e, errMetadata) {
			t.Fatal("accepted unknown version", version, e)
		}
	}
	v.Path = "/bad"
	ok(t, x.Set(v))
	_, e = x.Commit(g.Token(), "")
	ok(t, e)
	if _, e = tr.Collect(t.Context(), time.Now().Add(48*time.Hour)); !errors.Is(e, errMetadata) {
		t.Fatal("GC accepted invalid recipe", e)
	}
}
