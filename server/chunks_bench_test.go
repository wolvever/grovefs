package server

import (
	"bytes"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

// Use the three named input files from the disk trials in docs/perf.md.
func TestChunkTrial(t *testing.T) {
	if os.Getenv("PACKFS_DISK_BENCH_DIR") == "" {
		t.Skip("set PACKFS_DISK_BENCH_DIR to the disk input directory")
	}

	for _, name := range []string{"skill", "lock", "random", "codex.tar"} {
		var data []byte
		if name == "random" {
			data = make([]byte, 1412675)
			rand.New(rand.NewSource(71)).Read(data)
		} else {
			var e error
			data, e = os.ReadFile(filepath.Join(os.Getenv("PACKFS_DISK_BENCH_DIR"), name))
			must(t, e)
		}
		dir := t.TempDir()
		must(t, os.WriteFile(filepath.Join(dir, name), data, 0600))

		s, c, d := nodes(t, 3)
		runtime.GC()
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		start := time.Now()
		p, e := c.Sync(t.Context(), dir, "/", packfs.Options{})
		must(t, e)
		ms := time.Since(start).Microseconds()
		runtime.ReadMemStats(&b)
		var got bytes.Buffer
		must(t, d.Download(t.Context(), "/"+name, p.Revision, false, &got))
		if !bytes.Equal(got.Bytes(), data) {
			t.Fatal("corrupt")
		}
		var n int64
		must(t, filepath.Walk(string(s.DB.(store.Disk)), func(p string, i os.FileInfo, e error) error {
			if e == nil && i.Mode().IsRegular() {
				n += i.Size()
			}
			return e
		}))
		t.Log("TRIAL", name, p.Sent, n, ms, b.TotalAlloc-a.TotalAlloc, b.Mallocs-a.Mallocs)
	}
}
