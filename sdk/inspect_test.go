package packfs

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestInspectLimits(t *testing.T) {
	rev := Token()
	var calls atomic.Int32
	var reads atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/api/v2/sync/files":
			call := calls.Add(1)
			if q.Get("path") == "/src" {
				if call == 1 && q.Get("revision") != "" || call > 1 && q.Get("revision") != rev {
					t.Error("unbound revision")
				}
				name := fmt.Sprintf("/src/%03d", call)
				json.NewEncoder(w).Encode(Listing{Revision: rev, Next: name, Files: []File{{Path: name}}})
				return
			}
			if q.Get("path") == "/drift" {
				json.NewEncoder(w).Encode(Listing{Revision: Token()})
				return
			}
			files := make([]File, 65)
			for i := range files {
				files[i] = File{Path: fmt.Sprintf("/%02d", i), Size: 1, Digest: Hash([]byte("a"))}
			}
			json.NewEncoder(w).Encode(Listing{Revision: rev, Files: files})
		case "/api/v2/files/content":
			if q.Get("revision") != rev {
				t.Error("read an unpinned file")
			}
			reads.Add(1)
			w.Write([]byte("a"))
		default:
			t.Error("unexpected request", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer h.Close()
	c, e := New(h.URL, Token(), "/", WithAPIVersion("v2"))
	if e != nil {
		t.Fatal(e)
	}
	hits, e := c.Glob(t.Context(), "/src/**/*.go", "", 1)
	if e != nil || !hits.Truncated || calls.Load() != 16 {
		t.Fatal(e, hits, calls.Load())
	}
	if _, e = c.Glob(t.Context(), "/drift/**", rev, 1); !errors.Is(e, Invalid) {
		t.Fatal("accepted changed revision", e)
	}
	hits, e = c.Grep(t.Context(), "z", "/", "", 1)
	if e != nil || !hits.Truncated || reads.Load() != 64 {
		t.Fatal(e, hits, reads.Load())
	}
	hits, e = c.Grep(t.Context(), "a", "/", "", 1)
	if e != nil || len(hits.Matches) != 1 || !hits.Truncated || reads.Load() != 65 {
		t.Fatal(e, hits, reads.Load())
	}
	var b = textBuffer(make([]byte, 0, 1))
	if _, e = b.Write([]byte("ab")); !errors.Is(e, TooLarge) {
		t.Fatal(e)
	}
	for _, tc := range []struct {
		pat, file string
		match     bool
	}{
		{"**/a/**/b", "one/two/a/t/x/y/b", true},
		{"**/a/**/b", "one/two/a/b", true},
		{"*.go", "dir/foo.go", false},
		{"**/x?[ab]", "d/xa", false},
	} {
		if globMatches(strings.Split(tc.pat, "/"), strings.Split(tc.file, "/")) != tc.match {
			t.Error(tc)
		}
	}
}
