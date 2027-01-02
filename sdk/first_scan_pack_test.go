package packfs

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// Cross the threshold where a first upload reads file contents only when packing.
func firstScanFiles(t testing.TB) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	paths := make([]string, smallPackEntries+1)
	data := bytes.Repeat([]byte("x"), 1024)
	for i := range paths {
		name := fmt.Sprintf("f%04d", i)
		paths[i] = "/" + name
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, paths
}

func TestFirstScanPackReplacement(t *testing.T) {
	dir, paths := firstScanFiles(t)
	files, _, err := inspect(t.Context(), dir, "/", Options{pipeline: true})
	if err != nil {
		t.Fatal(err)
	}
	v := files[paths[0]]
	if v.Digest != "" {
		t.Fatal("expected deferred hash")
	}
	if _, err := encodePack(t.Context(), "/", []item{*v}, io.Discard, true); err != nil {
		t.Fatal(err)
	}
	wrongMode := *v
	wrongMode.Executable = !v.Executable
	if _, err := encodePack(t.Context(), "/", []item{wrongMode}, io.Discard, true); err == nil {
		t.Error("accepted stale executable bit")
	}
	next := filepath.Join(dir, "next")
	if err := os.WriteFile(next, bytes.Repeat([]byte("y"), int(v.Size)), 0600); err != nil {
		t.Fatal(err)
	}
	// Unix can identify a replacement even if it preserves size and mtime.
	// Other platforms may only expose the size and timestamps.
	stamp := time.Unix(0, v.modified)
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		stamp = stamp.Add(-time.Minute)
	}
	if err := os.Chtimes(next, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, v.local); err != nil {
		t.Fatal(err)
	}
	if _, err := encodePack(t.Context(), "/", []item{*v}, io.Discard, true); err == nil {
		t.Fatal("accepted replacement after deferred first scan")
	}
}

func BenchmarkFirstScanPack(b *testing.B) {
	dir, paths := firstScanFiles(b)
	batch := make([]item, len(paths))
	b.SetBytes(int64(len(paths)) * 1024)
	b.ReportAllocs()
	for b.Loop() {
		files, _, err := inspect(b.Context(), dir, "/", Options{pipeline: true})
		if err != nil {
			b.Fatal(err)
		}
		for i, key := range paths {
			batch[i] = *files[key]
		}
		if batch[0].Digest != "" {
			b.Fatal("expected deferred hash")
		}
		if _, err := encodePack(b.Context(), "/", batch, io.Discard, true); err != nil {
			b.Fatal(err)
		}
	}
}
