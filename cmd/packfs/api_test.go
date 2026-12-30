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
	"github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
)

func TestDefaultFileWorkflow(t *testing.T) {
	token := packfs.Token()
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
	t.Setenv("PACKFS_API_VERSION", "")
	t.Setenv("PACKFS_CACHE_DIR", t.TempDir())
	run := func(args ...string) []byte {
		t.Helper()
		cmd := command()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(args)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatalf("%s: %v", args[0], err)
		}
		return out.Bytes()
	}
	reject := func(args ...string) {
		t.Helper()
		cmd := command()
		cmd.SetArgs(args)
		if err := cmd.ExecuteContext(t.Context()); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	publish := func(args ...string) string {
		t.Helper()
		var v packfs.Revision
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
	checkUnchanged := func(args ...string) {
		t.Helper()
		var plan packfs.Plan
		if err := json.Unmarshal(run(args...), &plan); err != nil || plan.Sent != 0 || plan.Added != 0 || plan.Revision != first {
			t.Fatalf("repeated transfer %v: %+v, %v", args, plan, err)
		}
	}
	checkUnchanged("upload", local, "/src/file.txt")
	checkUnchanged("download", "/src/file.txt", local, "--overwrite")
	reject("touch", "/src/file.txt")
	save("after")
	var op packfs.RevisionOperation
	if err := json.Unmarshal(run("revision", "stage", local, "/src/file.txt"), &op); err != nil {
		t.Fatal(err)
	}
	batch, err := json.Marshal(packfs.RevisionRequest{Operations: []packfs.RevisionOperation{op, {Op: "mkdir", Path: "/src/new"}}})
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
	if got := string(run("cat", "/src/file.txt")); got != "before" {
		t.Fatalf("unexpected restored content %q", got)
	}
	dst := filepath.Join(t.TempDir(), "file.txt")
	reject("download", "/src/file.txt", dst, "--base", second)
	run("download", "/src/file.txt", dst)
	restored, err := os.ReadFile(dst)
	if err != nil || string(restored) != "before" {
		t.Fatal("incorrect restored bytes", err)
	}
	var listing packfs.Listing
	if err := json.Unmarshal(run("ls", "/src", "--revision", second), &listing); err != nil ||
		listing.Revision != second || len(listing.Files) != 2 || listing.Files[0].Digest != packfs.Hash([]byte("after")) ||
		listing.Files[1].Path != "/src/new" || !listing.Files[1].Directory {
		t.Fatal("incorrect pinned listing", err)
	}
	run("sync", filepath.Dir(local), "/work")
	copyDir := filepath.Join(t.TempDir(), "copy")
	run("download", "/work", copyDir)
	if got, err := os.ReadFile(filepath.Join(copyDir, "file.txt")); err != nil || string(got) != "after" {
		t.Fatal("sync checkout failed", err)
	}
	publish("touch", "/src/empty")
	publish("mv", "/src/empty", "/src/moved")
	publish("cp", "/src/moved", "/src/empty")
	publish("rm", "/src/moved")
	publish("clear", "/src")
	publish("rmdir", "/src")
	if legacy.Load() {
		t.Fatal("default file or sync workflow reached a legacy route")
	}
}

func TestCLIVersionSelection(t *testing.T) {
	token := packfs.Token()
	s := server.Server{DB: store.Disk(t.TempDir()), Token: token, Prefix: "versions"}
	t.Setenv("PACKFS_TOKEN", token)
	source := filepath.Join(t.TempDir(), "local")
	if err := os.WriteFile(source, []byte("content"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, env, route string
		args             []string
	}{
		{"default", "", "/api/v2/files/stat", []string{"stat", "/"}},
		{"env", "v1", "/api/v1/files/stat", []string{"stat", "/"}},
		{"override env", "v1", "/api/v2/files/stat", []string{"stat", "/", "--api-version", "v2"}},
		{"override invalid env", "invalid", "/api/v1/files/stat", []string{"--api-version=v1", "stat", "/"}},
		{"invalid env", "invalid", "", []string{"stat", "/"}},
		{"invalid option", "v1", "", []string{"--api-version=v3", "stat", "/"}},
		{"empty option", "", "", []string{"--api-version=", "stat", "/"}},
		{"legacy snapshots", "v1", "/api/v1/snapshots", []string{"snapshot", "list"}},
		{"no implicit downgrade", "", "", []string{"snapshot", "list"}},
		{"no implicit upgrade", "v1", "", []string{"revision", "stage", source, "/remote"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PACKFS_API_VERSION", tc.env)
			var calls atomic.Int32
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != tc.route {
					t.Errorf("request to %q, want %q", r.URL.Path, tc.route)
				}
				s.ServeHTTP(w, r)
			}))
			defer h.Close()
			t.Setenv("PACKFS_URL", h.URL)
			cmd := command()
			cmd.SetOut(new(bytes.Buffer))
			cmd.SetArgs(tc.args)
			err := cmd.ExecuteContext(t.Context())
			if tc.route == "" {
				if err == nil || calls.Load() != 0 {
					t.Fatalf("expected local error, got %v and %d requests", err, calls.Load())
				}
			} else if err != nil || calls.Load() != 1 {
				t.Fatalf("expected success, got %v and %d requests", err, calls.Load())
			}
		})
	}
}
