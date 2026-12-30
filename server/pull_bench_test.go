package server

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

// BenchmarkPullEdits uses the codex-small sample and 20 batches of 128
// named edits from compare_layerfs.py. Only the final pinned pull is timed.
func BenchmarkPullEdits(b *testing.B) {
	benchmarkPullEdits(b, false)
}

// BenchmarkPullSingleUpdate uses the same changed paths in one publication.
// The base checkout primes a fresh cache before every timed pull. A fixed
// store delay and data rate replace cloud latency.
func BenchmarkPullSingleUpdate(b *testing.B) {
	benchmarkPullEdits(b, true)
}

func benchmarkPullEdits(b *testing.B, single bool) {
	input := os.Getenv("PACKFS_BENCH_FILE")
	if input == "" {
		b.Skip("set PACKFS_BENCH_FILE to the Codex TAR")
	}
	f, err := os.Open(input)
	must(b, err)
	defer f.Close()
	ar := tar.NewReader(f)
	var keys []string
	data := map[string][]byte{}
	for {
		hdr, err := ar.Next()
		if err == io.EOF {
			break
		}
		must(b, err)
		if !hdr.FileInfo().Mode().IsRegular() || hdr.Size < 80 || hdr.Size > 8192 {
			continue
		}
		content, err := io.ReadAll(ar)
		must(b, err)
		if !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
			continue
		}
		if !filepath.IsLocal(filepath.FromSlash(hdr.Name)) || data[hdr.Name] != nil {
			b.Fatal("invalid fixture path", hdr.Name)
		}
		keys = append(keys, hdr.Name)
		data[hdr.Name] = content
	}
	slices.Sort(keys)
	const total = 4096
	if len(keys) < total {
		b.Fatal("need at least 4096 files")
	}
	src := b.TempDir()
	paths := make([]string, total)
	put := func(key string) {
		p := filepath.Join(src, filepath.FromSlash(key))
		must(b, os.MkdirAll(filepath.Dir(p), 0755))
		must(b, os.WriteFile(p, data[key], 0644))
	}
	for i := range paths {
		paths[i] = keys[i*len(keys)/total]
		put(paths[i])
	}
	s := Server{DB: store.Disk(b.TempDir()), Token: packfs.Token(), Prefix: "bench", Cache: tree.NewCache(64 << 20)}
	var handler http.Handler = s
	var readerCache atomic.Pointer[tree.Cache]
	if single {
		s.DB = pacedPullStore{s.DB}
		readerCache.Store(s.Cache)
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			node := s
			node.Cache = readerCache.Load()
			node.ServeHTTP(w, r)
		})
	}
	h := httptest.NewServer(handler)
	defer h.Close()
	c, err := packfs.New(h.URL, s.Token, "/demo")
	must(b, err)
	ctx := b.Context()
	p, err := c.Sync(ctx, src, "/", packfs.Options{})
	must(b, err)
	base := p.Revision
	var all []string
	for i := range 20 {
		edits := make([]string, 128)
		for j := range edits {
			key := paths[(j*total/len(edits)+i*17)%total]
			edits[j] = key
			data[key] = fmt.Appendf(data[key], "\nedit %04d\n", i)
			put(key)
		}
		if single {
			all = append(all, edits...)
			continue
		}
		p, err = c.SyncChanges(ctx, src, "/", edits, packfs.Options{Base: p.Revision})
		must(b, err)
	}
	if single {
		p, err = c.SyncChanges(ctx, src, "/", all, packfs.Options{Base: base})
		must(b, err)
	}
	dest := filepath.Join(b.TempDir(), "out")
	cache := b.TempDir()
	pull := func(rev string) packfs.Plan {
		result, e := c.Sync(ctx, dest, "/", packfs.Options{Pull: true, Revision: rev, CacheDir: cache})
		must(b, e)
		return result
	}
	var sent int64
	for b.Loop() {
		b.StopTimer()
		if single {
			readerCache.Store(tree.NewCache(64 << 20))
		}
		pull(base)
		b.StartTimer()
		result := pull(p.Revision)
		if result.Added != 2560 {
			b.Fatalf("expected 2560 files, got %+v", result)
		}
		sent += result.Sent
	}
	b.ReportMetric(float64(sent)/float64(b.N), "sent/op")
	for _, k := range paths {
		got, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(k)))
		must(b, err)
		if !bytes.Equal(got, data[k]) {
			b.Fatal("wrong bytes", k)
		}
	}
}

type pacedPullStore struct{ store.Store }

func (s pacedPullStore) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if err := waitPullPace(ctx, 25*time.Millisecond); err != nil {
		return nil, "", err
	}
	r, tag, err := s.Store.Get(ctx, key, off, n)
	if err == nil && strings.Contains(key, "/uploads/") {
		r = &pacedPullBody{ReadCloser: r, ctx: ctx, start: time.Now()}
	}
	return r, tag, err
}

type pacedPullBody struct {
	io.ReadCloser
	ctx   context.Context
	start time.Time
	read  int64
}

func (r *pacedPullBody) Read(dst []byte) (int, error) {
	n, err := r.ReadCloser.Read(dst[:min(len(dst), 32<<10)])
	r.read += int64(n)
	deadline := r.start.Add(time.Duration(r.read) * time.Second / (4 << 20))
	if e := waitPullPace(r.ctx, time.Until(deadline)); e != nil {
		return 0, e
	}
	return n, err
}

func waitPullPace(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}
