package server

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func TestContentSpillAndReuse(t *testing.T) {
	ctx := t.Context()
	tr, c, db, _ := measuredClient(t)
	rev := "0"
	for _, n := range []int{0, 4096, 65536, 65537, 200000} {
		data := bytes.Repeat([]byte("s"), n)
		db.payload.Store(0)
		for range 2 {
			next, err := tr.WriteContent(ctx, "/file", rev, packfs.Token(), false, bytes.NewReader(data))
			must(t, err)
			if next.ID == rev || next.Parent != rev {
				t.Fatal(next)
			}
			rev = next.ID
		}
		if db.payload.Load() != int64(n) {
			t.Fatal(n, db.payload.Load())
		}
		var got bytes.Buffer
		must(t, c.Download(ctx, "/file", rev, &got))
		if !bytes.Equal(data, got.Bytes()) {
			t.Fatal(n)
		}
	}
	db.reads.Store(0)
	hist, e := c.History(ctx)
	must(t, e)
	if db.reads.Load() != 1 || len(hist) != 10 {
		t.Fatal(db.reads.Load(), len(hist))
	}
}
func TestMixedCheckout(t *testing.T) {
	ctx := t.Context()
	_, c, _, _ := measuredClient(t)
	files := map[string][]byte{"a": []byte("packed")}
	for i := range 130 {
		files[fmt.Sprint("p", i)] = []byte("packed")
	}
	rev, e := c.Seed(ctx, files)
	must(t, e)
	direct := []byte("direct")
	rev, e = c.WriteContent(ctx, "/b", rev.ID, packfs.Token(), false, bytes.NewReader(direct), int64(len(direct)))
	must(t, e)
	_, e = c.Publish(ctx, rev.ID, packfs.Token(), packfs.RevisionRequest{Operations: []packfs.RevisionOperation{{Op: "create", Path: "/empty"}}})
	must(t, e)
	dst := t.TempDir()
	_, e = c.Sync(ctx, dst, "/", packfs.Options{Pull: true, Workers: 3})
	must(t, e)
	files["b"] = direct
	files["empty"] = nil
	for name, want := range files {
		data, e := os.ReadFile(filepath.Join(dst, name))
		must(t, e)
		if !bytes.Equal(data, want) {
			t.Fatal(name)
		}
	}
}

type downloadStore struct {
	store.Disk
	target store.SignedURL
	signed int
}

func (db *downloadStore) SignGet(context.Context, string) (store.SignedURL, error) {
	db.signed++
	return db.target, nil
}

func TestDirectorySelectionNegotiation(t *testing.T) {
	s := Server{DB: store.Disk(t.TempDir()), Token: packfs.Token(), Prefix: "selection"}
	tr := s.Tree("/project")
	rev, err := tr.WriteContent(t.Context(), "/file", "0", "", false, bytes.NewReader([]byte("a")))
	must(t, err)
	for _, tc := range []struct{ id, accept, media string }{
		{rev.ID, packfs.SelectionMediaType, packfs.SelectionMediaType},
		{"", packfs.SelectionMediaType, "application/zip"},
		{rev.ID, "", "application/zip"},
	} {
		for _, method := range []string{"GET", "HEAD"} {
			r := httptest.NewRequest(method, "/api/v2/files/content?path=/&revision="+tc.id, nil)
			r.Header.Set("Authorization", "Bearer "+s.Token)
			r.Header.Set("X-PackFS-Root", "/project")
			r.Header.Set("Accept", tc.accept)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != 200 || w.Header().Get("Content-Type") != tc.media || w.Header().Get("Vary") != "Accept" ||
				(w.Body.Len() == 0) != (method == "HEAD") {
				t.Fatalf("%s %v: status %d, headers %v, bytes %d", method, tc, w.Code, w.Header(), w.Body.Len())
			}
		}
	}
}

func TestContentSelectsTransport(t *testing.T) {
	db := &downloadStore{Disk: store.Disk(t.TempDir()), target: store.SignedURL{URL: "https://objects.invalid/large?test=1"}}
	s := Server{DB: db, Token: packfs.Token(), Prefix: "test"}
	tr := s.Tree("/project")
	data := bytes.Repeat([]byte("s"), packfs.SmallFile+1)
	first, e := tr.WriteContent(t.Context(), "/file", "0", "", false, bytes.NewReader(data))
	must(t, e)
	_, e = tr.WriteContent(t.Context(), "/file", first.ID, "", false, bytes.NewReader([]byte("now small")))
	must(t, e)
	get := func(query string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v2/files/content?path=/file"+query, nil)
		r.Header.Set("Authorization", "Bearer "+s.Token)
		r.Header.Set("X-PackFS-Root", "/project")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("got status %d, want %d", w.Code, status)
		}
		return w
	}
	pinned := "&revision=" + first.ID
	get(pinned+"&format=direct", http.StatusBadRequest)
	if get("", 200).Body.String() != "now small" || db.signed != 0 {
		t.Fatal("unexpected signing or stale contents")
	}
	w := get(pinned, http.StatusTemporaryRedirect)
	if w.Header().Get("Location") != db.target.URL || w.Header().Get("Cache-Control") != "private, no-store" || w.Body.Len() != 0 || db.signed != 1 {
		t.Fatal("invalid object redirect")
	}
	db.target.Headers = map[string]string{"x-provider": "required"}
	w = get(pinned, 200)
	if w.Header().Get("Location") != "" || !bytes.Equal(w.Body.Bytes(), data) {
		t.Fatal("expected server stream")
	}
}
