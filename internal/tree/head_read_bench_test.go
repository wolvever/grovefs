package tree

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

func BenchmarkHeadConflict(b *testing.B) {
	for _, mode := range []string{"Memory", "Disk"} {
		b.Run(mode, func(b *testing.B) {
			sim := store.NewSimStore(45)
			tr := Tree{DB: sim, Root: "project", Cache: NewCache(4 << 20)}
			if mode == "Disk" {
				tr.DB = store.Disk(b.TempDir())
			}
			base := "0"
			for i := range 24 {
				v, err := tr.WriteContent(b.Context(), "/main", base, fmt.Sprint(i), false, bytes.NewReader([]byte{byte(i)}))
				if err != nil {
					b.Fatal(err)
				}
				base = v.ID
			}
			stale := ID()
			reads, writes := sim.Gets, sim.Puts
			b.ReportAllocs()
			for b.Loop() {
				_, err := tr.WriteContent(b.Context(), "/main", stale, "late", false, bytes.NewReader([]byte("abc")))
				if !errors.Is(err, Conflict) {
					b.Fatal(err)
				}
			}
			if mode == "Memory" && (sim.Gets-reads != int64(b.N) || sim.Puts != writes) {
				b.Fatal("unexpected object requests")
			}
		})
	}
}
