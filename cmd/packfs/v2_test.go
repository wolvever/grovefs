package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	g "github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
)

func TestCLIV2FileWorkflow(t *testing.T) {
	token := g.Token()
	s := server.Server{DB: store.Disk(t.TempDir()), Token: token, Prefix: "cli-v2"}
	var legacy atomic.Bool
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v2/") {
			legacy.Store(true)
		}
		s.ServeHTTP(w, r)
	}))
	defer h.Close()
	t.Setenv("PACKFS_TOKEN", token)
	t.Setenv("PACKFS_URL", h.URL)
	t.Setenv("PACKFS_CACHE_DIR", t.TempDir())
	run := func(args ...string) []byte {
		t.Helper()
		cmd := command()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(append([]string{"--api-version", "v2"}, args...))
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatalf("%s: %v", args[0], err)
		}
		return out.Bytes()
	}
	publish := func(args ...string) string {
		t.Helper()
		var v g.Revision
		if err := json.Unmarshal(run(args...), &v); err != nil || v.ID == "" {
			t.Fatal("expected committed revision", err)
		}
		return v.ID
	}
	publish("mkdir", "/src", "--base", "0")
	local := filepath.Join(t.TempDir(), "file.txt")
	save := func(s string) {
		t.Helper()
		if err := os.WriteFile(local, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save("before")
	first := publish("upload", local, "/src/file.txt")
	save("after")
	var op g.RevisionOperation
	if err := json.Unmarshal(run("revision", "stage", local, "/src/file.txt"), &op); err != nil {
		t.Fatal(err)
	}
	batch, err := json.Marshal(g.RevisionRequest{Operations: []g.RevisionOperation{op, {Op: "mkdir", Path: "/src/new"}}})
	if err != nil {
		t.Fatal(err)
	}
	request := filepath.Join(t.TempDir(), "revision.json")
	if err := os.WriteFile(request, batch, 0600); err != nil {
		t.Fatal(err)
	}
	apply := []string{"apply", request, "--base", first, "--client-token", "v2-replay"}
	second := publish(apply...)
	if replayed := publish(apply...); replayed != second {
		t.Fatal("retry published a different revision")
	}
	publish("restore", "/src", "--revision", first, "--base", second)
	dst := filepath.Join(t.TempDir(), "file.txt")
	run("download", "/src/file.txt", dst)
	restored, err := os.ReadFile(dst)
	if err != nil || string(restored) != "before" {
		t.Fatal("incorrect restored bytes", err)
	}
	var listing g.Listing
	if err := json.Unmarshal(run("ls", "/src", "--revision", second), &listing); err != nil ||
		listing.Revision != second || len(listing.Files) != 2 || listing.Files[0].Digest != g.Hash([]byte("after")) ||
		listing.Files[1].Path != "/src/new" || !listing.Files[1].Directory {
		t.Fatal("incorrect pinned listing", err)
	}
	if legacy.Load() {
		t.Fatal("v2 file workflow reached a legacy route")
	}
}
