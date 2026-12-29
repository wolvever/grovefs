package server

import (
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	g "github.com/wolvever/packfs/sdk"
)

// The SDK's payload count excludes listings and transfer instructions in some
// versions. Count every HTTP response body on the PackFS side independently.
// Presigned transfers go straight to the provider and bypass this writer.
type deltaWriter struct {
	http.ResponseWriter
	total *atomic.Int64
}

func (w deltaWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w deltaWriter) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	w.total.Add(int64(n))
	return n, err
}

func deltaDigests(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	must(t, filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name, err := filepath.Rel(dir, p)
		if err != nil || !d.Type().IsRegular() {
			return g.Invalid
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return err
		}
		files[filepath.ToSlash(name)] = fmt.Sprintf("%x", h.Sum(nil))
		return nil
	}))
	return files
}

// Set PACKFS_TEST_DELTA_DIR to a directory with two regular-file trees,
// before and after. Include at least one modified path in both trees.
func cloudDelta(t *testing.T, root string, s Server, meter *cloudStore) {
	ctx := t.Context()
	before := filepath.Join(root, "before")
	after := filepath.Join(root, "after")
	first, last := deltaDigests(t, before), deltaDigests(t, after)
	var changed int
	var sample string
	for name, sum := range first {
		if last[name] != "" && sum != last[name] {
			changed++
			if sample == "" || name < sample {
				sample = name
			}
		}
	}
	if changed == 0 {
		t.Fatal("expected a modified file")
	}
	t.Logf("fixtures before=%d after=%d modified=%d", len(first), len(last), changed)
	var requests, response atomic.Int64
	node := func(s Server) *g.Client {
		s.ChunkCloud = true
		s.Cache = tree.NewCache(64 << 20)
		h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			s.ServeHTTP(deltaWriter{w, &response}, r)
		}))
		t.Cleanup(h.Close)
		c, err := g.New(h.URL, s.Token, "/project")
		must(t, err)
		return c
	}
	// Only expose ordinary store reads and writes when measuring the
	// server data path. The same provider still stores every object.
	if os.Getenv("PACKFS_TEST_DELTA_SERVER") == "1" {
		s.DB = struct{ store.Store }{meter}
	}
	writer, reader := node(s), node(s)
	dst := filepath.Join(t.TempDir(), "out")
	pull := g.Options{Pull: true, Delete: true, CacheDir: t.TempDir()}
	push := g.Options{ChunkFiles: true, Delete: true, CacheDir: t.TempDir()}
	run := func(phase string, c *g.Client, dir string, opts g.Options) g.Plan {
		t.Log("start", phase)
		start := time.Now()
		p, err := c.Sync(ctx, dir, "/", opts)
		meter.report(t, phase, start)
		if err != nil {
			t.Fatalf("%s sync failed: %T", phase, err)
		}
		t.Logf("wire %s requests=%d response=%d payload=%d changed=%d filesBytes=%d",
			phase, requests.Swap(0), response.Swap(0), p.Sent, p.Added, p.Bytes)
		return p
	}
	initial := run("upload", writer, before, push)
	pull.Revision = initial.Revision
	run("checkout", reader, dst, pull)
	if !maps.Equal(first, deltaDigests(t, dst)) {
		t.Fatal("initial checkout mismatch")
	}
	push.Base = initial.Revision
	edit := run("edit", writer, after, push)
	if edit.Revision == initial.Revision {
		t.Fatal("missing edited revision")
	}
	if os.Getenv("PACKFS_TEST_DELTA_COLD") == "1" {
		reader = node(s)
	}
	pull.Revision = edit.Revision
	run("pull", reader, dst, pull)
	if !maps.Equal(last, deltaDigests(t, dst)) {
		t.Fatal("partial checkout mismatch")
	}
	if p := run("repeat", reader, dst, pull); p.Added != 0 || p.Removed != 0 || p.Sent != 0 {
		t.Fatal("unchanged pull transferred data")
	}
	h := sha256.New()
	must(t, reader.Download(ctx, "/"+sample, initial.Revision, false, h))
	if fmt.Sprintf("%x", h.Sum(nil)) != first[sample] {
		t.Fatal("original revision changed")
	}
}
