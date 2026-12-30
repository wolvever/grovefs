package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
)

func TestLegacyApplyBatch(t *testing.T) {
	t.Setenv("PACKFS_API_VERSION", "v1")
	token := packfs.Token()
	h := httptest.NewServer(server.Server{DB: store.Disk(t.TempDir()), Token: token, Prefix: "batch"})
	defer h.Close()
	t.Setenv("PACKFS_TOKEN", token)
	t.Setenv("PACKFS_URL", h.URL)
	ctx := t.Context()
	c, err := packfs.New(h.URL, token, "/")
	if err != nil {
		t.Fatal(err)
	}
	submit := func(input string, args ...string) (packfs.Revision, error) {
		root := command()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(append([]string{"apply"}, args...))
		root.SetIn(strings.NewReader(input))
		var rev packfs.Revision
		if err := root.ExecuteContext(ctx); err != nil {
			return rev, err
		}
		return rev, json.Unmarshal(out.Bytes(), &rev)
	}
	file := filepath.Join(t.TempDir(), "request.json")
	if err = os.WriteFile(file, []byte(`{"base":"0","changes":[{"op":"write","path":"/old","content":"old"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := submit("", file)
	if err != nil {
		t.Fatal(err)
	}
	input := `{"changes":[{"op":"mkdir","path":"/dir"},{"op":"write","path":"/dir/new","content":"新"},{"op":"remove","path":"/old"}]}`
	args := []string{"-", "--client-token", "edit-1", "--base", first.ID}
	next, err := submit(input, args...)
	if err != nil || next.Parent != first.ID {
		t.Fatal(next, err)
	}
	if again, err := submit(input, args...); err != nil || again.ID != next.ID {
		t.Fatal(again, err)
	}
	check := func(path, rev, data string) {
		t.Helper()
		var out bytes.Buffer
		if err := c.Download(ctx, path, rev, false, &out); err != nil || out.String() != data {
			t.Fatal(path, rev, err)
		}
	}
	check("/old", first.ID, "old")
	check("/dir/new", next.ID, "新")
	if _, e := c.Stat(ctx, "/old", next.ID); e == nil {
		t.Fatal("file survived")
	}
	if _, e := submit(input, "-", "--base", first.ID); e == nil {
		t.Fatal("stale base")
	}
	for _, bad := range []string{
		`"empty"`, `{}`, input + input,
		`{"base":"0","changes":[{"op":"mkdir","path":"/collision"}]}`,
		`{"changes":[{"op":"remove","path":"/dir"},{"op":"mkdir","path":"/other"}]}`,
		`{"changes":[{"op":"mkdir","path":"/new"},{"op":"write","path":"/dir","content":"bad"}]}`,
		`{"changes":[{"op":"write","path":"/bad"}]}`,
		`{"changes":[{"op":"remove","path":"/"}]}`,
		`{"changes":[{"op":"write","path":"/same","content":""},{"op":"mkdir","path":"/same"}]}`,
		`{"changes":[{"op":"write","path":"/file","content":"data"},{"op":"mkdir","path":"/file/sub"}]}`,
		`{"changes":[{"op":"write","path":"/bad","content":"ok","ignored":true}]}`,
	} {
		if _, e := submit(bad, "-", "--base", next.ID); e == nil {
			t.Fatal("accepted", bad)
		}
	}
	if h, e := c.History(ctx); e != nil || len(h) != 2 || h[0].ID != next.ID {
		t.Fatal(h, e)
	}
	check("/dir/new", next.ID, "新")
	empty := ""
	dir, err := c.ApplyBatch(ctx, packfs.Batch{Base: next.ID, Changes: []packfs.Edit{{Op: "mkdir", Path: "/folder"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ApplyBatch(ctx, packfs.Batch{Base: dir.ID, Changes: []packfs.Edit{{Op: "write", Path: "/empty", Content: &empty}}}); err != nil {
		t.Fatal(err)
	}
	huge := strings.Repeat("x", packfs.SmallFile+1)
	if _, err := c.ApplyBatch(ctx, packfs.Batch{Base: dir.ID, Changes: []packfs.Edit{{Op: "write", Path: "/huge", Content: &huge}}}); !errors.Is(err, packfs.TooLarge) {
		t.Fatal(err)
	}
	full := strings.Repeat("x", packfs.SmallFile)
	large := packfs.Batch{Base: dir.ID}
	for _, name := range []string{"/a", "/b", "/c", "/d", "/e"} {
		large.Changes = append(large.Changes, packfs.Edit{Op: "write", Path: name, Content: &full})
	}
	if _, err = c.ApplyBatch(ctx, large); !errors.Is(err, packfs.TooLarge) {
		t.Fatal(err)
	}
}

func TestClearRejectsConcurrentEdit(t *testing.T) {
	t.Setenv("PACKFS_API_VERSION", "")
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
