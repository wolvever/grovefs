package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
)

func TestSyncDisjointChanges(t *testing.T) {
	token := packfs.Token()
	h := httptest.NewServer(server.Server{DB: store.Disk(t.TempDir()), Token: token, Prefix: "cmdsync"})
	defer h.Close()
	t.Setenv("PACKFS_TOKEN", token)
	t.Setenv("PACKFS_URL", h.URL)
	t.Setenv("PACKFS_CACHE_DIR", t.TempDir())
	dir := t.TempDir()
	for _, file := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(file), 0600); err != nil {
			t.Fatal(err)
		}
	}
	upload := func(args ...string) packfs.Plan {
		t.Helper()
		cmd := command()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(append([]string{"sync", dir, "/"}, args...))
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		var p packfs.Plan
		if err := json.Unmarshal(out.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	one := upload("--change", "a", "--base", "0")
	if one.Added != 1 {
		t.Fatal(one)
	}
	two := upload("--base", one.Revision)
	if two.Added != 1 || one.Revision == two.Revision {
		t.Fatal(two)
	}
	for _, name := range []string{"a", "c"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("changed"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	three := upload("--base", one.Revision, "--change", "a", "--change", "c", "--allow-disjoint", "--reuse-files")
	if three.Reused != 1 || three.Added != 2 || three.Revision == two.Revision {
		t.Fatal(three)
	}
}
