package tree

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"io"
	"math/rand/v2"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// Use distinct, reproducible high-entropy input. Keep the last file next
// to other bytes so that a range bug cannot pass by reading to object EOF.
func memberSet(t testing.TB, size, count int, method uint16) (*Tx, []Entry, [][]byte) {
	t.Helper()
	rng := rand.NewChaCha8([32]byte{45})
	x := &Tx{Tree: &Tree{DB: store.NewSimStore(45), Root: "project", Cache: NewCache(1 << 20)}, ctx: t.Context()}
	var buf bytes.Buffer
	buf.WriteString("prefix")
	files := make([]Entry, count)
	raw := make([][]byte, count)
	const key = "uploads/members"
	for i := range files {
		b := make([]byte, size)
		if _, err := rng.Read(b); err != nil {
			t.Fatal(err)
		}
		raw[i] = b
		off := buf.Len()
		if method == zip.Deflate {
			w, err := flate.NewWriter(&buf, flate.BestSpeed)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = w.Write(b); err != nil {
				t.Fatal(err)
			}
			if err = w.Close(); err != nil {
				t.Fatal(err)
			}
		} else {
			buf.Write(b)
		}
		files[i] = Entry{File: api.File{Path: "/file", Size: int64(size), Digest: api.Hash(b)}, Data: []Segment{{Key: key, Offset: int64(off), Length: int64(buf.Len() - off), Method: method}}}
	}
	buf.WriteString("suffix")
	if err := store.Save(x.ctx, x.DB, x.Key(key), buf.Bytes(), ""); err != nil {
		t.Fatal(err)
	}
	return x, files, raw
}

func TestMemberCacheBoundary(t *testing.T) {
	for _, method := range []uint16{zip.Store, zip.Deflate} {
		for _, size := range []int{32767, 32768, 32769, 40 << 10} {
			x, files, raw := memberSet(t, size, 24, method)
			for pass := range 2 {
				for i := range files {
					j := (i*7 + pass*11) % len(files)
					data, err := x.smallBytes(files[j])
					ok(t, err)
					if !bytes.Equal(data, raw[j]) {
						t.Fatal("incorrect cached bytes")
					}
				}
			}
			if n := x.DB.(*store.SimStore).Gets; n != int64(len(files)) {
				t.Errorf("method %d size %d: %d GETs for %d members", method, size, n, len(files))
			}
		}
	}
}

func BenchmarkMemberMiss(b *testing.B) {
	for _, p := range []struct {
		name   string
		size   int
		method uint16
	}{
		{"Tiny", 128, zip.Store}, {"Below", 32767, zip.Store}, {"Above", 32769, zip.Store}, {"Store", 40 << 10, zip.Store}, {"Deflate", 40 << 10, zip.Deflate}, {"Limit", api.SmallFile, zip.Store},
	} {
		b.Run(p.name, func(b *testing.B) {
			x, files, raw := memberSet(b, p.size, 1, p.method)
			x.Cache = NewCache(1)
			v := files[0]
			var out bytes.Buffer
			if err := x.File(&out, v); err != nil || !bytes.Equal(out.Bytes(), raw[0]) {
				b.Fatal("bad output", err)
			}
			db := x.DB.(*store.SimStore)
			before := db.Gets
			b.ReportAllocs()
			for b.Loop() {
				if err := x.File(io.Discard, v); err != nil {
					b.Fatal(err)
				}
			}
			if db.Gets-before != int64(b.N) {
				b.Fatal("expected one GET per read")
			}
			b.ReportMetric(1, "GET/op")
		})
	}
}

func TestMemberSizeMismatch(t *testing.T) {
	for _, method := range []uint16{zip.Store, zip.Deflate} {
		x, files, raw := memberSet(t, 40960, 1, method)
		for _, delta := range []int64{-1, 1} {
			v := files[0]
			v.Size += delta
			if delta < 0 {
				// A matching prefix digest does not prove the decoder reached EOF.
				v.Digest = api.Hash(raw[0][:v.Size])
			}
			var dst bytes.Buffer
			if err := x.File(&dst, v); err == nil || dst.Len() != 0 {
				t.Fatal("published invalid member", method, delta, err)
			}
		}
	}
}
