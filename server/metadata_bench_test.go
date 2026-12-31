package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

type measuredStore struct {
	store.Store
	reads, payload atomic.Int64
}

func (s *measuredStore) Get(ctx context.Context, k string, o, n int64) (io.ReadCloser, string, error) {
	s.reads.Add(1)
	return s.Store.Get(ctx, k, o, n)
}
func (s *measuredStore) Put(ctx context.Context, k string, r io.Reader, n int64, tag string) error {
	if strings.Contains(k, "/uploads/") {
		s.payload.Add(n)
	}
	return s.Store.Put(ctx, k, r, n, tag)
}

func measuredClient(t testing.TB) (*tree.Tree, *packfs.Client, *measuredStore, *atomic.Int64) {
	t.Helper()

	db := &measuredStore{Store: store.Disk(t.TempDir())}
	s := Server{DB: db, Token: packfs.Token(), Prefix: "test", Keep: 512, Cache: tree.NewCache(64 << 20)}
	var requests atomic.Int64
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); s.ServeHTTP(w, r) }))
	t.Cleanup(h.Close)
	c, e := packfs.New(h.URL, s.Token, "/files")
	must(t, e)
	return s.Tree("/files"), c, db, &requests
}

// Use real metadata pages without creating individual OS files.
func publishEmptyFiles(t testing.TB, tr *tree.Tree, n int) string {
	t.Helper()
	x, err := tr.Open(t.Context(), "")
	must(t, err)
	digest := packfs.Hash(nil)
	for i := range n {
		must(t, x.Set(tree.Entry{File: packfs.File{Path: fmt.Sprintf("/a/f%06d", i), Digest: digest}}))
	}
	rev, err := x.Commit("", "")
	must(t, err)
	return rev.ID
}

func BenchmarkDirectoryRemove(b *testing.B) {
	tr, _, db, _ := measuredClient(b)
	publishEmptyFiles(b, tr, 100000)
	b.Run("ClearRoot", func(b *testing.B) {
		// Clearing the root only drops references. Copy the transaction
		// to avoid decoding the same view before every timed call.
		base, err := tr.Open(b.Context(), "")
		must(b, err)
		db.reads.Store(0)
		var x tree.Tx
		for b.Loop() {
			x = *base
			if err := x.Remove("/", true, true); err != nil {
				b.Fatal(err)
			}
			if len(x.Pages) != 0 {
				b.Fatal("root still has pages")
			}
		}
		reads := db.reads.Load()
		if len(base.Pages) == 0 || reads != 0 {
			b.Fatal("clear must detach pages without reading them")
		}
		b.ReportMetric(float64(reads)/float64(b.N), "GET/op")
	})
	for _, mode := range []string{"RejectNonempty", "RemoveSubtree"} {
		b.Run(mode, func(b *testing.B) {
			var gets int64
			for b.Loop() {
				b.StopTimer()
				tr.Cache = tree.NewCache(64 << 20)
				x, err := tr.Open(b.Context(), "")
				must(b, err)
				db.reads.Store(0)
				b.StartTimer()
				switch mode {
				case "RejectNonempty":
					if err = x.Remove("/a", false, false); err != tree.Conflict {
						b.Fatal(err)
					}
				case "RemoveSubtree":
					must(b, x.Remove("/a", true, false))
				}
				gets += db.reads.Load()
			}
			b.ReportMetric(float64(gets)/float64(b.N), "GET/op")
		})
	}
}

func BenchmarkChangePages(b *testing.B) {
	tr, c, _, _ := measuredClient(b)
	ctx := b.Context()
	base, e := c.Mkdir(ctx, "/a", "0", "")
	must(b, e)
	next := publishEmptyFiles(b, tr, 10000)
	for _, limit := range []int{10000, 1000} {
		b.Run(fmt.Sprint(limit), func(b *testing.B) {
			for b.Loop() {
				n := 0
				cur := ""
				for {
					page, e := c.ChangesPage(ctx, "/", base.ID, next, cur, limit)
					must(b, e)
					n += len(page.Files)
					cur = page.Next
					if cur == "" {
						break
					}
				}
				if n != 10000 {
					b.Fatal(n)
				}
			}
		})
	}
}

func BenchmarkNamedDeletes(b *testing.B) {
	_, c, _, requests := measuredClient(b)
	files := map[string][]byte{}
	var names []string
	for i := range 250 {
		n := fmt.Sprintf("f%05d", i)
		files[n] = []byte("123")
		names = append(names, n)
	}
	ctx := b.Context()
	source, e := c.Seed(ctx, files)
	must(b, e)
	dst := b.TempDir()
	var total int64
	for b.Loop() {
		b.StopTimer()
		// Each delete adds a revision. Keep the source within the retention window.
		source, e = c.Apply(ctx, "copy", packfs.Operation{Path: "/", To: "/", Revision: source.ID, Overwrite: true})
		must(b, e)
		requests.Store(0)
		b.StartTimer()
		p, e := c.SyncChanges(ctx, dst, "/", names, packfs.Options{Base: source.ID, Delete: true})
		must(b, e)
		if p.Removed != len(names) {
			b.Fatal(p)
		}
		total += requests.Load()
	}
	b.ReportMetric(float64(total)/float64(b.N), "HTTP/op")
}

func BenchmarkSmallContent(b *testing.B) {
	for _, mode := range []string{"First", "Edit", "Identical", "History"} {
		b.Run(mode, func(b *testing.B) {
			tr, client, db, _ := measuredClient(b)
			ctx := b.Context()
			data := bytes.Repeat([]byte("x"), 4096)
			rev, e := tr.WriteContent(ctx, "/a", "0", "", false, bytes.NewReader(data))
			must(b, e)
			db.payload.Store(0)
			db.reads.Store(0)
			i := 0
			for b.Loop() {
				i++
				base := rev.ID
				if mode == "First" {
					tr.Root = fmt.Sprintf("root-%d", i)
					base = "0"
				}
				if mode == "History" {
					if _, e := client.History(ctx); e != nil {
						b.Fatal(e)
					}
					continue
				}
				if mode == "Edit" {
					data[0]++
				}
				rev, e = tr.WriteContent(ctx, "/a", base, "", false, bytes.NewReader(data))
				must(b, e)
			}
			b.ReportMetric(float64(db.payload.Load())/float64(b.N), "uploaded-B/op")
			b.ReportMetric(float64(db.reads.Load())/float64(b.N), "GET/op")
		})
	}
}

// A wrapped Store must read back the opaque head tag. Measure Disk
// separately so its native first-commit path is exercised too.
func BenchmarkFirstDisk(b *testing.B) {
	tr := tree.Tree{DB: store.Disk(b.TempDir()), Cache: tree.NewCache(64 << 20), Keep: 512}
	body := bytes.Repeat([]byte("x"), 4096)
	i := 0
	for b.Loop() {
		i++
		tr.Root = fmt.Sprintf("root-%d", i)
		_, err := tr.WriteContent(b.Context(), "/a", "0", "", false, bytes.NewReader(body))
		must(b, err)
	}
}

func BenchmarkMixedSelection(b *testing.B) {
	ctx := b.Context()
	s := Server{DB: store.Disk(b.TempDir()), Token: packfs.Token(), Prefix: "test", Keep: 64, Cache: tree.NewCache(64 << 20)}
	h := httptest.NewServer(s)
	defer h.Close()
	c, e := packfs.New(h.URL, s.Token, "/files")
	must(b, e)
	files := map[string][]byte{}
	names := []string{}
	for i := range 2560 {
		n := fmt.Sprintf("src/%06d.go", i)
		files[n] = []byte(strings.Repeat("test source", 80))
		names = append(names, "/"+n)
	}
	rev, e := c.Seed(ctx, files)
	must(b, e)
	direct := strings.Repeat("edit source", 80)
	r, e := c.WriteContent(ctx, names[0], rev.ID, packfs.Token(), false, strings.NewReader(direct), int64(len(direct)))
	must(b, e)
	payload := tree.JSON(packfs.Selection{Path: "/", Revision: r.ID, Paths: names})
	var n int
	for b.Loop() {
		req := httptest.NewRequest("POST", "/api/v2/files/content", bytes.NewReader(payload))
		req.Header.Set("Accept", packfs.SelectionMediaType)
		req.Header.Set("X-PackFS-Root", "/files")
		req.Header.Set("Authorization", "Bearer "+s.Token)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != 200 {
			b.Fatal(w.Code)
		}
		n = w.Body.Len()
	}
	b.ReportMetric(float64(n), "wire-B/op")
}
