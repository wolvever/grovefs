package tree

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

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
				Key:     "uploads/12345678901234567890123456789012/0.zip",
				RawName: key[1:], Offset: int64(i * 640), Length: 640, Method: zip.Deflate,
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
