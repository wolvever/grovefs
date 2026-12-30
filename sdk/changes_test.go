package packfs_test

import (
	"bytes"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	base "github.com/wolvever/base-go/sdk"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
)

func TestNamedEditsAtVerifiedBase(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	token := packfs.Token()
	h := httptest.NewServer(server.Server{Token: token, DB: store.Disk(t.TempDir()), Prefix: "changes"})
	defer h.Close()
	c, err := packfs.New(h.URL, token, "/example")
	must(err)
	local := t.TempDir()
	names := []string{"a", "b", "c"}
	write := func(name, data string) {
		t.Helper()
		must(os.WriteFile(filepath.Join(local, name), []byte(data), 0600))
	}
	old := time.Unix(123456789, 0)
	for _, name := range names {
		write(name, name)
		must(os.Chtimes(filepath.Join(local, name), old, old))
	}
	opts := packfs.Options{CacheDir: t.TempDir()}
	first, err := c.Sync(ctx, local, "/", opts)
	must(err)
	opts.Base = first.Revision
	checkSame := func() {
		t.Helper()
		p, err := c.SyncChanges(ctx, local, "/", names, opts)
		must(err)
		if p.Revision != opts.Base || p.Sent != 0 || p.Added != 0 || p.Bytes != 0 {
			t.Fatalf("duplicate batch: %+v", p)
		}
	}
	checkSame()

	single, err := c.Capture(ctx, local, "/", packfs.CaptureOptions{Base: opts.Base, Changes: []string{"a", "a"}})
	must(err)
	defer single.Close()
	p, err := single.Commit(ctx)
	must(err)
	if p.Revision != opts.Base || p.Sent != 0 || p.Added != 0 {
		t.Fatalf("duplicate capture: %+v", p)
	}
	write("a", "x")
	// Restore the original mtime on every file. An explicit change
	// must not trust a cached stamp even when size and identity match.
	write("b", "y")
	for _, name := range names {
		must(os.Chtimes(filepath.Join(local, name), old, old))
	}
	opts.Token = packfs.Token()
	second, err := c.SyncChanges(ctx, local, "/", names, opts)
	must(err)
	if second.Revision == opts.Base || second.Added != len(names) {
		t.Fatal(second)
	}
	again, err := c.SyncChanges(ctx, local, "/", names, opts)
	must(err)
	if again.Revision != second.Revision {
		t.Fatalf("retried save: %+v", again)
	}
	opts.Base, opts.Token = second.Revision, ""
	checkSame()
	var out bytes.Buffer
	must(c.Download(ctx, "/b", second.Revision, false, &out))
	if out.String() != "y" {
		t.Fatal("lost second change")
	}
	if runtime.GOOS != "windows" {
		must(os.Chmod(filepath.Join(local, "c"), 0700))
		mode, err := c.SyncChanges(ctx, local, "/", names, opts)
		must(err)
		meta, err := c.Stat(ctx, "/c", mode.Revision)
		must(err)
		if !meta.Executable {
			t.Fatal("mode change skipped")
		}
		opts.Base = mode.Revision
		checkSame()
	}
	// An edit selected before the final callback must still refer to
	// the same file when the encoder reads it, even for same-size data.
	write("a", "X")
	write("b", "Y")
	during := opts
	during.Exclude = func(p string) bool {
		if p == "c" {
			f := filepath.Join(local, "b")
			must(os.Remove(f))
			write("b", "Z")
			newTime := time.Unix(123456789, 0)
			must(os.Chtimes(f, newTime, newTime))
		}
		return false
	}
	if _, err = c.SyncChanges(ctx, local, "/", names, during); err == nil {
		t.Fatal("a file changed after selection")
	}
	write("a", "x")
	write("b", "y")
	during.Verify = true
	fileB := filepath.Join(local, "b")
	must(os.Chtimes(fileB, old, old))
	during.Exclude = func(name string) bool {
		if name == "c" {
			write("b", "z")
			must(os.Chtimes(fileB, old, old))
		}
		return false
	}
	if _, err := c.SyncChanges(ctx, local, "/", names, during); err == nil {
		t.Fatal("verified save missed an in-place change")
	}
	write("b", "y")
	write("other", "other")
	_, err = c.SyncChanges(ctx, local, "/", []string{"other"}, packfs.Options{Base: opts.Base})
	must(err)
	_, err = c.SyncChanges(ctx, local, "/", names, opts)
	var conflict *base.APIError
	if !errors.As(err, &conflict) || conflict.StatusCode != 409 {
		t.Fatalf("stale saves must conflict: %v", err)
	}
}

func TestMergeCachesCommittedTree(t *testing.T) {
	ctx := t.Context()
	token := packfs.Token()
	h := httptest.NewServer(server.Server{Token: token, DB: store.Disk(t.TempDir()), Prefix: "merge"})
	defer h.Close()
	c, err := packfs.New(h.URL, token, "/example")
	if err != nil {
		t.Fatal(err)
	}
	local := t.TempDir()
	opts := packfs.Options{CacheDir: t.TempDir()}
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(local, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	push := func() packfs.Plan {
		t.Helper()
		p, err := c.Sync(ctx, local, "/", opts)
		if err != nil {
			t.Fatal(err)
		}
		opts.Base = p.Revision
		return p
	}
	write("a", "old")
	write("keep", "remote only")
	push()
	if err := os.Remove(filepath.Join(local, "keep")); err != nil {
		t.Fatal(err)
	}
	write("a", "updated")
	write("b", "added")
	p := push()
	dup, err := c.SyncChanges(ctx, local, "/", []string{"a", "b"}, opts)
	if err != nil || dup.Revision != p.Revision || dup.Sent != 0 {
		t.Fatalf("stale cache after merge: %+v %v", dup, err)
	}
	opts.Delete = true
	if got := push(); got.Removed != 1 {
		t.Fatalf("lost a remote-only path: %+v", got)
	}
	if err := os.MkdirAll(filepath.Join(local, "pkg", "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	write("pkg/sub/c", "nested")
	opts.Delete = false
	nested, err := c.SyncChanges(ctx, local, "/", []string{"pkg/sub/c"}, opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.Base = nested.Revision
	if again := push(); again.Added != 0 || again.Revision != nested.Revision {
		t.Fatalf("missing implicit directories: %+v", again)
	}
}
