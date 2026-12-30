package server

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"github.com/wolvever/packfs/sdk"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"testing"
	"time"
)

func fixture(t testing.TB, c *packfs.Client, count int) packfs.Revision {
	t.Helper()
	ctx := context.Background()
	u := packfs.Upload{Operation: packfs.Operation{Path: "/src", Token: packfs.Token()}}
	var packs [][]byte
	for i := 0; i < count; {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		for j := 0; j < packfs.MaxEntries && i < count; j++ {
			w, e := z.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("d%03d/f%06d.txt", i/500, i)})
			must(t, e)
			_, e = fmt.Fprintf(w, "package demo // %06d\n", i)
			must(t, e)
			i++
		}
		must(t, z.Close())
		packs = append(packs, b.Bytes())
		u.Parts = append(u.Parts, packfs.Part{Kind: "zip", Size: int64(b.Len()), Digest: packfs.Hash(b.Bytes())})
	}
	ticket, e := c.Begin(ctx, u)
	must(t, e)
	for i, p := range packs {
		must(t, c.Put(ctx, ticket, i, bytes.NewReader(p), int64(len(p))))
	}
	rev, e := c.Commit(ctx, ticket.ID)
	must(t, e)
	return rev
}
func BenchmarkRevision(b *testing.B) {
	_, a, c := nodes(b, 512)
	fixture(b, a, 10000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, e := c.Stat(context.Background(), "/src/d001/f000500.txt", "")
		must(b, e)
	}
}
func TestBaseline(t *testing.T) {
	if os.Getenv("PACKFS_BENCH") == "" {
		t.Skip("set PACKFS_BENCH=1 for the full baseline")
	}
	ctx := context.Background()
	for _, count := range []int{100, 10000, 100000} {
		s, a, b := nodes(t, 512)
		run := func(name string, n int, f func(int)) {
			samples := make([]float64, n)
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			for i := range samples {
				start := time.Now()
				f(i)
				samples[i] = float64(time.Since(start).Microseconds()) / 1000
			}
			runtime.ReadMemStats(&after)
			sort.Float64s(samples)
			t.Logf("PERF %d,%s,%d,%.3f,%.3f,%.3f,%.3f,%d", count, name, n, samples[0], samples[(n-1)/2], samples[(n*95+99)/100-1], samples[n-1], (after.TotalAlloc-before.TotalAlloc)/uint64(n))
		}
		var first packfs.Revision
		run("seed", 1, func(int) { first = fixture(t, a, count) })
		file := "/src/d000/f000001.txt"
		run("stat", 20, func(int) { _, e := b.Stat(ctx, file, ""); must(t, e) })
		run("cold-read", 20, func(int) { must(t, b.Download(ctx, file, first.ID, false, io.Discard)) })
		run("list-100", 10, func(int) { _, e := b.List(ctx, "/src", "", "", 100); must(t, e) })
		run("archive-base", 1, func(int) { must(t, b.Download(ctx, "/src", "", true, io.Discard)) })
		p := filepath.Join(t.TempDir(), "x")
		rounds := 20
		if count == 100000 {
			rounds = 500
		}
		var last packfs.Plan
		run("single-push", rounds, func(i int) {
			must(t, os.WriteFile(p, []byte(fmt.Sprint(i)), 0644))
			var e error
			last, e = a.Sync(ctx, p, file, packfs.Options{})
			must(t, e)
		})
		run("history", 5, func(int) {
			h, e := b.History(ctx)
			must(t, e)
			if len(h) != rounds+1 {
				t.Fatal(len(h))
			}
		})
		run("diff", 5, func(int) {
			d, e := b.Changes(ctx, "/src", first.ID, last.Revision)
			must(t, e)
			if len(d.Files) != 1 {
				t.Fatal(d)
			}
		})
		run("warm-read", 20, func(int) { must(t, b.Download(ctx, file, "", false, io.Discard)) })
		run("list-all", 1, func(int) {
			v, e := b.Walk(ctx, "/src", "")
			must(t, e)
			if len(v.Files) != count+(count+499)/500 {
				t.Fatal(len(v.Files))
			}
		})
		run("archive-head", 1, func(int) { must(t, b.Download(ctx, "/src", "", true, io.Discard)) })
		var archive packfs.Revision
		run("freeze", 1, func(int) { var err error; archive, err = b.Freeze(ctx, last.Revision); must(t, err) })
		run("archive-reuse", 3, func(int) { must(t, b.Download(ctx, "/", archive.ID, true, io.Discard)) })
		run("copy", 1, func(int) { _, e := a.Apply(ctx, "copy", packfs.Operation{Path: "/src", To: "/copy"}); must(t, e) })
		run("move", 1, func(int) { _, e := a.Apply(ctx, "move", packfs.Operation{Path: "/copy", To: "/moved"}); must(t, e) })
		run("delete", 1, func(int) {
			_, e := a.Apply(ctx, "delete", packfs.Operation{Path: "/moved", Recursive: true})
			must(t, e)
		})
		run("restore", 1, func(int) {
			_, e := a.Apply(ctx, "copy", packfs.Operation{Path: "/src", To: "/src", Overwrite: true, Revision: first.ID})
			must(t, e)
		})
		run("mark", 1, func(int) { _, e := s.Tree("/apps/demo").Collect(ctx, time.Now()); must(t, e) })
	}
}
