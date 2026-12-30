package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
)

func TestInspectCommands(t *testing.T) {
	ctx := t.Context()
	token := packfs.Token()
	h := httptest.NewServer(server.Server{Token: token, DB: store.Disk(t.TempDir()), Prefix: "inspect"})
	defer h.Close()
	t.Setenv("PACKFS_TOKEN", token)
	t.Setenv("PACKFS_URL", h.URL)
	client, e := packfs.New(h.URL, token, "/")
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	check(e)
	dir := t.TempDir()
	check(os.Mkdir(filepath.Join(dir, "nested"), 0700))
	write := func(name, text string) { check(os.WriteFile(filepath.Join(dir, name), []byte(text), 0600)) }
	write("a.go", "one\r\nhello 猫\r\nhello world")
	write("nested/b.go", "Hello")
	write("binary", "hello\x00")
	write("large", string(bytes.Repeat([]byte("a"), packfs.SmallFile+1)))
	first, e := client.Sync(ctx, dir, "/src", packfs.Options{})
	check(e)
	write("a.go", "later")
	later, e := client.Sync(ctx, dir, "/src", packfs.Options{})
	check(e)
	_, e = client.Apply(ctx, "delete", packfs.Operation{Path: "/src/a.go", Base: later.Revision})
	check(e)
	exec := func(args ...string) (string, error) {
		var out bytes.Buffer
		cmd := command()
		cmd.SetArgs(args)
		cmd.SetOut(&out)
		e := cmd.ExecuteContext(ctx)
		return out.String(), e
	}
	read := func(args ...string) string { t.Helper(); out, e := exec(args...); check(e); return out }
	var glob packfs.SearchResult
	check(json.Unmarshal([]byte(read("glob", "/src/**/*.go", "--revision", first.Revision)), &glob))
	if len(glob.Matches) != 2 || glob.Matches[0].Path != "/src/a.go" || glob.Matches[1].Path != "/src/nested/b.go" || glob.Revision != first.Revision {
		t.Fatal(glob)
	}
	var grep packfs.SearchResult
	check(json.Unmarshal([]byte(read("grep", "hello", "/src", "--revision", first.Revision)), &grep))
	if len(grep.Matches) != 2 || grep.Matches[0].Line != 2 || grep.Matches[0].Text != "hello 猫" || grep.Skipped != 2 || grep.Truncated {
		t.Fatal(grep)
	}
	if read("cat", "/src/a.go", "--lines", "2:3", "--revision", first.Revision) != "hello 猫\r\nhello world" || read("cat", "/src/binary") != "hello\x00" {
		t.Fatal("cat changed bytes")
	}
	if _, e := exec("cat", "/src/binary", "--lines", "1:2"); !errors.Is(e, packfs.ErrBinary) {
		t.Fatal("binary accepted", e)
	}
	if _, e := exec("cat", "/src/a.go", "--lines", "0:1"); e == nil {
		t.Fatal("invalid range")
	}
	var history packfs.FileChanges
	check(json.Unmarshal([]byte(read("history", "/src/a.go")), &history))
	if len(history.Changes) != 3 || history.Truncated || history.Changes[0].Action != "deleted" || history.Changes[1].Action != "modified" || history.Changes[2].Action != "created" {
		t.Fatal(history)
	}
	prior, e := client.FileHistory(ctx, "/src/a.go", later.Revision, 1)
	check(e)
	if len(prior.Changes) != 1 || prior.Changes[0].ID != later.Revision || !prior.Truncated {
		t.Fatal(prior)
	}
}
