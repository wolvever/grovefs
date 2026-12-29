package packfs

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/wolvever/packfs/internal/testfs"
)

func TestSafeSymlinkValidation(t *testing.T) {
	good := [][3]string{
		{"/", "/codex-rs/vendor/bubblewrap/LICENSE", "COPYING"},
		{"/", "/node_modules/.bin/tsc", "../typescript/bin/tsc"},
		{"/", "/a/b/c/link", "../../d/file.txt"},
		{"/app", "/app/sub/link", "../README.md"},
		{"/", "/dir/link", "./sub/target/"},
	}
	for _, tc := range good {
		if !SafeSymlink(tc[0], tc[1], tc[2]) {
			t.Errorf("expected SafeSymlink(%q, %q, %q) = true", tc[0], tc[1], tc[2])
		}
	}

	bad := [][3]string{
		{"/", "/.venv/bin/python", "/usr/bin/python3"},
		{"/", "/a/escape", "../../etc/passwd"},
		{"/", "/a/up_and_back", "../../a/secret"},
		{"/app", "/app/a/escape", "../../other/secret"},
		{"/", "/", "README.md"},
		{"/", "/a/empty", ""},
		{"/", "/a/win", `..\foo`},
		{"/", "/a/colon", "C:foo"},
		{"/", "/a/doubleslash", "foo//bar"},
		{"/", "/a/nul", "foo\x00bar"},
	}
	for _, tc := range bad {
		if SafeSymlink(tc[0], tc[1], tc[2]) {
			t.Errorf("expected SafeSymlink(%q, %q, %q) = false", tc[0], tc[1], tc[2])
		}
	}
}

func TestIdentityCapturesDeviceAndPrepareSkipsUnsafe(t *testing.T) {
	dir := t.TempDir()
	reg := filepath.Join(dir, "COPYING")
	if err := os.WriteFile(reg, []byte("MIT\n"), 0644); err != nil {
		t.Fatal(err)
	}
	st, err := os.Lstat(reg)
	if err != nil {
		t.Fatal(err)
	}
	id := identity(st)
	if (runtime.GOOS == "darwin" || runtime.GOOS == "linux") && (id[0] == 0 || id[1] == 0) {
		t.Fatalf("expected non-zero Dev and Ino on %s, got %v", runtime.GOOS, id)
	}

	if err := os.Symlink("COPYING", filepath.Join(dir, "LICENSE")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/bin/env", filepath.Join(dir, "ext_bin")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../outside", filepath.Join(dir, "escape_link")); err != nil {
		t.Fatal(err)
	}
	fifoCreated := testfs.FIFO(filepath.Join(dir, "daemon.pipe"))

	inv, err := Prepare(t.Context(), dir, "/", Options{})
	if err != nil {
		t.Fatalf("Prepare failed on workspace with symlinks/FIFO: %v", err)
	}
	wantSkipped := 2
	if fifoCreated {
		wantSkipped = 3
	}
	if inv.Files != 2 || inv.Skipped != wantSkipped {
		t.Fatalf("got files=%d skipped=%d, want files=2 skipped=%d", inv.Files, inv.Skipped, wantSkipped)
	}
	lnk := inv.items["/LICENSE"]
	if lnk == nil || lnk.Symlink != "COPYING" || lnk.Digest != Hash([]byte("COPYING")) {
		t.Fatalf("unexpected symlink item: %+v", lnk)
	}
}

func TestDownload404IsTypedMissing(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"not found","code":"Not Found"}`))
	}))
	defer h.Close()

	c, err := New(h.URL, Token(), "/")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	err = c.Download(t.Context(), "/missing.txt", "", false, &buf)
	if !missing(err) {
		t.Fatalf("expected missing(err) == true for 404 Download, got %T: %v", err, err)
	}
	err = c.DownloadSelection(t.Context(), Selection{Path: "/", Revision: Token(), Paths: []string{"/a"}}, &buf)
	if !missing(err) {
		t.Fatalf("expected missing(err) == true for 404 DownloadSelection, got %T: %v", err, err)
	}
}

func TestFileIndexSkipsSymlinkWithMatchingDigest(t *testing.T) {
	digest := Hash([]byte("target"))
	remote := map[string]File{
		"/link":    {Path: "/link", Symlink: "target", Digest: digest},
		"/regular": {Path: "/regular", Size: 6, Digest: digest},
	}
	src := map[string]*item{"/new": {File: File{Path: "/new", Size: 6, Digest: digest}}}
	if copy := fileIndex(remote, "/", []string{"/new"}, src)[digest]; copy.From != "/regular" {
		t.Fatalf("expected regular source, got %q", copy.From)
	}
}
