package tree

import (
	"archive/zip"
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestAutoCompactMultipleMembers(t *testing.T) {
	ctx := t.Context()
	tr := Tree{DB: store.NewSimStore(15), Root: "multi", Keep: 8, Cache: NewCache(1 << 20)}
	names := []string{"a", "b", "c", "d", "e", "f"}
	var rev api.Revision
	for i := 0; i < len(names); i += 2 {
		var body bytes.Buffer
		z := zip.NewWriter(&body)
		for _, name := range names[i : i+2] {
			h := zip.FileHeader{Name: name}
			h.SetMode(0755)
			w, err := z.CreateHeader(&h)
			ok(t, err)
			_, err = io.WriteString(w, name)
			ok(t, err)
		}
		ok(t, z.Close())
		var err error
		rev, err = tr.MergeZIP(ctx, "/", rev.ID, "", &body, api.Hash(body.Bytes()))
		ok(t, err)
	}
	tr.Cache = nil
	x, err := tr.Open(ctx, rev.ID)
	ok(t, err)
	key := verifyDiskFile(t, x, "/a", []byte("a"))
	for _, name := range names {
		v, err := x.Lookup("/" + name)
		ok(t, err)
		if !v.Executable || verifyDiskFile(t, x, v.Path, []byte(name)) != key {
			t.Fatal("lost mode or missed member", name)
		}
	}
}

func TestAutoCompactMergeZIP(t *testing.T) {
	for _, mode := range []string{"hot", "cold", "disabled", "oversize", "alias"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			db := store.NewSimStore(17)
			tr := Tree{DB: db, Root: "app", Keep: 4, GroupPages: true, Cache: NewCache(1 << 20)}
			seed := putDiskFiles(t, &tr, []byte("a0"), []byte("b0"), []byte("c0"))
			merge := func(base, name, value string) string {
				t.Helper()
				var buf bytes.Buffer
				z := zip.NewWriter(&buf)
				h := zip.FileHeader{Name: name, Method: zip.Deflate}
				if name == "c" {
					h.Method = zip.Store
				}
				w, err := z.CreateHeader(&h)
				ok(t, err)
				_, err = w.Write([]byte(value))
				ok(t, err)
				ok(t, z.Close())
				rev, err := tr.MergeZIP(ctx, "/", base, name+base, bytes.NewReader(buf.Bytes()), api.Hash(buf.Bytes()))
				ok(t, err)
				if rev.Parent != base {
					t.Fatalf("parent %s, want %s", rev.Parent, base)
				}
				return rev.ID
			}
			first := merge(seed.ID, "a", "a1")
			second := merge(first, "b", "b1")
			before, err := tr.Open(ctx, second)
			ok(t, err)
			a := verifyDiskFile(t, before, "/a", []byte("a1"))
			b := verifyDiskFile(t, before, "/b", []byte("b1"))
			if a == b {
				t.Fatal("expected distinct input packs")
			}
			value := "c1"
			maxGets := int64(1) // Only the head. A cold node also reads the view and leaf.
			switch mode {
			case "alias":
				ok(t, before.Copy(api.Operation{Path: "/a", To: "/alias"}, false))
				r, err := before.Commit("alias", "alias")
				ok(t, err)
				second = r.ID
				before, err = tr.Open(ctx, second)
				ok(t, err)
			case "cold":
				tr.Cache, maxGets = NewCache(1<<20), 3
			case "disabled":
				tr.Cache, maxGets = nil, 3
			case "oversize":
				value = string(bytes.Repeat([]byte{'x'}, 9<<10))
			}
			gets, puts := db.Gets, db.Puts
			third := merge(second, "c", value)
			if db.Gets-gets > maxGets || db.Puts-puts != 4 {
				t.Fatalf("expected one pack, page, view and head write, got %d GETs, %d PUTs", db.Gets-gets, db.Puts-puts)
			}
			puts = db.Puts
			if merge(second, "c", value) != third || db.Puts != puts {
				t.Fatal("retry wrote a new object or revision")
			}
			current, err := tr.Open(ctx, third)
			ok(t, err)
			key := verifyDiskFile(t, current, "/c", []byte(value))
			wantA, wantB := a, b
			if mode == "hot" {
				wantA, wantB = key, key
			}
			if verifyDiskFile(t, current, "/a", []byte("a1")) != wantA || verifyDiskFile(t, current, "/b", []byte("b1")) != wantB {
				t.Fatal("unexpected pack layout")
			}
			diff, err := current.Diff(before, "/")
			ok(t, err)
			if len(diff.Files) != 1 || diff.Files[0].Path != "/c" || diff.Files[0].Digest != api.Hash([]byte(value)) || len(diff.Removed) != 0 {
				t.Fatalf("unexpected logical changes: %+v", diff)
			}
			if mode != "hot" {
				return
			}
			ok(t, current.Copy(api.Operation{Path: "/a", To: "/copy"}, false))
			copied, err := current.Commit("copy", "copy")
			ok(t, err)
			last := merge(copied.ID, "a", "a2")
			for _, age := range []time.Duration{3 * time.Hour, 25 * time.Hour} {
				_, err = tr.Collect(ctx, db.Advance(age))
				ok(t, err)
			}
			for _, cache := range []*Cache{tr.Cache, nil} {
				tr.Cache = cache
				old, err := tr.Open(ctx, second)
				ok(t, err)
				if verifyDiskFile(t, old, "/a", []byte("a1")) != a || verifyDiskFile(t, old, "/b", []byte("b1")) != b {
					t.Fatal("compaction modified a retained revision")
				}
				verifyDiskFile(t, old, "/c", []byte("c0"))
				head, err := tr.Open(ctx, last)
				ok(t, err)
				verifyDiskFile(t, head, "/copy", []byte("a1"))
				verifyDiskFile(t, head, "/a", []byte("a2"))
				verifyDiskFile(t, head, "/c", []byte("c1"))
			}
			cold, err := tr.Open(ctx, third)
			ok(t, err)
			export, _, err := cold.PrepareDirectory("/", false)
			ok(t, err)
			gets = db.Gets
			ok(t, export(io.Discard))
			if n := db.Gets - gets; n != 1 {
				t.Fatalf("cold checkout made %d pack GETs, want one", n)
			}
		})
	}
}

// A fresh export on the writer should find its own verified ZIP bytes.
// A different server must reconstruct exactly the same stream from storage.
func TestPublishedPackRead(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(37)
	tr := Tree{DB: db, Root: "own", Cache: NewCache(1 << 20)}
	base := "0"
	for _, name := range []string{"a", "b", "c"} {
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		w, err := z.Create(name)
		ok(t, err)
		_, err = io.WriteString(w, name)
		ok(t, err)
		ok(t, z.Close())
		rev, err := tr.MergeZIP(ctx, "/", base, name, &buf, api.Hash(buf.Bytes()))
		ok(t, err)
		base = rev.ID
		for _, frames := range []bool{false, true} {
			export := func(reader Tree) ([]byte, int64) {
				x, err := reader.Open(ctx, base)
				ok(t, err)
				send, _, err := x.PrepareDirectory("/", frames)
				ok(t, err)
				var out bytes.Buffer
				before := db.Gets
				ok(t, send(&out))
				return out.Bytes(), db.Gets - before
			}
			got, gets := export(tr)
			cold := tr
			cold.Cache = nil
			want, reads := export(cold)
			if !bytes.Equal(got, want) || gets != 0 || reads == 0 {
				t.Fatalf("edit %s frames=%t: writer %d GETs, cold %d", name, frames, gets, reads)
			}
		}
	}
}

func BenchmarkPackedRead(b *testing.B) {
	ctx := b.Context()
	db := store.NewSimStore(29)
	tr := Tree{DB: db, Root: "one"}
	data := bytes.Repeat([]byte("let x = 12345;\n"), 64)
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, err := z.Create("file")
	if err != nil {
		b.Fatal(err)
	}
	if _, err = w.Write(data); err != nil {
		b.Fatal(err)
	}
	if err = z.Close(); err != nil {
		b.Fatal(err)
	}
	rev, err := tr.MergeZIP(ctx, "/", "0", "", &buf, api.Hash(buf.Bytes()))
	if err != nil {
		b.Fatal(err)
	}
	x, err := tr.Open(ctx, rev.ID)
	if err != nil {
		b.Fatal(err)
	}
	v, err := x.Lookup("/file")
	if err != nil || v.Data[0].Method != zip.Deflate {
		b.Fatal("expected compressed member", err)
	}
	var dst bytes.Buffer
	b.ReportAllocs()
	for b.Loop() {
		dst.Reset()
		if err := x.File(&dst, v); err != nil {
			b.Fatal(err)
		}
	}
	if !bytes.Equal(dst.Bytes(), data) {
		b.Fatal("wrong bytes")
	}
}
