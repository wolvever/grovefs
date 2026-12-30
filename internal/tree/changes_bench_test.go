package tree

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

type delayedMetadata struct {
	*store.SimStore
	store.Direct
	delay     time.Duration
	headBytes atomic.Int64
}

func (d *delayedMetadata) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	time.Sleep(d.delay)
	return d.SimStore.Get(ctx, key, off, n)
}

func (d *delayedMetadata) Put(ctx context.Context, key string, r io.Reader, n int64, tag string) error {
	time.Sleep(d.delay)
	if strings.HasSuffix(key, "/head") {
		d.headBytes.Add(n)
	}
	return d.SimStore.Put(ctx, key, r, n, tag)
}

// Keep the same request delay on both builds. Warm history omits the
// delay to expose CPU and allocations after loading all receipt blocks.
func BenchmarkRevisionIO(b *testing.B) {
	const keep = 512
	ctx := b.Context()
	db := &delayedMetadata{SimStore: store.NewSimStore(32)}
	tr := Tree{DB: db, Root: "bench", Keep: keep, Cache: NewCache(8 << 20), GroupPages: true}
	var seq int
	base := "0"
	edit := func(b *testing.B) {
		seq++
		rev, err := tr.WriteContent(ctx, "/file", base, ID(), false, strings.NewReader(fmt.Sprint(seq)))
		if err != nil {
			b.Fatal(err)
		}
		base = rev.ID
	}
	for range keep {
		edit(b)
	}
	for _, mode := range []string{"WarmHistory", "ColdHistory5ms", "Edit5ms", "Edit"} {
		b.Run(mode, func(b *testing.B) {
			db.delay = 0
			if _, err := tr.History(ctx); err != nil {
				b.Fatal(err)
			}
			if strings.HasSuffix(mode, "5ms") {
				db.delay = 5 * time.Millisecond
			}
			db.Gets, db.Puts = 0, 0
			db.headBytes.Store(0)
			b.ReportAllocs()
			for b.Loop() {
				if strings.HasPrefix(mode, "Edit") {
					edit(b)
					continue
				}
				reader := tr
				if mode == "ColdHistory5ms" {
					reader.Cache = nil
				}
				rs, err := reader.History(ctx)
				if err != nil || len(rs) != keep || rs[0].ID != base {
					b.Fatal(len(rs), err)
				}
			}
			b.ReportMetric(float64(db.Gets)/float64(b.N), "GET/op")
			b.ReportMetric(float64(db.Puts)/float64(b.N), "PUT/op")
			b.ReportMetric(float64(db.headBytes.Load())/float64(b.N), "head-B/op")
		})
	}
}

type metadataMeter struct {
	store.Store
	written atomic.Int64
}

func (m *metadataMeter) Put(ctx context.Context, k string, r io.Reader, n int64, s string) error {
	if strings.Contains(k, "/pages/") || strings.Contains(k, "/views/") {
		m.written.Add(n)
	}
	return m.Store.Put(ctx, k, r, n, s)
}

// Isolate metadata costs from ZIP construction and network latency. Start with
// 10,240 regular files. Each timed iteration publishes one revision. The store
// count includes views and leaf writes and excludes the head and history.
func BenchmarkChanges(b *testing.B) {
	const total = 10240
	rows := make([]Entry, total)
	for i := range rows {
		key := fmt.Sprintf("/f%05d.go", i)
		rows[i] = Entry{
			File: packfs.File{Path: key, Size: 1200, Digest: packfs.Hash([]byte(key))},
			Data: []Segment{{
				Key:    "uploads/12345678901234567890123456789012/0.zip",
				Offset: int64(i * 640), Length: 640, Method: zip.Deflate,
			}},
		}
	}
	for _, tt := range []struct {
		name          string
		spread, edits int
		cold          bool
	}{
		{"Single", 0, 1, false},
		{"Spread", 887, 1, false},
		{"Batch20", 173, 20, false},
		{"Cold20", 173, 20, true},
	} {
		b.Run(tt.name, func(b *testing.B) {
			db := store.NewSimStore(13)
			m := &metadataMeter{Store: db}
			tr := &Tree{Root: "bench", DB: m, Cache: NewCache(64 << 20), GroupPages: true, Keep: 100}
			ctx := b.Context()
			tx, err := tr.Open(ctx, "")
			if err != nil {
				b.Fatal(err)
			}
			for _, row := range rows {
				if e := tx.Set(row); e != nil {
					b.Fatal(e)
				}
			}
			if _, err = tx.Commit("", ""); err != nil {
				b.Fatal(err)
			}
			m.written.Store(0)
			db.Gets = 0
			i := 0
			for b.Loop() {
				if tt.cold {
					tr.Cache = NewCache(64 << 20)
				}
				x, e := tr.Open(ctx, "")
				if e != nil {
					b.Fatal(e)
				}
				for j := range tt.edits {
					// Vary the starting point and the offset within each leaf.
					v := rows[((i+j)*tt.spread+pageSize*j)%total]
					v.Digest = packfs.Hash([]byte(fmt.Sprint(i, j)))
					if err := x.Set(v); err != nil {
						b.Fatal(err)
					}
				}
				if _, err := x.Commit(ID(), ID()); err != nil {
					b.Fatal(err)
				}
				i++
			}
			b.ReportMetric(float64(db.Gets)/float64(i), "gets/op")
			b.ReportMetric(float64(m.written.Load())/float64(i), "stored/op")
		})
	}
}
