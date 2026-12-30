package packfs_test

import (
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	base "github.com/wolvever/base-go/sdk"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
)

func TestSmallZIPSync(t *testing.T) {
	ctx := t.Context()
	s := server.Server{Token: packfs.Token(), DB: store.Disk(t.TempDir()), Prefix: "small", Keep: 10}
	var patches, tickets, reject atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v2/uploads" {
			tickets.Add(1)
		}
		if r.Method == http.MethodPatch {
			if r.URL.Path != "/api/v2/files/content" || r.URL.Query().Get("path") != "/src" ||
				r.URL.Query().Get("baseRevision") == "" || r.Header.Get("Idempotency-Key") == "" {
				t.Error("missing conditional ZIP merge")
			}
			if patches.Add(1) == 1 {
				// The first write succeeds but the client loses its response.
				result := httptest.NewRecorder()
				s.ServeHTTP(result, r)
				if result.Code != http.StatusOK || r.ContentLength <= 4096 {
					t.Error("expected a committed ZIP spanning several buffers")
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if code := reject.Load(); code != 0 {
				w.WriteHeader(int(code))
				return
			}
		}
		s.ServeHTTP(w, r)
	}))
	defer h.Close()
	c, err := packfs.New(h.URL, s.Token, "/example")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(err)
	local := t.TempDir()
	save := func(name, data string) {
		t.Helper()
		must(os.WriteFile(filepath.Join(local, name), []byte(data), 0600))
	}
	save("a", "before")
	save("b", "keep")
	dir := filepath.Join(local, "dir")
	must(os.Mkdir(dir, 0700))
	o := packfs.Options{CacheDir: t.TempDir(), Delete: true}
	first, err := c.Sync(ctx, local, "/src", o)
	must(err)
	o.Base = first.Revision
	check := func(name, rev, want string) {
		t.Helper()
		var out bytes.Buffer
		must(c.Download(ctx, "/src/"+name, rev, &out))
		if out.String() != want {
			t.Fatalf("wrong bytes at %s in %s", name, rev)
		}
	}
	data := make([]byte, 8192)
	rng := rand.New(rand.NewPCG(3, 5))
	for i := range data {
		data[i] = byte(rng.Uint32())
	}
	save("a", string(data))
	edit, err := c.SyncChanges(ctx, local, "/src", []string{"a"}, o)
	must(err)
	if edit.Sent <= 4096 || edit.Added != 1 || edit.Packs != 1 || patches.Load() != 2 || tickets.Load() != 1 {
		t.Fatal("wrong route or transfer size", edit, patches.Load(), tickets.Load())
	}
	check("a", first.Revision, "before")
	check("a", edit.Revision, string(data))
	check("b", edit.Revision, "keep")

	save("a", "after")
	_, err = c.SyncChanges(ctx, local, "/src", []string{"a"}, o)
	var conflict *base.APIError
	if !errors.As(err, &conflict) || conflict.StatusCode != http.StatusConflict || tickets.Load() != 1 {
		t.Fatalf("stale edit retried as a ticket: %v", err)
	}
	o.Base = edit.Revision
	reject.Store(http.StatusMethodNotAllowed)
	next, err := c.Sync(ctx, local, "/src", o)
	must(err)
	if patches.Load() != 4 || tickets.Load() != 2 {
		t.Fatal("expected ticket after PATCH rejection", patches.Load(), tickets.Load())
	}
	check("a", next.Revision, "after")
	check("b", next.Revision, "keep")

	reject.Store(0)
	o.Base = next.Revision
	must(os.Remove(dir))
	save("dir", "cannot replace a directory")
	_, err = c.SyncChanges(ctx, local, "/src", []string{"dir"}, o)
	if !errors.As(err, &conflict) || conflict.StatusCode != http.StatusConflict || tickets.Load() != 2 {
		t.Fatalf("directory conflict lost: %v", err)
	}
	// The failed merge must leave the base valid. A caller-supplied
	// token must retain its ticket receipt across SDK updates.
	o.Token = packfs.Token()
	save("a", "keyed")
	keyed, err := c.SyncChanges(ctx, local, "/src", []string{"a"}, o)
	must(err)
	if tickets.Load() != 3 || patches.Load() != 5 {
		t.Fatal("explicit token lost its ticket")
	}
	info, err := c.Stat(ctx, "/src/dir", keyed.Revision)
	must(err)
	if !info.Directory {
		t.Fatal("replaced a directory")
	}
	o.Base, o.Token = keyed.Revision, ""
	large := make([]byte, 64<<10)
	for i := range large {
		large[i] = byte(rng.Uint32())
	}
	save("a", string(large))
	largeEdit, err := c.SyncChanges(ctx, local, "/src", []string{"a"}, o)
	must(err)
	if largeEdit.Sent <= 64<<10 || tickets.Load() != 4 || patches.Load() != 5 {
		t.Fatal("large edit used the small merge path")
	}
	check("a", largeEdit.Revision, string(large))
}

func TestSyncRejectsChangedZIPName(t *testing.T) {
	ctx := t.Context()
	s := server.Server{Token: packfs.Token(), DB: store.Disk(t.TempDir()), Prefix: "rename"}
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			data, err := io.ReadAll(r.Body)
			if err != nil || r.Header.Get("X-PackFS-Content-SHA256") != packfs.Hash(data) {
				t.Error("missing or incorrect ZIP digest")
			}
			// Both ZIP headers now name another entry. Its data CRC still matches.
			changed := bytes.ReplaceAll(data, []byte("new.txt"), []byte("old.txt"))
			if bytes.Equal(data, changed) {
				t.Error("fixture did not change the ZIP path")
			}
			r.Body = io.NopCloser(bytes.NewReader(changed))
		}
		s.ServeHTTP(w, r)
	}))
	defer h.Close()
	c, err := packfs.New(h.URL, s.Token, "/example")
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.WriteContent(ctx, "/old.txt", "0", "", false, bytes.NewReader([]byte("keep")), 4)
	if err != nil {
		t.Fatal(err)
	}
	local := t.TempDir()
	if err := os.WriteFile(filepath.Join(local, "new.txt"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = c.SyncChanges(ctx, local, "/", []string{"new.txt"}, packfs.Options{Base: first.ID})
	var failure *base.APIError
	if !errors.As(err, &failure) || failure.StatusCode != http.StatusBadRequest {
		t.Fatalf("changed ZIP was accepted or retried: %v", err)
	}
	old, head, err := c.StatWithRevision(ctx, "/old.txt")
	if err != nil || head != first.ID || old.Digest != packfs.Hash([]byte("keep")) {
		t.Fatal("a rejected merge changed the tree", head, err)
	}
}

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
	must(c.Download(ctx, "/b", second.Revision, &out))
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
