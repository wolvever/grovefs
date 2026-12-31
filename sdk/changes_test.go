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

func TestFirstDirectoryZIP(t *testing.T) {
	for _, mode := range []string{"retry", "empty", "legacy", "conflict", "token", "rejected", "missing-digest", "wrong-method"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s := server.Server{Token: packfs.Token(), DB: store.Disk(t.TempDir()), Prefix: "first"}
			var patches, tickets atomic.Int32
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/api/v2/files" && mode == "legacy" {
					// Old servers do not advertise whole-archive verification.
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, `{"revision":"0","files":[]}`)
					return
				}
				if r.Method == http.MethodPost && r.URL.Path == "/api/v2/uploads" {
					tickets.Add(1)
				}
				if r.Method == http.MethodPatch {
					if r.Header.Get("Content-Type") != "application/vnd.packfs.verified-zip.v1" ||
						r.URL.Query().Get("baseRevision") != "0" || r.Header.Get("Idempotency-Key") == "" ||
						len(r.Header.Get("X-PackFS-Content-SHA256")) != 64 {
						t.Error("unconditional or unchecked first write")
					}
					n := patches.Add(1)
					switch mode {
					case "retry":
						// Verify that every attempt reopens the entire multi-buffer body.
						data, err := io.ReadAll(r.Body)
						r.Body.Close()
						if err != nil || int64(len(data)) != r.ContentLength ||
							packfs.Hash(data) != r.Header.Get("X-PackFS-Content-SHA256") {
							t.Error("incomplete replay of verified ZIP")
						}
						r.Body = io.NopCloser(bytes.NewReader(data))
						if n == 1 {
							rec := httptest.NewRecorder()
							s.ServeHTTP(rec, r)
							if rec.Code != http.StatusOK || r.ContentLength <= 256<<10 {
								t.Error("expected a successful first upload above 256 KiB")
							}
							w.WriteHeader(http.StatusServiceUnavailable)
							return
						}
					case "wrong-method":
						r.Method = http.MethodPut
					case "missing-digest":
						r.Header.Del("X-PackFS-Content-SHA256")
					case "conflict":
						if _, err := s.Tree("/project").WriteContent(ctx, "/winner", "0", "", false, bytes.NewReader(nil)); err != nil {
							t.Error(err)
						}
					case "rejected":
						w.WriteHeader(http.StatusMethodNotAllowed)
						return
					}
				}
				s.ServeHTTP(w, r)
			}))
			defer h.Close()
			c, err := packfs.New(h.URL, s.Token, "/project")
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			data := make([]byte, 300<<10)
			rng := rand.New(rand.NewPCG(4, 17))
			for i := range data {
				data[i] = byte(rng.Uint32())
			}
			if err := os.MkdirAll(filepath.Join(root, "a-old", "sub"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "a-old", "sub", "file"), data, 0600); err != nil {
				t.Fatal(err)
			}
			o := packfs.Options{Base: "0", CacheDir: t.TempDir(), NoClobber: mode == "retry"}
			if mode == "token" {
				o.Token = packfs.Token()
			}
			if mode == "empty" {
				if err := os.Mkdir(filepath.Join(root, "a"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			plan, err := c.Sync(ctx, root, "/dir", o)
			if mode == "conflict" || mode == "missing-digest" || mode == "wrong-method" {
				status := http.StatusConflict
				if mode != "conflict" {
					status = http.StatusBadRequest
				}
				var failure *base.APIError
				if !errors.As(err, &failure) || failure.StatusCode != status || tickets.Load() != 0 || patches.Load() != 1 {
					t.Fatalf("failed first write: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			wantP, wantT := int32(0), int32(1)
			if mode == "retry" {
				wantP, wantT = 2, 0
			} else if mode == "rejected" {
				wantP = 1
			}
			if patches.Load() != wantP || tickets.Load() != wantT {
				t.Fatalf("patches=%d tickets=%d", patches.Load(), tickets.Load())
			}
			history, err := c.History(ctx)
			if err != nil || len(history) != 1 || history[0].ID != plan.Revision {
				t.Fatal("expected exactly one revision", err)
			}
			file, err := c.Stat(ctx, "/dir/a-old/sub/file", plan.Revision)
			if err != nil || file.Digest != packfs.Hash(data) {
				t.Fatal("wrong uploaded file", err)
			}
			if mode == "retry" {
				o.Base = ""
				if _, err := c.Sync(ctx, root, "/dir", o); !errors.Is(err, os.ErrExist) {
					t.Fatal("overwrote an existing file", err)
				}
				o.NoClobber = false
				if p, err := c.Sync(ctx, root, "/dir", o); err != nil || p.Sent != 0 || p.Revision != plan.Revision {
					t.Fatal("first upload did not round trip", p, err)
				}
			}
			if mode == "empty" {
				f, err := c.Stat(ctx, "/dir/a", plan.Revision)
				if err != nil || !f.Directory {
					t.Fatal("missing empty directory", err)
				}
			}
		})
	}
}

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
	large := make([]byte, 256<<10)
	for i := range large {
		large[i] = byte(rng.Uint32())
	}
	// Exercise a replayable merge that spills past the server's 64 KiB buffer.
	tmp := t.TempDir()
	t.Setenv("PACKFS_TMPDIR", tmp)
	medium := large[:160<<10]
	save("a", string(medium))
	merged, err := c.SyncChanges(ctx, local, "/src", []string{"a"}, o)
	must(err)
	if merged.Sent <= 64<<10 || tickets.Load() != 3 || patches.Load() != 6 {
		t.Fatal("medium edit did not use a single PATCH")
	}
	entries, err := os.ReadDir(tmp)
	must(err)
	if len(entries) != 0 {
		t.Fatal("merge left temporary files")
	}
	check("a", merged.Revision, string(medium))
	check("b", merged.Revision, "keep")

	o.Base = merged.Revision
	save("a", string(large))
	largeEdit, err := c.SyncChanges(ctx, local, "/src", []string{"a"}, o)
	must(err)
	if largeEdit.Sent <= 256<<10 || tickets.Load() != 4 || patches.Load() != 6 {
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
func TestCachedEditChecksBase(t *testing.T) {
	ctx := t.Context()
	s := server.Server{Token: packfs.Token(), DB: store.Disk(t.TempDir()), Prefix: "conditional"}
	var reads, writes atomic.Int32
	var legacy atomic.Bool
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			reads.Add(1)
			if legacy.Load() && r.URL.Path == "/api/v2/revisions/changes" {
				http.NotFound(w, r)
				return
			}
		} else {
			writes.Add(1)
		}
		s.ServeHTTP(w, r)
	}))
	defer h.Close()
	c, err := packfs.New(h.URL, s.Token, "/project")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	o := packfs.Options{CacheDir: t.TempDir(), Delete: true}
	update := func(data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "file"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	update("before")
	first, err := c.Sync(ctx, dir, "/", o)
	if err != nil {
		t.Fatal(err)
	}
	o.Base = first.Revision
	update("after")
	reads.Store(0)
	writes.Store(0)
	next, err := c.Sync(ctx, dir, "/", o)
	if err != nil || next.Revision == first.Revision || reads.Load() != 0 || writes.Load() != 1 {
		t.Fatalf("edit reads=%d writes=%d err=%v", reads.Load(), writes.Load(), err)
	}
	o.Base = next.Revision
	// Servers without the changes route can still confirm the current
	// revision via a listing before a no-op or a staged write.
	legacy.Store(true)
	if p, err := c.Sync(ctx, dir, "/", o); err != nil || p.Revision != o.Base || p.Sent != 0 {
		t.Fatal("legacy no-op", p, err)
	}
	if err := os.Mkdir(filepath.Join(dir, "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	staged, err := c.Sync(ctx, dir, "/", o)
	if err != nil || staged.Revision == o.Base {
		t.Fatal("legacy staged publish", staged, err)
	}
	o.Base = staged.Revision
	winner, err := c.Mkdir(ctx, "/other", o.Base, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Sync(ctx, dir, "/", o); err == nil {
		t.Fatal("accepted stale no-op")
	}
	legacy.Store(false)
	if _, err := c.Sync(ctx, dir, "/", o); err == nil {
		t.Fatal("accepted stale no-op with changes route")
	}
	update("conflict")
	if _, err := c.Sync(ctx, dir, "/", o); err == nil {
		t.Fatal("accepted stale edit")
	}
	writes.Store(0)
	update(string(make([]byte, packfs.SmallFile+1)))
	if _, err := c.Sync(ctx, dir, "/", o); err == nil || writes.Load() != 0 {
		t.Fatal("staged a large upload with a stale base")
	}
	f, head, err := c.StatWithRevision(ctx, "/file")
	if err != nil || head != winner.ID || f.Digest != packfs.Hash([]byte("after")) {
		t.Fatal("published a failed edit", err)
	}
}

func TestMediumZIPNegotiation(t *testing.T) {
	for _, mode := range []string{"legacy", "current", "mixed", "bad-digest"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s := server.Server{Token: packfs.Token(), DB: store.Disk(t.TempDir()), Prefix: "mid"}
			seed, err := s.Tree("/app").WriteContent(ctx, "/a", "0", "", false, bytes.NewReader([]byte("seed")))
			if err != nil {
				t.Fatal(err)
			}
			var tickets, patches, lists atomic.Int32
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" && r.URL.Path == "/api/v2/files" {
					lists.Add(1)
					if mode == "legacy" {
						rec := httptest.NewRecorder()
						s.ServeHTTP(rec, r)
						rec.Header().Del("X-PackFS-Verified-ZIP")
						for k, v := range rec.Header() {
							w.Header()[k] = v
						}
						w.WriteHeader(rec.Code)
						w.Write(rec.Body.Bytes())
						return
					}
				}
				if r.Method == "POST" && r.URL.Path == "/api/v2/uploads" {
					tickets.Add(1)
				}
				if r.Method == "PATCH" {
					patches.Add(1)
					if r.Header.Get("Content-Type") != "application/vnd.packfs.verified-zip.v1" || len(r.Header.Get("X-PackFS-Content-SHA256")) != 64 || r.ContentLength <= 64<<10 {
						t.Error("unchecked medium edit")
					}
					if mode == "mixed" {
						w.WriteHeader(400)
						return
					}
					if mode == "bad-digest" {
						r.Header.Set("X-PackFS-Content-SHA256", packfs.Hash(nil))
					}
				}
				s.ServeHTTP(w, r)
			}))
			defer h.Close()
			c, err := packfs.New(h.URL, s.Token, "/app")
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			data := make([]byte, 128<<10)
			rng := rand.New(rand.NewPCG(2, 3))
			for i := range data {
				data[i] = byte(rng.Uint32())
			}
			rev := seed.ID
			for range 2 {
				data[0]++
				if err = os.WriteFile(filepath.Join(root, "a"), data, 0600); err != nil {
					t.Fatal(err)
				}
				plan, err := c.SyncChanges(ctx, root, "/", []string{"a"}, packfs.Options{Base: rev})
				if mode == "mixed" || mode == "bad-digest" {
					tx, e := s.Tree("/app").Open(ctx, "")
					if err == nil || e != nil || tx.ID != rev || patches.Load() != 1 || tickets.Load() != 0 {
						t.Fatal("rejected PATCH advanced or retried")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				rev = plan.Revision
				var got bytes.Buffer
				if err = c.Download(ctx, "/a", rev, &got); err != nil || !bytes.Equal(got.Bytes(), data) {
					t.Fatal("content mismatch", err)
				}
			}
			if mode == "legacy" && (tickets.Load() != 2 || patches.Load() != 0 || lists.Load() != 1) || mode == "current" && (tickets.Load() != 0 || patches.Load() != 2 || lists.Load() != 1) {
				t.Fatalf("tickets=%d patches=%d lists=%d", tickets.Load(), patches.Load(), lists.Load())
			}
		})
	}
}
