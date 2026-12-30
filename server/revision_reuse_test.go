package server

import (
	"archive/zip"
	"bytes"
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

// A normal edit shares unchanged payloads. A ZIP export leaves the root untouched.
func TestRevisionReusesObjectsAcrossNodes(t *testing.T) {
	ctx := t.Context()
	s := Server{Token: packfs.Token(), DB: store.Disk(t.TempDir()), Prefix: "data", Keep: 2}
	newNode := func() *packfs.Client {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, "/api/v2/") || strings.HasPrefix(r.URL.Path, "/api/v2/sync/") {
				t.Errorf("unexpected route %s", r.URL.Path)
			}
			s.ServeHTTP(w, r)
		}))
		t.Cleanup(server.Close)
		c, e := packfs.New(server.URL, s.Token, "/app")
		must(t, e)
		return c
	}
	writer, reader := newNode(), newNode()
	a, e := writer.Seed(ctx, map[string][]byte{"a": []byte("one"), "b": []byte("shared")})
	must(t, e)
	b, e := writer.WriteContent(ctx, "/a", a.ID, "edit", false, strings.NewReader("two"), 3)
	must(t, e)
	if b.Parent != a.ID || a.ID == b.ID {
		t.Fatal("wrong revision ancestry")
	}
	tr := s.Tree("/app")
	key := func(rev, path string) string {
		x, e := tr.Open(ctx, rev)
		must(t, e)
		f, e := x.Lookup(path)
		must(t, e)
		if len(f.Data) != 1 {
			t.Fatal("missing data reference")
		}
		return f.Data[0].Key
	}
	if key(a.ID, "/b") != key(b.ID, "/b") || key(a.ID, "/a") == key(b.ID, "/a") {
		t.Fatal("unexpected data reuse")
	}
	keys := func() []string {
		var out []string
		must(t, tr.DB.Walk(ctx, tr.Key(""), func(k string, _ time.Time) error {
			if strings.Contains(k, "/archives/") {
				t.Fatal("unexpected stored ZIP")
			}
			out = append(out, k)
			return nil
		}))
		slices.Sort(out)
		return out
	}
	before := keys()
	verify := func(ctx context.Context, rev, path, want string) {
		var out bytes.Buffer
		must(t, reader.Download(ctx, path, rev, &out))
		if out.String() != want {
			t.Fatal("wrong file", path)
		}
	}
	verify(ctx, a.ID, "/a", "one")
	verify(ctx, b.ID, "/a", "two")
	var exported bytes.Buffer
	must(t, writer.Download(ctx, "/", a.ID, &exported))
	if !slices.Equal(before, keys()) {
		t.Fatal("export wrote storage objects")
	}
	after, e := reader.History(ctx)
	must(t, e)
	if len(after) != 2 || after[0].ID != b.ID || after[1].ID != a.ID {
		t.Fatal("export changed history")
	}
	_, e = writer.WriteContent(ctx, "/a", b.ID, "next", false, strings.NewReader("three"), 5)
	must(t, e)
	_, e = reader.Stat(ctx, "/a", a.ID)
	status(t, e, 404)
	status(t, reader.Download(ctx, "/", a.ID, &exported), 404)
	z, e := zip.NewReader(bytes.NewReader(exported.Bytes()), int64(exported.Len()))
	must(t, e)
	body, e := fs.ReadFile(z, "a")
	must(t, e)
	if string(body) != "one" {
		t.Fatal("invalid exported content")
	}
	verify(ctx, b.ID, "/b", "shared")
	history, e := reader.History(ctx)
	must(t, e)
	if len(history) != 2 || history[1].ID != b.ID {
		t.Fatal("export must not extend working history")
	}
}
