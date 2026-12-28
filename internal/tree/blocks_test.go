package tree

import (
	"bytes"
	"errors"
	"math/rand"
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
