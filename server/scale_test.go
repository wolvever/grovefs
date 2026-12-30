package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wolvever/packfs/sdk"
)

// Keep the source, object store and restored tree on the test volume.
// Fingerprints and data generation are outside the transfer timings.
func TestSmallScale(t *testing.T) {
	if os.Getenv("PACKFS_SCALE") != "1" {
		t.Skip("large filesystem workload")
	}
	for _, n := range []int{20, 100, 1000, 10000, 50000, 100000, 200000} {
		sizes := []int{128}
		if n == 100000 {
			sizes = []int{0, 128, 1024, 4096}
		}
		for _, size := range sizes {
			if !t.Run(fmt.Sprintf("%dx%d", n, size), func(t *testing.T) {
				_, writer, reader := nodes(t, 4)
				src, dst := t.TempDir(), filepath.Join(t.TempDir(), "out")
				data := bytes.Repeat([]byte("x"), size)
				name := func(i int) string {
					if size == 0 {
						return fmt.Sprintf("wide/%06d", i)
					}
					return fmt.Sprintf("pkg/%04d/%06d", i/500, i)
				}
				for i := range n {
					p := filepath.Join(src, name(i))
					if i%500 == 0 {
						must(t, os.MkdirAll(filepath.Dir(p), 0700))
					}
					must(t, os.WriteFile(p, data, 0600))
				}
				if size == 0 {
					for i := range 1000 {
						must(t, os.Mkdir(filepath.Join(src, fmt.Sprint(i)), 0700))
					}
				}
				ctx := t.Context()
				start := time.Now()
				p, e := writer.Sync(ctx, src, "/", packfs.Options{})
				must(t, e)
				elapsed := time.Since(start)
				if p.Packs < (n+packfs.MaxEntries-1)/packfs.MaxEntries {
					t.Fatal("missing packs", p)
				}
				start = time.Now()
				q, e := reader.Sync(ctx, dst, "/", packfs.Options{Pull: true, Revision: p.Revision})
				must(t, e)
				t.Logf("small files=%d size=%d packs=%d upload_us=%d sent=%d pull_us=%d received=%d", n, size, p.Packs, elapsed.Microseconds(), p.Sent, time.Since(start).Microseconds(), q.Sent)
				if p.Revision != q.Revision {
					t.Fatal("wrong checkout")
				}
				for i := range n {
					got, e := os.ReadFile(filepath.Join(dst, name(i)))
					must(t, e)
					if !bytes.Equal(got, data) {
						t.Fatal(i)
					}
				}
				if size == 0 {
					for i := range 1000 {
						entries, err := os.ReadDir(filepath.Join(dst, fmt.Sprint(i)))
						must(t, err)
						if len(entries) != 0 {
							t.Fatal("expected empty directory")
						}
					}
				}
			}) {
				return
			}
		}
	}
}

func TestBlobScale(t *testing.T) {
	if os.Getenv("PACKFS_SCALE") != "1" {
		t.Skip("large filesystem workload")
	}
	for _, mib := range []int64{10, 100, 1024, 5120, 10240} {
		for _, random := range []bool{false, true} {
			if !t.Run(fmt.Sprintf("%d-random=%t", mib, random), func(t *testing.T) {
				_, writer, reader := nodes(t, 16)
				ctx := t.Context()
				dir := t.TempDir()
				name := "data"
				path := filepath.Join(dir, name)
				f, e := os.Create(path)
				must(t, e)
				size := mib << 20
				if random {
					_, e = io.CopyN(f, rand.New(rand.NewSource(123)), size)
				} else {
					e = f.Truncate(size)
				}
				must(t, e)
				must(t, f.Close())
				base := "0"
				dst := filepath.Join(t.TempDir(), "out")
				cache := t.TempDir()
				send := func(op string) {
					t.Helper()
					start := time.Now()
					p, e := writer.Sync(ctx, dir, "/", packfs.Options{Base: base, Delete: true})
					must(t, e)
					elapsed := time.Since(start)
					if p.Revision == base {
						t.Fatal("missed edit", op)
					}
					base = p.Revision
					start = time.Now()
					q, e := reader.Sync(ctx, dst, "/", packfs.Options{Pull: true, Delete: true, Revision: base, CacheDir: cache})
					must(t, e)
					t.Logf("blob mib=%d random=%t op=%s upload_us=%d sent=%d pull_us=%d received=%d", mib, random, op, elapsed.Microseconds(), p.Sent, time.Since(start).Microseconds(), q.Sent)
					digest := func(path string) string {
						f, e := os.Open(path)
						must(t, e)
						defer f.Close()
						h := sha256.New()
						_, e = io.Copy(h, f)
						must(t, e)
						return hex.EncodeToString(h.Sum(nil))
					}
					info, e := reader.Stat(ctx, "/"+name, base)
					must(t, e)
					files, e := os.ReadDir(dst)
					must(t, e)
					if len(files) != 1 || info.Digest != digest(path) || info.Digest != digest(filepath.Join(dst, name)) {
						t.Fatal("restore mismatch", op)
					}
				}
				send("initial")
				if mib > 100 {
					return
				}
				f, e = os.OpenFile(path, os.O_RDWR, 0600)
				must(t, e)
				for _, edit := range []struct {
					name        string
					off, length int64
				}{
					{"append", size, 4096}, {"truncate", size, 0}, {"first", 0, 4096}, {"middle", size / 2, 4096},
					{"last", size - 4096, 4096}, {"1pct", 0, size / 100}, {"10pct", 0, size / 10}, {"50pct", 0, size / 2},
				} {
					if edit.length == 0 {
						must(t, f.Truncate(edit.off))
					} else {
						_, e = f.Seek(edit.off, io.SeekStart)
						must(t, e)
						_, e = io.CopyN(f, rand.New(rand.NewSource(edit.length+edit.off)), edit.length)
						must(t, e)
					}
					send(edit.name)
				}
				next, e := os.Create(filepath.Join(dir, "next"))
				must(t, e)
				_, e = next.WriteString("prefix")
				must(t, e)
				_, e = f.Seek(0, io.SeekStart)
				must(t, e)
				_, e = io.Copy(next, f)
				must(t, e)
				must(t, f.Close())
				must(t, next.Close())
				must(t, os.Rename(next.Name(), path))
				send("prefix")
				name = "renamed"
				must(t, os.Rename(path, filepath.Join(dir, name)))
				path = filepath.Join(dir, name)
				send("rename")
			}) {
				return
			}
		}
	}
}
