package packfs

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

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

func TestPullReplacesSkippedDigest(t *testing.T) {
	data := []byte("new contents")
	file := File{Path: "/a", Size: int64(len(data)), Digest: Hash(data)}
	rev := Token()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/sync/files":
			json.NewEncoder(w).Encode(Listing{Revision: rev, Files: []File{file}})
		case "/api/v2/sync/changes":
			json.NewEncoder(w).Encode(Listing{Revision: rev})
		case "/api/v2/sync/downloads":
			w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	defer h.Close()
	c, err := New(h.URL, Token(), "/", WithAPIVersion("v2"))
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
