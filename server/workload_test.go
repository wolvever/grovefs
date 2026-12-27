package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	g "github.com/wolvever/grovefs/sdk"
)

func TestWorkload(t *testing.T) {
	if os.Getenv("GROVEFS_BENCH") == "" {
		t.Skip("part of the baseline")
	}
	ctx := context.Background()
	s, c, other := nodes(t, 8)
	dir, dst := t.TempDir(), t.TempDir()
	files := func(n int, b byte) {
		for i := 0; i < n; i++ {
			must(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%04d", i)), bytes.Repeat([]byte{b}, 4096), 0644))
		}
	}
	run := func(name string, c *g.Client, d string, o g.Options) g.Plan {
		start := time.Now()
		p, e := c.Sync(ctx, d, "/src", o)
		must(t, e)
		t.Logf("WORK %s,%.3f,%d,%d,%d,%d,%d", name, float64(time.Since(start).Microseconds())/1000, p.Added, p.Removed, p.Sent, p.Packs, p.Blobs)
		return p
	}
	files(1000, 'a')
	orig := run("push-1000", c, dir, g.Options{})
	run("push-noop", other, dir, g.Options{})
	run("pull-1000", other, dst, g.Options{Pull: true})
	files(10, 'b')
	run("push-1pct", c, dir, g.Options{})
	run("pull-1pct", other, dst, g.Options{Pull: true})
	run("switch-previous", other, dst, g.Options{Pull: true, Revision: orig.Revision})
	files(500, 'c')
	run("push-50pct", c, dir, g.Options{})
	run("overwrite", c, dir, g.Options{Overwrite: true})
	name := filepath.Join(t.TempDir(), "large")
	f, e := os.Create(name)
	must(t, e)
	must(t, f.Truncate(g.PackLimit+17))
	must(t, f.Close())
	p := run("upload-64MiB-plus-17", c, name, g.Options{Overwrite: true})
	if p.Blobs != 2 {
		t.Fatal(p)
	}
	run("download-64MiB-plus-17", other, filepath.Join(t.TempDir(), "large"), g.Options{Pull: true})
	// Each concurrent writer owns an independent root.
	for _, n := range []int{1, 10, 100} {
		h := httptest.NewServer(s)
		start := time.Now()
		errs := make(chan error, n)
		var group sync.WaitGroup
		for i := 0; i < n; i++ {
			group.Add(1)
			go func() {
				defer group.Done()
				client, e := g.New(h.URL, s.Token, fmt.Sprintf("/p%d-%d", n, i))
				if e == nil {
					_, e = client.Seed(ctx, map[string][]byte{"main.go": []byte("package main")})
				}
				if e == nil {
					e = client.Download(ctx, "/main.go", "", false, io.Discard)
				}
				errs <- e
			}()
		}
		group.Wait()
		close(errs)
		for e := range errs {
			must(t, e)
		}
		t.Logf("WORK roots-%d,%.3f,%d,0,%d,%d,0", n, float64(time.Since(start).Microseconds())/1000, n, 0, n)
		h.Close()
	}
}
