package packfs

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCASCheckoutCacheAndPrune(t *testing.T) {
	revA := Token()
	revB := Token()
	filesA := map[string][]byte{}
	filesB := map[string][]byte{}
	for i := range 20 {
		name := fmt.Sprintf("/f%02d.txt", i)
		data := bytes.Repeat([]byte{byte('a' + i%20)}, 64)
		filesA[name] = data
		if i == 0 {
			filesB[name] = bytes.Repeat([]byte("Z"), 64)
		} else {
			filesB[name] = data
		}
	}
	makeListing := func(rev string, m map[string][]byte) Listing {
		l := Listing{Revision: rev}
		for k, v := range m {
			l.Files = append(l.Files, File{Path: k, Size: int64(len(v)), Digest: Hash(v)})
		}
		return l
	}
	makeZip := func(m map[string][]byte, paths []string) []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		if len(paths) == 0 {
			for k := range m {
				paths = append(paths, k)
			}
		}
		for _, k := range paths {
			w, _ := zw.Create(k[1:])
			w.Write(m[k])
		}
		zw.Close()
		return buf.Bytes()
	}

	var downloadBytes atomic.Int64
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rev := r.URL.Query().Get("revision")
		m := filesA
		if rev == revB {
			m = filesB
		}
		if r.URL.Path == "/api/v2/sync/files" {
			json.NewEncoder(w).Encode(makeListing(rev, m))
			return
		}
		if r.URL.Path == "/api/v2/sync/downloads" && r.Method == "GET" {
			if r.URL.Query().Get("format") == "zip" {
				z := makeZip(m, nil)
				downloadBytes.Add(int64(len(z)))
				w.Write(z)
				return
			}
			p := r.URL.Query().Get("path")
			b := m[p]
			downloadBytes.Add(int64(len(b)))
			w.Write(b)
			return
		}
		if r.URL.Path == "/api/v2/sync/downloads" && r.Method == "POST" {
			var sel Selection
			json.NewDecoder(r.Body).Decode(&sel)
			if sel.Revision == revB {
				m = filesB
			} else {
				m = filesA
			}
			z := makeZip(m, sel.Paths)
			downloadBytes.Add(int64(len(z)))
			w.Write(z)
			return
		}
		w.WriteHeader(404)
	}))
	defer h.Close()

	c, err := New(h.URL, Token(), "/", WithAPIVersion("v2"))
	if err != nil {
		t.Fatal(err)
	}
	cacheDir := t.TempDir()
	dirA := filepath.Join(t.TempDir(), "a")
	planA, err := c.Sync(context.Background(), dirA, "/", Options{
		Pull:     true,
		Revision: revA,
		CacheDir: cacheDir,
		CASCache: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if planA.Reused != 0 || planA.Sent == 0 {
		t.Fatalf("unexpected planA: %+v", planA)
	}

	// Mutating checked-out file must not corrupt the CAS entry.
	orig0 := filesA["/f01.txt"]
	if err := os.WriteFile(filepath.Join(dirA, "f01.txt"), []byte("corrupted"), 0644); err != nil {
		t.Fatal(err)
	}

	downloadBytes.Store(0)
	dirB := filepath.Join(t.TempDir(), "b")
	planB, err := c.Sync(context.Background(), dirB, "/", Options{
		Pull:     true,
		Revision: revB,
		CacheDir: cacheDir,
		CASCache: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if planB.Reused != 19 {
		t.Fatalf("expected 19 CAS hits, got %d (plan=%+v)", planB.Reused, planB)
	}
	if downloadBytes.Load() != 64 {
		t.Fatalf("expected only 1 file (64 B) downloaded, got %d B", downloadBytes.Load())
	}
	got1, err := os.ReadFile(filepath.Join(dirB, "f01.txt"))
	if err != nil || !bytes.Equal(got1, orig0) {
		t.Fatalf("CAS entry mutated or unreadable: %v", err)
	}
	got0, err := os.ReadFile(filepath.Join(dirB, "f00.txt"))
	if err != nil || !bytes.Equal(got0, filesB["/f00.txt"]) {
		t.Fatalf("edited file mismatch: %v", err)
	}

	// A bad cache object must not hide a previous file at the destination.
	stale := casPath(cacheDir, Hash(orig0))
	if err := os.Remove(stale); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, bytes.Repeat([]byte{'X'}, len(orig0)), 0600); err != nil {
		t.Fatal(err)
	}
	downloadBytes.Store(0)
	plan, err := c.Sync(t.Context(), dirA, "/", Options{
		Pull: true, Revision: revA, CacheDir: cacheDir, CASCache: true, Verify: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dirA, "f01.txt"))
	if err != nil || !bytes.Equal(got, orig0) || plan.Reused != 0 || downloadBytes.Load() != 64 {
		t.Fatalf("bad cache fallback: %v %+v", err, plan)
	}

	// Verify CAS pruning enforces CASMaxBytes.
	casPrune(cacheDir, 256)
	var remaining int64
	_ = filepath.WalkDir(filepath.Join(cacheDir, "cas"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || len(d.Name()) != 64 {
			return nil
		}
		info, _ := d.Info()
		remaining += info.Size()
		return nil
	})
	if remaining > 256 {
		t.Fatalf("expected CAS pruned <= 256 B, got %d", remaining)
	}
	if strings.Contains(planB.Revision, "error") {
		t.Fatal(planB.Revision)
	}
}
