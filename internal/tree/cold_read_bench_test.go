package tree

import (
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

// Separate the storage and verification work from process startup and
// HTTP. The operating system can keep its file cache in both cases.
func BenchmarkPinnedDisk(b *testing.B) {
	ctx := b.Context()
	tr := Tree{Root: "app", DB: store.Disk(b.TempDir()), GroupPages: true}
	const value = "published"
	rev, err := tr.WriteContent(ctx, "/value", "0", "seed", false, strings.NewReader(value))
	if err != nil {
		b.Fatal(err)
	}
	for _, mode := range []string{"Cold", "Warm"} {
		b.Run(mode, func(b *testing.B) {
			tr.Cache = NewCache(1 << 20)
			var head, view, page, content time.Duration
			read := func() {
				start := time.Now()
				x, err := tr.readHead(ctx)
				if err != nil {
					b.Fatal(err)
				}
				a := time.Now()
				y, err := x.At(rev.ID)
				if err != nil {
					b.Fatal(err)
				}
				c := time.Now()
				v, err := y.Lookup("/value")
				if err != nil {
					b.Fatal(err)
				}
				d := time.Now()
				r, err := y.SmallReader(v)
				if err != nil || r.Len() != len(value) {
					b.Fatal("verified read", err)
				}
				head += a.Sub(start)
				view += c.Sub(a)
				page += d.Sub(c)
				content += time.Since(d)
			}
			if mode == "Warm" {
				read()
				head, view, page, content = 0, 0, 0, 0
			}
			for b.Loop() {
				if mode == "Cold" {
					tr.Cache = NewCache(1 << 20)
				}
				read()
			}
			for name, elapsed := range map[string]time.Duration{"head": head, "view": view, "page": page, "verified": content} {
				b.ReportMetric(float64(elapsed)/float64(b.N), name+"-ns/op")
			}
		})
	}
}
