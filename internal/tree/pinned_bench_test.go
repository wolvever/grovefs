package tree

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

// Eight nodes have private caches. Even a warm immutable view requires a
// current head from the shared store to establish retention.
func BenchmarkPinnedReaders(b *testing.B) {
	for _, roots := range []int{1, 8} {
		b.Run(fmt.Sprintf("Roots%d", roots), func(b *testing.B) {
			ctx := b.Context()
			db := store.NewSimStore(3)
			cloud := struct {
				*store.SimStore
				store.Direct
			}{db, nil}
			var nodes [8]Tree
			var rev [8]string
			for i := range nodes {
				tr := &nodes[i]
				*tr = Tree{DB: db, Root: fmt.Sprintf("root%d", i%roots), Keep: 2, Cache: NewCache(1 << 20)}
				if i < roots {
					r, e := tr.WriteContent(ctx, "/v", "0", "seed", false, strings.NewReader(tr.Root))
					if e != nil {
						b.Fatal(e)
					}
					rev[i] = r.ID
				}
				tr.DB = cloud
				x, e := tr.Open(ctx, rev[i%roots])
				if e != nil {
					b.Fatal(e)
				}
				if _, e = x.Lookup("/v"); e != nil {
					b.Fatal(e)
				}
			}
			var workers atomic.Uint32
			db.Gets = 0
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				i := (workers.Add(1) - 1) % 8
				tr := &nodes[i]
				id := rev[int(i)%roots]
				for pb.Next() {
					x, e := tr.Open(ctx, id)
					if e != nil {
						b.Error(e)
						return
					}
					if _, e = x.Lookup("/v"); e != nil || x.ID != id {
						b.Error("wrong snapshot", e)
						return
					}
				}
			})
			b.StopTimer()
			if db.Gets != int64(b.N) {
				b.Fatalf("expected one head per lookup, got %d GETs in %d reads", db.Gets, b.N)
			}
			b.ReportMetric(float64(db.Gets)/float64(b.N), "GET/op")
		})
	}
}
