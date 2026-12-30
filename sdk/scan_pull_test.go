package packfs

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestPullProtectsFileCreatedDuringDownload(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "a")
	rev := Token()
	file := File{Path: "/a", Size: 3, Digest: Hash([]byte("new"))}
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/files":
			json.NewEncoder(w).Encode(Listing{Revision: rev, Files: []File{file}})
		case "/api/v2/files/content":
			if err := os.WriteFile(dst, []byte("local"), 0600); err != nil {
				t.Error(err)
			}
			w.Write([]byte("new"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer h.Close()
	c, err := New(h.URL, Token(), "/")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Sync(t.Context(), dir, "/", Options{Pull: true, NoClobber: true}); !os.IsExist(err) {
		t.Fatalf("expected destination conflict, got %v", err)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "local" {
		t.Fatalf("lost local file: %q, %v", got, err)
	}
}

func TestPullScanSizeMismatch(t *testing.T) {
	dir := t.TempDir()
	files := map[string][]byte{
		"/changed": []byte("old"),
		"/equal":   []byte("abc"),
		"/local":   []byte("local"),
		"/large":   make([]byte, SmallFile+1),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name[1:]), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	targets := map[string]File{
		"/changed": {Path: "/changed", Size: 0},
		"/equal":   {Path: "/equal", Size: 3, Digest: Hash([]byte("def"))},
		"/large":   {Path: "/large", Size: SmallFile + 2},
	}
	for _, verify := range []bool{false, true} {
		got, _, err := inspect(t.Context(), dir, "/", Options{Pull: true, Verify: verify, pullTargets: targets})
		if err != nil {
			t.Fatal(err)
		}
		for name, data := range files {
			want := Hash(data)
			if name == "/changed" && !verify {
				want = ""
			}
			if v := got[name]; v == nil || v.Size != int64(len(data)) || v.Digest != want {
				t.Errorf("verify=%t: wrong size or digest for %s", verify, name)
			}
		}
	}
}

func TestPullRejectsIncompleteInventoryBeforeDelete(t *testing.T) {
	base, rev := Token(), Token()
	for _, tc := range []struct {
		name, response string
		warm           bool
	}{
		{"missing files", `{"revision":"` + rev + `"}`, false},
		{"null files", `{"revision":"` + rev + `","files":null}`, false},
		{"partial changes", `{"revision":"` + rev + `","files":[],"removed":["/a"],"cursor":"next"}`, true},
		{"wrong revision", `{"revision":"` + Token() + `","files":[],"removed":["/a"]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("revision") != rev || tc.warm != (r.URL.Path == "/api/v2/revisions/changes") {
					t.Errorf("unexpected inventory request: %s", r.URL)
				}
				w.Write([]byte(tc.response))
			}))
			defer h.Close()
			c, err := New(h.URL, Token(), "/")
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			file := filepath.Join(dir, "a")
			if err := os.WriteFile(file, []byte("local"), 0600); err != nil {
				t.Fatal(err)
			}
			o := Options{Pull: true, Delete: true, Revision: rev, CacheDir: t.TempDir()}
			if tc.warm {
				c.remember(dir, "/", o, nil, Listing{Revision: base, Files: []File{{Path: "/a", Digest: Hash(nil)}}})
			}
			if _, err := c.Sync(t.Context(), dir, "/", o); err == nil {
				t.Error("accepted incomplete inventory")
			}
			if got, err := os.ReadFile(file); err != nil || string(got) != "local" {
				t.Fatalf("lost local edit: %q, %v", got, err)
			}
		})
	}
}

func TestPullEmptyRoot(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"revision":"0","files":[]}`))
	}))
	defer h.Close()
	c, err := New(h.URL, Token(), "/")
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "checkout")
	if _, err := c.Sync(t.Context(), dst, "/", Options{Pull: true, NoClobber: true}); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dst); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
	file := filepath.Join(dst, "a")
	if err := os.WriteFile(file, []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Sync(t.Context(), dst, "/", Options{Pull: true, Delete: true}); err == nil {
		t.Error("accepted delete against an uninitialized root")
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "local" {
		t.Fatalf("lost local edit: %q, %v", got, err)
	}
}

func TestPullReplacesSkippedDigest(t *testing.T) {
	data := []byte("new contents")
	file := File{Path: "/a", Size: int64(len(data)), Digest: Hash(data)}
	rev := Token()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/files":
			json.NewEncoder(w).Encode(Listing{Revision: rev, Files: []File{file}})
		case "/api/v2/revisions/changes":
			json.NewEncoder(w).Encode(Listing{Revision: rev})
		case "/api/v2/files/content":
			w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	defer h.Close()
	c, err := New(h.URL, Token(), "/")
	if err != nil {
		t.Fatal(err)
	}
	for _, cache := range []string{"", t.TempDir()} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "a"), []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, added := range []int{1, 0} {
			plan, err := c.Sync(t.Context(), dir, "/", Options{Pull: true, CacheDir: cache})
			if err != nil || plan.Added != added {
				t.Fatal(plan, err)
			}
			if cache != "" {
				var index diskIndex
				if !readLocal(c.localKey(cache, dir, "/"), &index) || index.Local[file.Path].Digest != file.Digest {
					t.Fatal("missing verified digest after pull")
				}
			}
		}
	}
}
