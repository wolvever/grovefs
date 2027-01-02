package tree

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func verifiedFixture(t testing.TB, size int, method uint16) (*Tx, Entry, []byte) {
	t.Helper()
	raw := bytes.Repeat([]byte("0123456789abcdef"), size/16)
	var pack bytes.Buffer
	pack.WriteString("prefix")
	if method == zip.Deflate {
		w, err := flate.NewWriter(&pack, flate.BestSpeed)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err = w.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		pack.Write(raw)
	}
	s := Segment{Key: "uploads/fixture", Offset: 6, Length: int64(pack.Len() - 6), Method: method}
	pack.WriteString("suffix")
	x := &Tx{Tree: &Tree{DB: store.NewSimStore(44), Root: "project"}, ctx: t.Context()}
	if err := store.Save(x.ctx, x.DB, x.Key(s.Key), pack.Bytes(), ""); err != nil {
		t.Fatal(err)
	}
	return x, Entry{File: api.File{Path: "/test", Size: int64(size), Digest: api.Hash(raw)}, Data: []Segment{s}}, raw
}

func TestVerifiedReadBudget(t *testing.T) {
	for _, method := range []uint16{zip.Store, zip.Deflate} {
		x, v, raw := verifiedFixture(t, api.SmallFile, method)
		x.Cache = NewCache(api.SmallFile + 16384)
		data, err := x.smallBytes(v)
		ok(t, err)
		if !bytes.Equal(data, raw) || cap(data) > x.Cache.used || x.Cache.used > x.Cache.limit {
			t.Errorf("method %d: retained %d, charged %d, limit %d", method, cap(data), x.Cache.used, x.Cache.limit)
		}
		ok(t, x.File(io.Discard, v))
		if x.DB.(*store.SimStore).Gets != 1 {
			t.Error("reloaded a verified member")
		}
	}
}

// A 1 MiB cache fits each set of verified members, including keys and
// entry overhead. A sequential second pass exposes even one early eviction.
func TestVerifiedReadWorkingSet(t *testing.T) {
	for _, tc := range []struct{ size, count int }{{128, 2048}, {960, 768}, {4096, 224}} {
		db := store.NewSimStore(44)
		x := &Tx{Tree: &Tree{DB: db, Root: "project", Cache: NewCache(1 << 20)}, ctx: t.Context()}
		const key = "uploads/fixture"
		pack := make([]byte, 1+tc.size*tc.count)
		for i := range tc.count {
			pack[1+i*tc.size] = byte(i)
		}
		ok(t, store.Save(x.ctx, db, x.Key(key), pack, ""))
		for pass := range 2 {
			for i := range tc.count {
				off := 1 + i*tc.size
				raw := pack[off : off+tc.size]
				v := Entry{File: api.File{Path: "/test", Size: int64(tc.size), Digest: api.Hash(raw)},
					Data: []Segment{{Key: key, Offset: int64(off), Length: int64(tc.size)}}}
				data, err := x.smallBytes(v)
				ok(t, err)
				if !bytes.Equal(data, raw) {
					t.Fatal("cached data changed")
				}
			}
			if db.Gets != int64(tc.count) {
				t.Errorf("%d-byte members, pass %d: %d total GETs, want %d", tc.size, pass+1, db.Gets, tc.count)
			}
		}
	}
}

func TestCanceledCacheHit(t *testing.T) {
	c := NewCache(4096)
	load := func() ([]byte, error) { return []byte("member"), nil }
	_, err := c.get(t.Context(), "key", load)
	ok(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 64 {
		if _, err = c.get(ctx, "key", load); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled cache hit returned %v", err)
		}
	}
}

func BenchmarkVerifiedRead(b *testing.B) {
	for _, tc := range []struct {
		name   string
		size   int
		method uint16
	}{
		{"Fill4K", 4096, zip.Store}, {"Store4K", 4096, zip.Store}, {"Store", api.SmallFile, zip.Store}, {"Deflate", api.SmallFile, zip.Deflate},
	} {
		b.Run(tc.name, func(b *testing.B) {
			x, v, raw := verifiedFixture(b, tc.size, tc.method)
			if tc.name == "Fill4K" {
				// Exercise the cache loader on every operation.
				x.Cache = NewCache(1)
			}
			var out bytes.Buffer
			if err := x.File(&out, v); err != nil || !bytes.Equal(out.Bytes(), raw) {
				b.Fatal("incorrect file", err)
			}
			db := x.DB.(*store.SimStore)
			before := db.Gets
			b.ReportAllocs()
			b.SetBytes(v.Size)
			for b.Loop() {
				if err := x.File(io.Discard, v); err != nil {
					b.Fatal(err)
				}
			}
			if db.Gets-before != int64(b.N) {
				b.Fatal("expected one payload read per file")
			}
			b.ReportMetric(1, "GET/op")
		})
	}
}
