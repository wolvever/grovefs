package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
)

func TestClearRejectsConcurrentEdit(t *testing.T) {

	ctx := t.Context()
	token := packfs.Token()
	s := server.Server{DB: store.Disk(t.TempDir()), Token: token, Prefix: "clear"}
	origin := httptest.NewServer(s)
	defer origin.Close()
	writer, err := packfs.New(origin.URL, token, "/")
	if err != nil {
		t.Fatal(err)
	}
	start, err := writer.Apply(ctx, "create", packfs.Operation{Path: "/dir", Directory: true})
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			if r.URL.Query().Get("baseRevision") != start.ID {
				t.Error("clear did not pin the checked revision")
			}
			if _, e := writer.Apply(ctx, "create", packfs.Operation{Path: "/dir/new"}); e != nil {
				t.Error(e)
			}
		}
		s.ServeHTTP(w, r)
	}))
	defer h.Close()
	t.Setenv("PACKFS_TOKEN", token)
	t.Setenv("PACKFS_URL", h.URL)
	cmd := command()
	cmd.SetArgs([]string{"clear", "/dir"})
	if err = cmd.ExecuteContext(ctx); err == nil {
		t.Fatal("cleared a directory after a concurrent edit")
	}
	if _, err := writer.Stat(ctx, "/dir/new", ""); err != nil {
		t.Fatal(err)
	}
}
