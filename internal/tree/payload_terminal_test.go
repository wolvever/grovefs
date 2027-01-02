package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"testing/iotest"

	"github.com/wolvever/packfs/internal/store"
)

type failedRange struct {
	store.Store
	key      string
	withData bool
}

func (s failedRange) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	r, tag, err := s.Store.Get(ctx, key, off, n)
	if err != nil || key != s.key {
		return r, tag, err
	}
	body := io.MultiReader(r, iotest.ErrReader(store.ErrSimInjected))
	if s.withData {
		body = iotest.DataErrReader(body)
	}
	return struct {
		io.Reader
		io.Closer
	}{body, r}, tag, nil
}

func TestPayloadTerminalError(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(43)
	tr := Tree{Root: "project", DB: db}
	var data bytes.Buffer
	z := zip.NewWriter(&data)
	for _, name := range []string{"stored", "deflated"} {
		h := zip.FileHeader{Name: name}
		if name == "deflated" {
			h.Method = zip.Deflate
		}
		w, err := z.CreateHeader(&h)
		ok(t, err)
		_, err = io.WriteString(w, name)
		ok(t, err)
	}
	ok(t, z.Close())
	rev, err := tr.WriteContent(ctx, "/dir", "0", "seed", true, &data)
	ok(t, err)
	x, err := tr.Open(ctx, rev.ID)
	ok(t, err)
	for _, name := range []string{"stored", "deflated"} {
		v, err := x.Lookup("/dir/" + name)
		ok(t, err)
		for _, withData := range []bool{false, true} {
			tr.Cache = NewCache(1 << 20)
			tr.DB = failedRange{db, tr.Key(v.Data[0].Key), withData}
			var out bytes.Buffer
			if err := x.File(&out, v); !errors.Is(err, store.ErrSimInjected) || out.Len() != 0 {
				t.Errorf("%s withData=%t returned %q, %v", name, withData, out.Bytes(), err)
			}
			tr.DB = db
			before := db.Gets
			out.Reset()
			ok(t, x.File(&out, v))
			if db.Gets != before+1 || out.String() != name {
				t.Errorf("cached a failed read for %s", name)
			}
		}
	}
}

func TestFileDigestWithoutCache(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(43)
	tr := Tree{Root: "project", DB: db}
	rev, err := tr.WriteContent(ctx, "/file", "0", "seed", false, bytes.NewReader([]byte("good")))
	ok(t, err)
	x, err := tr.Open(ctx, rev.ID)
	ok(t, err)
	v, err := x.Lookup("/file")
	ok(t, err)
	// Legacy files may still reference several objects. Damage the
	// final object without changing either the length or the first part.
	legacy := v
	legacy.Data = []Segment{{Key: partKey(ID(), 0), Length: 2}, {Key: partKey(ID(), 0), Length: 2}}
	ok(t, store.Save(ctx, db, tr.Key(legacy.Data[0].Key), []byte("go"), ""))
	ok(t, store.Save(ctx, db, tr.Key(legacy.Data[1].Key), []byte("od"), ""))
	for _, file := range []Entry{v, legacy} {
		key := tr.Key(file.Data[len(file.Data)-1].Key)
		data, tag, err := store.Read(ctx, db, key)
		ok(t, err)
		data[0] ^= 1
		ok(t, store.Save(ctx, db, key, data, tag))
		for _, cache := range []*Cache{nil, NewCache(1 << 20)} {
			tr.Cache = cache
			var out bytes.Buffer
			if err := x.File(&out, file); err == nil || out.Len() != 0 {
				t.Errorf("%d segments, cache=%t served equal-length damage: %q, %v", len(file.Data), cache != nil, out.Bytes(), err)
			}
		}
	}
}

func TestEmptyStoredRange(t *testing.T) {
	entry := Entry{Data: []Segment{{Key: partKey(ID(), 0)}}}
	entry.Path = "/empty"
	if _, err := decodeEntries(JSON([]Entry{entry})); err != nil {
		t.Fatal(err)
	}
	entry.Data[0].Length = 10 << 30
	if _, err := decodeEntries(JSON([]Entry{entry})); !IsMetadataError(err) {
		t.Fatal("accepted nonempty stored range for empty file")
	}
	entry.Data[0].Length = 5
	entry.Data[0].Method = zip.Deflate
	if _, err := decodeEntries(JSON([]Entry{entry})); err != nil {
		t.Fatal(err)
	}
}

// Even if a second page references the same bytes and digest, it still
// has to describe how those bytes yield the advertised file.
func TestCachedMemberContract(t *testing.T) {
	tr := Tree{Root: "project", DB: store.NewSimStore(44), Cache: NewCache(1 << 20)}
	rev, err := tr.WriteContent(t.Context(), "/file", "0", "seed", false, bytes.NewBufferString("data"))
	ok(t, err)
	x, err := tr.Open(t.Context(), rev.ID)
	ok(t, err)
	v, err := x.Lookup("/file")
	ok(t, err)
	_, err = x.SmallReader(v)
	ok(t, err)
	bad := v
	bad.Size++
	if _, err = x.SmallReader(bad); err == nil {
		t.Error("cache accepted wrong decoded size")
	}
	bad = v
	bad.Data = []Segment{v.Data[0]}
	bad.Data[0].Method = zip.Deflate
	if err = x.File(io.Discard, bad); err == nil {
		t.Error("cache accepted wrong compression method")
	}
}

func BenchmarkCachedMember(b *testing.B) {
	db := store.NewSimStore(44)
	tr := Tree{Root: "project", DB: db, Cache: NewCache(1 << 20)}
	rev, err := tr.WriteContent(b.Context(), "/file", "0", "seed", false, bytes.NewReader(bytes.Repeat([]byte("x"), 4096)))
	if err != nil {
		b.Fatal(err)
	}
	x, err := tr.Open(b.Context(), rev.ID)
	if err != nil {
		b.Fatal(err)
	}
	v, err := x.Lookup("/file")
	if err != nil {
		b.Fatal(err)
	}
	if _, err := x.SmallReader(v); err != nil {
		b.Fatal(err)
	}
	n := db.Gets
	for b.Loop() {
		if r, err := x.SmallReader(v); err != nil || r.Len() != 4096 {
			b.Fatal("wrong cached read", err)
		}
	}
	if db.Gets != n {
		b.Fatal("reloaded member")
	}
}
