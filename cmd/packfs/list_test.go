package main

import (
	"bytes"
	"encoding/json"
	"github.com/wolvever/packfs/sdk"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestListStreamsPinnedPages(t *testing.T) {
	t.Setenv("PACKFS_API_VERSION", "")
	revision := packfs.Token()
	for _, mode := range []string{"ok", "empty", "drift", "stuck", "missing", "malformed", "reordered"} {
		t.Run(mode, func(t *testing.T) {
			var out bytes.Buffer
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.URL.Path != "/api/v2/files" || q.Get("path") != "/" || q.Get("limit") != "10000" || q.Get("recursive") != "true" {
					t.Error("query", q)
				}
				p := packfs.Listing{Revision: revision, Files: []packfs.File{}}
				if q.Get("cursor") == "" {
					if mode != "empty" {
						p.Files = []packfs.File{{Path: "/a"}}
						p.Next = "opaque-token"
					}
				} else {
					if q.Get("revision") != revision || q.Get("cursor") != "opaque-token" {
						t.Error("unpinned page")
					}
					p.Files = []packfs.File{{Path: "/b"}}
					switch mode {
					case "drift":
						p.Revision = packfs.Token()
					case "stuck":
						p.Next = "opaque-token"
					case "malformed":
						w.Write([]byte(`{"revision":"` + revision + `","files":[42]}`))
						return
					case "reordered":
						p.Files[0].Path = "/a"
					case "missing":
						p.Files = nil
					}
				}
				json.NewEncoder(w).Encode(p)
			}))
			defer h.Close()
			t.Setenv("PACKFS_TOKEN", packfs.Token())
			t.Setenv("PACKFS_URL", h.URL)
			c := command()
			c.SetOut(&out)
			c.SetArgs([]string{"ls", "/"})
			err := c.ExecuteContext(t.Context())
			if mode == "ok" || mode == "empty" {
				var result packfs.Listing
				if err != nil || json.Unmarshal(out.Bytes(), &result) != nil || result.Revision != revision || result.Files == nil ||
					(mode == "empty" && len(result.Files) != 0) ||
					(mode == "ok" && (len(result.Files) != 2 || result.Files[0].Path != "/a" || result.Files[1].Path != "/b")) {
					t.Fatal(err, out.String())
				}
			} else if err == nil || json.Valid(out.Bytes()) {
				t.Fatal("invalid response reported as complete", err)
			}
		})
	}
}
