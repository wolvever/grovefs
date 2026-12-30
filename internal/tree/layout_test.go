package tree

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

// Measure retained objects and current checkout reads separately. A test
// overlay can skip compactEdit without changing cache size or retention.
func TestEditLayout(t *testing.T) {
	variant := os.Getenv("PACKFS_LAYOUT")
	if variant == "" {
		t.Skip("set PACKFS_LAYOUT to on or off")
	}
	for _, mode := range []string{"hot", "restart", "four", "same", "multi", "spread"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			db := store.NewSimStore(93)
			tr := Tree{DB: db, Root: "edits", Keep: 8, GroupPages: true}
			caches := make([]*Cache, 4)
			for i := range caches {
				caches[i] = NewCache(32 << 20)
			}
			base := "0"
			const count = 500
			var sent int
			for i := range count {
				tr.Cache = caches[0]
				if mode == "restart" {
					tr.Cache = NewCache(32 << 20)
				}
				if mode == "four" {
					tr.Cache = caches[i%len(caches)]
				}
				var buf bytes.Buffer
				w := zip.NewWriter(&buf)
				files := 1
				if mode == "multi" {
					files = 3
				}
				for j := range files {
					n := i
					if mode == "same" {
						n = 0
					}
					name := fmt.Sprintf("f%04d-%d", n, j)
					if mode == "spread" {
						name = fmt.Sprintf("d%03d/%s", i%128, name)
					}
					f, e := w.CreateHeader(&zip.FileHeader{Name: name})
					ok(t, e)
					_, e = fmt.Fprintf(f, "%0128d", i+1)
					ok(t, e)
				}
				ok(t, w.Close())
				sent += buf.Len()
				rev, e := tr.MergeZIP(ctx, "/", base, "", &buf, store.Hash(buf.Bytes()))
				ok(t, e)
				if rev.Parent != base {
					t.Fatal("unexpected revision")
				}
				base = rev.ID
			}
			gets, puts := db.Gets, db.Puts
			storage := func() (payload, meta int) {
				var keys []string
				ok(t, db.Walk(ctx, "edits/", func(k string, _ time.Time) error { keys = append(keys, k); return nil }))
				for _, k := range keys {
					data, _, e := store.Read(ctx, db, k)
					ok(t, e)
					if strings.Contains(k, "/uploads/") {
						payload += len(data)
					} else {
						meta += len(data)
					}
				}
				return
			}
			read := func() int64 {
				x, e := tr.Open(ctx, base)
				ok(t, e)
				out, _, e := x.PrepareDirectory("/", false)
				ok(t, e)
				before := db.Gets
				ok(t, out(io.Discard))
				return db.Gets - before
			}
			warm := read()
			tr.Cache = nil
			cold := read()
			if mode == "hot" && (variant != "on" && variant != "off" || (variant == "on") != (cold < count)) {
				t.Fatalf("variant %q mismatched pack count %d", variant, cold)
			}
			all, meta := storage()
			for _, age := range []time.Duration{3 * time.Hour, 25 * time.Hour} {
				_, e := tr.Collect(ctx, db.Advance(age))
				ok(t, e)
			}
			ok(t, tr.Check(ctx))
			kept, keptMeta := storage()
			manual, e := tr.Compact(ctx, 8<<20)
			ok(t, e)
			ok(t, tr.Check(ctx))
			base = manual.Revision
			t.Logf("layout variant=%s mode=%s changes=%d sent=%d get=%d put=%d warm=%d cold=%d payload=%d metadata=%d kept=%d kept_meta=%d rewrite=%d compact_get=%d",
				variant, mode, count, sent, gets, puts, warm, cold, all, meta, kept, keptMeta, manual.Written, read())
		})
	}
}
