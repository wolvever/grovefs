package server

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unicode/utf8"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	g "github.com/wolvever/packfs/sdk"
)

// BenchmarkPullEdits uses the codex-small sample and 20 batches of 128
// named edits from compare_layerfs.py. Only the final pinned pull is timed.
func BenchmarkPullEdits(b *testing.B) {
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
	s := Server{DB: store.Disk(b.TempDir()), Token: g.Token(), Prefix: "bench", Cache: tree.NewCache(64 << 20)}
	h := httptest.NewServer(s)
	defer h.Close()
	c, err := g.New(h.URL, s.Token, "/demo")
	must(b, err)
	ctx := b.Context()
	p, err := c.Sync(ctx, src, "/", g.Options{})
	must(b, err)
	base := p.Revision
	for i := range 20 {
		edits := make([]string, 128)
		for j := range edits {
			key := paths[(j*total/len(edits)+i*17)%total]
			edits[j] = key
			data[key] = fmt.Appendf(data[key], "\nedit %04d\n", i)
			put(key)
		}
		p, err = c.SyncChanges(ctx, src, "/", edits, g.Options{Base: p.Revision})
		must(b, err)
	}
	dest := filepath.Join(b.TempDir(), "out")
	cache := b.TempDir()
	pull := func(rev string) g.Plan {
		result, e := c.Sync(ctx, dest, "/", g.Options{Pull: true, Revision: rev, CacheDir: cache})
		must(b, e)
		return result
	}
	var sent int64
	for b.Loop() {
		b.StopTimer()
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
