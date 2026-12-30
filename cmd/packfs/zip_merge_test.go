package main

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
)

func mergeArchive(t *testing.T, n int) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	entry, err := z.CreateHeader(&zip.FileHeader{Name: "added", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write(bytes.Repeat([]byte("x"), n)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestZIPMergeTransferBoundary(t *testing.T) {
	ctx := t.Context()
	s := server.Server{DB: store.Disk(t.TempDir()), Token: packfs.Token(), Prefix: "merge"}
	var requests, patches, stages atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method == "PATCH" && r.URL.Path == "/api/v2/files/content" {
			patches.Add(1)
		}
		if r.Method == "POST" && r.URL.Path == "/api/v2/uploads" {
			stages.Add(1)
		}
		s.ServeHTTP(w, r)
	}))
	defer h.Close()
	c, err := packfs.New(h.URL, s.Token, "/")
	if err != nil {
		t.Fatal(err)
	}
	seed, err := s.Tree("/").WriteContent(ctx, "/src/kept", "0", "seed", false, bytes.NewReader(nil))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "source.zip")
	capacity := packfs.SmallFile - len(mergeArchive(t, 0))
	for _, size := range []int{capacity, capacity + 1} {
		if err := os.WriteFile(file, mergeArchive(t, size), 0600); err != nil {
			t.Fatal(err)
		}
		requests.Store(0)
		result, err := uploadZIP(ctx, c, file, "/src", packfs.Options{Base: seed.ID})
		if err != nil {
			t.Fatal(err)
		}
		seed = result.(packfs.Revision)
		if size == capacity && (requests.Load() != 1 || patches.Load() != 1 || stages.Load() != 0) {
			t.Fatal("a small ZIP with a known base needs one PATCH")
		}
		if size > capacity && (patches.Load() != 1 || stages.Load() != 1) {
			t.Fatal("the larger ZIP must use a staged upload")
		}
		entry, err := c.Stat(ctx, "/src/added", seed.ID)
		if err != nil || entry.Size != int64(size) {
			t.Fatal("missing or stale merged file", err)
		}
		if _, err := c.Stat(ctx, "/src/kept", seed.ID); err != nil {
			t.Fatal("merge removed another file", err)
		}
	}
}

func TestZIPMergeContract(t *testing.T) {
	s := server.Server{DB: store.Disk(t.TempDir()), Token: packfs.Token(), Prefix: "merge"}
	const media = "application/zip"
	write := func(method, query, token, contentType string, body io.Reader, status int) string {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, "/api/v2/files/content?path=/src&baseRevision=0"+query, body)
		req.Header.Set("X-PackFS-Root", "/")
		req.Header.Set("Authorization", "Bearer "+s.Token)
		req.Header.Set("Idempotency-Key", token)
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s got %d, want %d: %s", method, rec.Code, status, rec.Body)
		}
		return rec.Header().Get("X-PackFS-Revision")
	}
	data := mergeArchive(t, 7)
	write("DELETE", "", "a", media, nil, 405)
	write("PATCH", "", "a", "application/octet-stream", bytes.NewReader(data), 400)
	write("PATCH", "&mode=merge", "a", media, bytes.NewReader(data), 400)
	write("PUT", "&mode=merge", "a", media, bytes.NewReader(data), 400)
	write("PATCH", "", "a", media, bytes.NewReader([]byte("invalid")), 400)
	large := make([]byte, packfs.SmallFile+1)
	write("PATCH", "", "a", media, bytes.NewReader(large), 413)
	write("PATCH", "", "a", media, io.LimitReader(bytes.NewReader(large), int64(len(large))), 413)
	id := write("PATCH", "", "a", media, bytes.NewReader(data), 200)
	if got := write("PATCH", "", "a", media, bytes.NewReader(data), 200); got != id || id == "" {
		t.Fatal("replay did not return the committed revision")
	}
	write("PATCH", "", "a", media, bytes.NewReader(mergeArchive(t, 8)), 409)
	write("PUT", "", "a", media, bytes.NewReader(data), 409)
	write("PATCH", "", "new-key", media, bytes.NewReader(data), 409)
	history, err := s.Tree("/").History(t.Context())
	if err != nil || len(history) != 1 || history[0].ID != id {
		t.Fatal("invalid or repeated writes changed history", err)
	}
}

func TestSmallZIPRetryAfterCommit(t *testing.T) {
	for _, method := range []string{"PATCH", "PUT"} {
		t.Run(method, func(t *testing.T) {
			s := server.Server{DB: store.Disk(t.TempDir()), Token: packfs.Token(), Prefix: "retry"}
			var calls atomic.Int32
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != method || r.URL.Query().Get("baseRevision") != "0" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				if calls.Add(1) == 1 {
					rec := httptest.NewRecorder()
					s.ServeHTTP(rec, r)
					if rec.Code != http.StatusOK {
						t.Errorf("initial write failed: %d", rec.Code)
					}
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				s.ServeHTTP(w, r)
			}))
			defer h.Close()
			c, err := packfs.New(h.URL, s.Token, "/")
			if err != nil {
				t.Fatal(err)
			}
			name := filepath.Join(t.TempDir(), "changes.zip")
			if err := os.WriteFile(name, mergeArchive(t, 3), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := uploadZIP(t.Context(), c, name, "/src", packfs.Options{Base: "0", Overwrite: method == "PUT"}); err != nil {
				t.Fatal(err)
			}
			history, err := s.Tree("/").History(t.Context())
			if err != nil || calls.Load() != 2 || len(history) != 1 {
				t.Fatalf("calls=%d revisions=%d err=%v", calls.Load(), len(history), err)
			}
		})
	}
}

func TestZIPMergeNeverFallsBackToReplace(t *testing.T) {
	var calls atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "PATCH" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer h.Close()
	c, err := packfs.New(h.URL, packfs.Token(), "/")
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "changes.zip")
	if err := os.WriteFile(name, mergeArchive(t, 3), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := uploadZIP(t.Context(), c, name, "/src", packfs.Options{Base: "0"}); err == nil || calls.Load() != 1 {
		t.Fatal("unsupported PATCH must stop the merge", err)
	}
}
