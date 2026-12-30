package server

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func TestSymlinkSyncExportImportFreezeAndConflicts(t *testing.T) {
	ctx := t.Context()
	_, writer, reader := nodes(t, 16)

	src := t.TempDir()
	must(t, os.WriteFile(filepath.Join(src, "COPYING"), []byte("MIT License\n"), 0644))
	must(t, os.MkdirAll(filepath.Join(src, "vendor", "bubblewrap"), 0755))
	must(t, os.WriteFile(filepath.Join(src, "vendor", "bubblewrap", "COPYING"), []byte("LGPL-2+\n"), 0644))
	must(t, os.Symlink("COPYING", filepath.Join(src, "vendor", "bubblewrap", "LICENSE")))
	must(t, os.MkdirAll(filepath.Join(src, "bin"), 0755))
	must(t, os.Symlink("../COPYING", filepath.Join(src, "bin", "tool-license")))
	// External and escaping symlinks must be skipped rather than failing Sync.
	must(t, os.Symlink("/usr/bin/env", filepath.Join(src, "ext_env")))
	must(t, os.Symlink("../../outside", filepath.Join(src, "escape_ref")))

	first, err := writer.Sync(ctx, src, "/repo", packfs.Options{})
	must(t, err)
	if first.Added != 8 || first.Skipped != 2 {
		t.Fatalf("unexpected initial sync plan: %+v", first)
	}

	st, err := reader.Stat(ctx, "/repo/vendor/bubblewrap/LICENSE", "")
	must(t, err)
	if st.Symlink != "COPYING" || st.Directory {
		t.Fatalf("unexpected symlink stat: %+v", st)
	}

	// Unchanged sync must hit local index cache and skip external links again.
	same, err := writer.Sync(ctx, src, "/repo", packfs.Options{})
	must(t, err)
	if same.Added != 0 || same.Revision != first.Revision || same.Skipped != 2 {
		t.Fatalf("expected no-op re-sync, got %+v", same)
	}

	// Creating a child entry beneath a symlink path must fail with HTTP 409.
	_, err = writer.Apply(ctx, "create", packfs.Operation{Path: "/repo/bin/tool-license/sub"})
	status(t, err, 409)

	// Server must reject unsafe symlink targets submitted over the wire.
	_, err = writer.Begin(ctx, packfs.Upload{
		Operation: packfs.Operation{Path: "/repo"},
		Symlinks:  []packfs.Symlink{{Path: "/repo/bad", Target: "../../etc/passwd"}},
	})
	status(t, err, 400)

	// Pull materializes symlinks and allows relative resolution inside the checkout.
	dst := t.TempDir()
	pulled, err := reader.Sync(ctx, dst, "/repo", packfs.Options{Pull: true})
	must(t, err)
	if pulled.Added != 7 {
		t.Fatalf("unexpected pull plan: %+v", pulled)
	}
	gotTarget, err := os.Readlink(filepath.Join(dst, "vendor", "bubblewrap", "LICENSE"))
	must(t, err)
	if gotTarget != "COPYING" {
		t.Fatalf("got symlink target %q, want COPYING", gotTarget)
	}
	resolved, err := os.ReadFile(filepath.Join(dst, "vendor", "bubblewrap", "LICENSE"))
	must(t, err)
	if string(resolved) != "LGPL-2+\n" {
		t.Fatalf("unexpected content via symlink: %q", string(resolved))
	}

	// Known-path symlink target update via SyncChanges + incremental pull.
	must(t, os.Remove(filepath.Join(src, "bin", "tool-license")))
	must(t, os.Symlink("../vendor/bubblewrap/COPYING", filepath.Join(src, "bin", "tool-license")))
	second, err := writer.SyncChanges(ctx, src, "/repo", []string{"bin/tool-license"}, packfs.Options{Base: first.Revision})
	must(t, err)
	if second.Added != 1 || second.Revision == first.Revision {
		t.Fatalf("unexpected SyncChanges plan: %+v", second)
	}
	inc, err := reader.Sync(ctx, dst, "/repo", packfs.Options{Pull: true, Delete: true})
	must(t, err)
	if inc.Added != 1 {
		t.Fatalf("unexpected incremental pull: %+v", inc)
	}
	gotTarget2, err := os.Readlink(filepath.Join(dst, "bin", "tool-license"))
	must(t, err)
	if filepath.ToSlash(gotTarget2) != "../vendor/bubblewrap/COPYING" {
		t.Fatalf("got updated symlink target %q", gotTarget2)
	}

	// ZIP export + Import + Freeze must all preserve symlinks.
	zipPath := filepath.Join(t.TempDir(), "repo.zip")
	zf, err := os.Create(zipPath)
	must(t, err)
	must(t, reader.Download(ctx, "/repo", second.Revision, true, zf))
	must(t, zf.Close())

	imp, err := writer.Import(ctx, zipPath, "/imported", packfs.Options{})
	must(t, err)
	impStat, err := reader.Stat(ctx, "/imported/bin/tool-license", imp.Revision)
	must(t, err)
	if impStat.Symlink != "../vendor/bubblewrap/COPYING" {
		t.Fatalf("imported symlink lost target: %+v", impStat)
	}

	arc, err := reader.Freeze(ctx, second.Revision)
	must(t, err)
	frozenDst := t.TempDir()
	_, err = reader.Sync(ctx, frozenDst, "/repo", packfs.Options{Pull: true, Revision: arc.ID})
	must(t, err)
	frozenTarget, err := os.Readlink(filepath.Join(frozenDst, "bin", "tool-license"))
	must(t, err)
	if filepath.ToSlash(frozenTarget) != "../vendor/bubblewrap/COPYING" {
		t.Fatalf("frozen checkout lost symlink target: %q", frozenTarget)
	}
}

func TestCompressedViewsSplitRingAndSmallPackCompaction(t *testing.T) {
	ctx := t.Context()
	diskDir := t.TempDir()
	s := Server{DB: store.Disk(diskDir), Token: packfs.Token(), Prefix: "opt", Keep: 64}
	h := httptest.NewServer(s)
	defer h.Close()
	c, err := packfs.New(h.URL, s.Token, "/apps/demo")
	must(t, err)

	src := t.TempDir()
	for _, dirName := range []string{"a", "e", "j", "p", "z"} {
		must(t, os.MkdirAll(filepath.Join(src, dirName), 0755))
		for i := range 600 {
			must(t, os.WriteFile(filepath.Join(src, dirName, fmt.Sprintf("f%04d.txt", i)), fmt.Appendf(nil, "%s-%d", dirName, i), 0644))
		}
	}
	basePlan, err := c.Sync(ctx, src, "/", packfs.Options{})
	must(t, err)
	rev := basePlan.Revision

	// Cycle edits across 5 distant 512-row pages (/a, /e, /j, /p, /z) to verify RecentEdits
	// splits all 5 hot pages into 64-row pages (>=40 pages total) and PFZ1-compresses views >= 4 KiB.
	hotPaths := []string{"/a/f0001.txt", "/e/f0100.txt", "/j/f0200.txt", "/p/f0300.txt", "/z/f0500.txt"}
	for turn := range 30 {
		targetPath := hotPaths[turn%len(hotPaths)]
		text := fmt.Sprintf("turn-%d", turn)
		res, err := c.ApplyBatch(ctx, packfs.Batch{
			Base: rev,
			Changes: []packfs.Edit{{
				Op:      "write",
				Path:    targetPath,
				Content: &text,
			}},
		})
		must(t, err)
		rev = res.ID
	}

	tr := s.Tree("/apps/demo")
	tx, err := tr.Open(ctx, rev)
	must(t, err)
	if len(tx.Pages) < 38 {
		t.Fatalf("expected RecentEdits to split all 5 distant pages (>=38 pages), got %d", len(tx.Pages))
	}

	viewRaw, _, err := store.Read(ctx, s.DB, tr.Key("views/"+rev))
	must(t, err)
	if !bytes.HasPrefix(viewRaw, []byte("PFZ1")) {
		t.Fatalf("expected >=4 KiB view object to be PFZ1 compressed, len=%d prefix=%q", len(viewRaw), viewRaw[:min(8, len(viewRaw))])
	}

	// Produce 6 tiny single-file ZIP packs via SyncChanges, then run Compact.
	for i := range 6 {
		rel := fmt.Sprintf("a/f%04d.txt", 10+i)
		must(t, os.WriteFile(filepath.Join(src, filepath.FromSlash(rel)), fmt.Appendf(nil, "small-pack-%d-%s", i, strings.Repeat("x", 64)), 0644))
		p, err := c.SyncChanges(ctx, src, "/", []string{rel}, packfs.Options{Base: rev})
		must(t, err)
		rev = p.Revision
	}

	maint, err := tr.Compact(ctx, 64<<20)
	must(t, err)
	if maint.Repacked < 6 {
		t.Fatalf("expected Compact to coalesce >=6 tiny edit packs, got %+v", maint)
	}
	if maint.Merged == 0 {
		t.Fatalf("expected Compact to merge split pages, got %+v", maint)
	}
	must(t, tr.Check(ctx))
}

func TestCaseInsensitivePullCollision(t *testing.T) {
	ctx := t.Context()
	_, writer, reader := nodes(t, 8)
	upper, lower := "upper\n", "lower\n"
	res, err := writer.ApplyBatch(ctx, packfs.Batch{
		Base: "0",
		Changes: []packfs.Edit{
			{Op: "write", Path: "/README.md", Content: &upper},
			{Op: "write", Path: "/readme.md", Content: &lower},
		},
	})
	must(t, err)

	probeDir := t.TempDir()
	probeA := filepath.Join(probeDir, "case-probe-a")
	must(t, os.WriteFile(probeA, []byte("1"), 0600))
	st1, e1 := os.Lstat(probeA)
	st2, e2 := os.Lstat(filepath.Join(probeDir, "case-probe-A"))
	caseInsensitive := e1 == nil && e2 == nil && os.SameFile(st1, st2)

	dst := filepath.Join(t.TempDir(), "checkout")
	_, err = reader.Sync(ctx, dst, "/", packfs.Options{Pull: true, Revision: res.ID})
	if caseInsensitive {
		if err == nil || !strings.Contains(err.Error(), "case-insensitive path collision") {
			t.Fatalf("expected case-insensitive path collision error, got %v", err)
		}
	} else {
		must(t, err)
	}
}

// BenchmarkNamedUploads times publication only. It excludes local edits and setup.
func BenchmarkNamedUploads(b *testing.B) {
	for _, tc := range []struct {
		name          string
		count         int
		update, cache bool
	}{
		{"edit1024", 1024, true, true},
		{"same1024", 1024, false, true},
		{"edit1", 1, true, true},
		{"same1", 1, false, true},
		{"cold1024", 1024, true, false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			_, c, _ := nodes(b, 64)
			dir := b.TempDir()
			ctx := b.Context()
			var names []string
			data := bytes.Repeat([]byte("function hi(){return 1;}\n"), 64)
			for i := range 1024 {
				n := fmt.Sprintf("pkg%02d/sub/%05d.txt", i/32, i)
				names = append(names, n)
				f := filepath.Join(dir, n)
				must(b, os.MkdirAll(filepath.Dir(f), 0755))
				must(b, os.WriteFile(f, data, 0644))
			}
			opt := packfs.Options{}
			if tc.cache {
				opt.CacheDir = b.TempDir()
			}
			first, err := c.Sync(ctx, dir, "/", opt)
			must(b, err)
			opt.Base = first.Revision
			var sent int64
			counter := 0
			for b.Loop() {
				if tc.update {
					b.StopTimer()
					counter++
					data[0] = byte(counter % 2)
					for _, n := range names[:tc.count] {
						must(b, os.WriteFile(filepath.Join(dir, n), data, 0644))
					}
					b.StartTimer()
				}
				p, err := c.SyncChanges(ctx, dir, "/", names[:tc.count], opt)
				must(b, err)
				if tc.update && p.Added != tc.count {
					b.Fatal(p)
				}
				sent += p.Sent
				opt.Base = p.Revision
			}
			b.ReportMetric(float64(sent)/float64(b.N), "sent/op")
		})
	}
}
