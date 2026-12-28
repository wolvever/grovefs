package packfs

import (
	"context"
	"errors"
	"fmt"

	"os"
	"path/filepath"
	"testing"
)

func TestCaptureRejectsInvalidWorkspace(t *testing.T) {
	ctx := t.Context()
	src, tmp := t.TempDir(), t.TempDir()
	var client Client
	reject := func(t *testing.T, o CaptureOptions) {
		t.Helper()
		o.Base = "0"
		if o.TempDir == "" {
			o.TempDir = tmp
		}
		capture, e := client.Capture(ctx, src, "/", o)
		if e == nil {
			_ = capture.Close()
			t.Fatal("unexpected capture", o)
		}
		if files, err := os.ReadDir(tmp); err != nil || len(files) > 0 {
			t.Fatal("leaked staging", files, err)
		}
	}
	reject(t, CaptureOptions{TempDir: src})
	for _, bad := range []string{"", "/absolute", "../outside", "a//x", "a/../x", "missing/file"} {
		reject(t, CaptureOptions{Changes: []string{bad}, Delete: true})
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, e := client.Capture(cancelCtx, src, "/", CaptureOptions{}); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	if err := os.Mkdir(filepath.Join(src, "dir"), 0700); err != nil {
		t.Fatal(err)
	}
	reject(t, CaptureOptions{Changes: []string{"dir"}})
	t.Run("symlink", func(t *testing.T) {
		if err := os.Symlink(t.TempDir(), filepath.Join(src, "link")); err != nil {
			t.Skip(err)
		}
		reject(t, CaptureOptions{})
		reject(t, CaptureOptions{Changes: []string{"link/file"}, Delete: true})
	})
}

func TestCaptureDetectsReplacement(t *testing.T) {
	src := t.TempDir()
	name := filepath.Join(src, "file")
	if err := os.WriteFile(name, []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(name, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	from, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	to, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	if err = stageFile(t.Context(), from, to, "file", before); err == nil {
		t.Fatal("accepted a replacement")
	}
}

// Measure local capture and release only. Publication uses the Sync benchmarks.
func BenchmarkWorkspaceCapture(b *testing.B) {
	src, tmp := b.TempDir(), b.TempDir()
	for i := range 100 {
		if e := os.WriteFile(filepath.Join(src, fmt.Sprint(i)), make([]byte, 4096), 0600); e != nil {
			b.Fatal(e)
		}
	}
	var client Client
	for _, tc := range []struct {
		name string
		o    CaptureOptions
	}{
		{"Full", CaptureOptions{}},
		{"One", CaptureOptions{Changes: []string{"0"}}},
		{"BorrowSealed", CaptureOptions{Sealed: true}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			o := tc.o
			o.Base, o.TempDir = "0", tmp
			b.ReportAllocs()
			for b.Loop() {
				x, e := client.Capture(b.Context(), src, "/", o)
				if e != nil {
					b.Fatal(e)
				}
				if e = x.Close(); e != nil {
					b.Fatal(e)
				}
			}
		})
	}
}
