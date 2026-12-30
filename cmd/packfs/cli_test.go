package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
)

func TestCLIPathExcludeAndSyncChange(t *testing.T) {
	token := packfs.Token()
	h := httptest.NewServer(server.Server{DB: store.Disk(t.TempDir()), Token: token, Prefix: "cli", Keep: 16})
	defer h.Close()
	t.Setenv("PACKFS_TOKEN", token)
	t.Setenv("PACKFS_URL", h.URL)

	for _, bad := range []string{"", ".", "..", "/leading", "trailing/", "a//b", "a/../b", "a/./b", `a\b`} {
		if _, err := buildExcludeFilter([]string{bad}); err == nil {
			t.Fatalf("expected invalid exclude pattern %q to fail", bad)
		}
	}

	src := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(src, "LICENSE"), []byte("root-license"), 0644))
	must(os.MkdirAll(filepath.Join(src, "vendor", "bubblewrap"), 0755))
	must(os.WriteFile(filepath.Join(src, "vendor", "bubblewrap", "LICENSE"), []byte("vendor-license"), 0644))
	must(os.WriteFile(filepath.Join(src, "vendor", "bubblewrap", "code.c"), []byte("int x;\n"), 0644))
	must(os.MkdirAll(filepath.Join(src, ".cache"), 0755))
	must(os.WriteFile(filepath.Join(src, ".cache", "skip.bin"), []byte("temp"), 0644))

	runPlan := func(root *cobra.Command, args ...string) packfs.Plan {
		t.Helper()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(args)
		must(root.ExecuteContext(t.Context()))
		var p packfs.Plan
		must(json.Unmarshal(out.Bytes(), &p))
		return p
	}

	// Reuse a single command() instance across download and sync to verify flag isolation.
	shared := command()
	first := runPlan(shared, "upload", src, "/repo", "--exclude", ".cache", "--exclude", "vendor/bubblewrap/LICENSE")

	client, err := packfs.New(h.URL, token, "/")
	must(err)
	if _, err = client.Stat(t.Context(), "/repo/LICENSE", first.Revision); err != nil {
		t.Fatalf("expected root LICENSE to be uploaded: %v", err)
	}
	if _, err = client.Stat(t.Context(), "/repo/vendor/bubblewrap/code.c", first.Revision); err != nil {
		t.Fatalf("expected vendor code.c to be uploaded: %v", err)
	}
	if _, err = client.Stat(t.Context(), "/repo/vendor/bubblewrap/LICENSE", first.Revision); err == nil {
		t.Fatal("expected relative-path excluded file vendor/bubblewrap/LICENSE to be skipped")
	}
	if _, err = client.Stat(t.Context(), "/repo/.cache/skip.bin", first.Revision); err == nil {
		t.Fatal("expected basename excluded directory .cache to be skipped")
	}

	// Run download with --revision on the shared command tree, then run sync --change (push).
	dlDir := filepath.Join(t.TempDir(), "dl")
	_ = runPlan(shared, "download", "/repo", dlDir, "--revision", first.Revision)

	must(os.WriteFile(filepath.Join(src, "LICENSE"), []byte("root-license-v2"), 0644))
	must(os.WriteFile(filepath.Join(src, "untouched.txt"), []byte("not-in-change-list"), 0644))

	// Clear persistent --base after setting it explicitly for sync --change.
	second := runPlan(command(), "sync", src, "/repo", "--base", first.Revision, "--change", "LICENSE", "--allow-disjoint")
	if second.Added != 1 || second.Revision == first.Revision {
		t.Fatalf("unexpected sync --change plan: %+v", second)
	}
	if _, err = client.Stat(t.Context(), "/repo/untouched.txt", second.Revision); err == nil {
		t.Fatal("sync --change uploaded file outside --change list")
	}
}

func TestWatchSyncSubdirectoryLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	token := packfs.Token()
	h := httptest.NewServer(server.Server{DB: store.Disk(t.TempDir()), Token: token, Prefix: "watchsub", Keep: 10})
	defer h.Close()
	c, err := packfs.New(h.URL, token, "/watch")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "root.txt"), []byte("v1"), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- watchSync(ctx, c, dir, "/", packfs.Options{Delete: true, CacheDir: t.TempDir()}) }()
	defer func() {
		cancel()
		<-done
	}()

	waitFor := func(check func(packfs.Listing) bool) {
		t.Helper()
		for {
			select {
			case <-ctx.Done():
				t.Fatal("timeout waiting for watch state")
			case e := <-done:
				done <- e
				t.Fatalf("watch stopped early: %v", e)
			case <-time.After(50 * time.Millisecond):
				l, e := c.Walk(ctx, "/", "")
				if e == nil && check(l) {
					return
				}
			}
		}
	}

	waitFor(func(l packfs.Listing) bool { return len(l.Files) == 1 && l.Files[0].Path == "/root.txt" })

	sub := filepath.Join(dir, "pkg", "nested")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "mod.go"), []byte("package nested\n"), 0644); err != nil {
		t.Fatal(err)
	}
	waitFor(func(l packfs.Listing) bool {
		for _, f := range l.Files {
			if f.Path == "/pkg/nested/mod.go" {
				return true
			}
		}
		return false
	})

	// On Windows a concurrent scan can briefly hold a directory open.
	deadline := time.Now().Add(time.Second)
	for {
		err := os.RemoveAll(filepath.Join(dir, "pkg"))
		if err == nil {
			break
		}
		if !watchSharingViolation(err) || time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitFor(func(l packfs.Listing) bool { return len(l.Files) == 1 && l.Files[0].Path == "/root.txt" })
}

func TestRetryWatchScan(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "pkg")
	if !retryWatchScan(root, &os.PathError{Path: child, Err: os.ErrNotExist}) {
		t.Fatal("expected a retry for a missing child")
	}
	for _, err := range []error{
		os.ErrNotExist,
		&os.PathError{Path: root, Err: os.ErrNotExist},
		&os.PathError{Path: root + "-other", Err: os.ErrNotExist},
		&os.PathError{Path: child, Err: os.ErrPermission},
	} {
		if retryWatchScan(root, err) {
			t.Errorf("unexpected retry for %v", err)
		}
	}
}
