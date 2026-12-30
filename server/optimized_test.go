package server

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

func TestRawAndNativeReads(t *testing.T) {
	s, writer, _ := nodes(t, 2)
	s.Cache = tree.NewCache(1 << 20)
	var calls atomic.Int64
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		s.ServeHTTP(w, r)
	}))
	defer h.Close()
	scope := "/apps/demo"
	client, err := packfs.New(h.URL, s.Token, scope)
	must(t, err)
	value := bytes.Repeat([]byte("value"), 4000)
	first, err := writer.Seed(t.Context(), map[string][]byte{"a": value})
	must(t, err)
	var buf bytes.Buffer
	must(t, client.Download(t.Context(), "/a", "", false, &buf))
	if !bytes.Equal(buf.Bytes(), value) || calls.Load() != 1 {
		t.Fatal("expected one request for a packed file", calls.Load())
	}
	get := func(method, scope, route, tag string, code int) (string, []byte) {
		req := httptest.NewRequest(method, "/api/v1/"+route, nil)
		req.Header.Set("X-PackFS-Root", scope)
		req.Header.Set("Authorization", "Bearer "+s.Token)
		if tag != "" {
			req.Header.Set("If-None-Match", tag)
		}
		r := httptest.NewRecorder()
		s.ServeHTTP(r, req)
		if r.Code != code {
			t.Fatalf("%s %s: %d, want %d", method, route, r.Code, code)
		}
		return r.Header().Get("ETag"), r.Body.Bytes()
	}
	tag, data := get("GET", scope, "downloads?path=/a", "", 200)
	if tag == "" || !bytes.Equal(data, value) {
		t.Fatal("bad plain GET")
	}
	meta, _ := get("GET", scope, "files/stat?path=/a", "", 200)
	if meta == "" || meta == tag {
		t.Fatal("stat validator")
	}
	headMeta, empty := get("HEAD", scope, "files/stat?path=/a", "", 200)
	if headMeta != meta || len(empty) != 0 {
		t.Fatal("HEAD stat body or validator")
	}
	get("GET", scope, "files/stat?path=/a", "W/"+meta, 304)
	get("GET", scope, "downloads?path=/a", tag, 304)
	get("GET", "/other", "downloads?path=/a", tag, 404)
	root := t.TempDir()
	must(t, os.WriteFile(filepath.Join(root, "a"), []byte("replacement"), 0644))
	_, err = writer.Sync(t.Context(), root, "/", packfs.Options{Delete: true})
	must(t, err)
	head, body := get("HEAD", scope, "downloads?path=/a", "", 200)
	if head == "" || head == tag || len(body) != 0 {
		t.Fatal("HEAD content or validator")
	}
	_, data = get("GET", scope, "downloads?path=/a", tag, 200)
	if string(data) != "replacement" {
		t.Fatal("stale head")
	}
	_, data = get("GET", scope, "downloads?path=/a&revision="+first.ID, "", 200)
	if !bytes.Equal(data, value) {
		t.Fatal("wrong historical bytes")
	}
	_, err = writer.Apply(t.Context(), "delete", packfs.Operation{Path: "/a", Token: packfs.Token()})
	must(t, err)
	get("GET", scope, "downloads?path=/a&revision="+first.ID, tag, 404)
}

func TestIncrementalCheckoutAndDelete(t *testing.T) {
	s, _, _ := nodes(t, 12)
	s.Cache = tree.NewCache(2 << 20)
	h := httptest.NewServer(s)
	defer h.Close()
	c, err := packfs.New(h.URL, s.Token, "/apps/demo")
	must(t, err)
	local, cache := t.TempDir(), t.TempDir()
	ctx := t.Context()
	opts := packfs.Options{Delete: true, CacheDir: cache, ScanWorkers: 2}
	for i := range 24 {
		dir := filepath.Join(local, fmt.Sprint(i%4))
		must(t, os.MkdirAll(dir, 0755))
		must(t, os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), []byte(fmt.Sprint(i)), 0644))
	}
	p, e := c.Sync(ctx, local, "/", opts)
	must(t, e)
	names, e := os.ReadDir(cache)
	must(t, e)
	if len(names) != 1 {
		t.Fatal(names)
	}
	saved := filepath.Join(cache, names[0].Name())
	then := time.Unix(1000000, 0)
	must(t, os.Chtimes(saved, then, then))
	unchanged, e := c.Sync(ctx, local, "/", opts)
	must(t, e)
	info, e := os.Stat(saved)
	must(t, e)
	if !info.ModTime().Equal(then) || unchanged.Sent != 0 {
		t.Fatal("clean index rewritten")
	}
	dest := filepath.Join(t.TempDir(), "new") + string(os.PathSeparator)
	pull := packfs.Options{Pull: true, Workers: 4, Delete: true}
	_, e = c.Sync(ctx, dest, "/", pull)
	must(t, e)
	opts.Base = p.Revision
	must(t, os.Remove(filepath.Join(local, "0", "0")))
	must(t, os.WriteFile(filepath.Join(local, "0", "4"), []byte("new"), 0644))
	applied, e := c.SyncChanges(ctx, local, "/", []string{"0/0", "0/0", "0/4"}, opts)
	must(t, e)
	if applied.Removed != 1 || applied.Added != 1 {
		t.Fatal(applied)
	}
	_, e = c.SyncChanges(ctx, local, "/", []string{"0/4"}, opts)
	status(t, e, 409)
	_, e = c.Sync(ctx, dest, "/", pull)
	must(t, e)
	if _, e = os.Stat(filepath.Join(dest, "0", "0")); !os.IsNotExist(e) {
		t.Fatal("delete not applied")
	}
	got, e := os.ReadFile(filepath.Join(dest, "0", "4"))
	must(t, e)
	if string(got) != "new" {
		t.Fatal("stale file")
	}
	_, e = c.Stat(ctx, "/0/0", p.Revision)
	must(t, e)
	opts.Base = applied.Revision
	must(t, os.RemoveAll(filepath.Join(local, "1")))
	if _, e = c.SyncChanges(ctx, local, "/", []string{"1"}, opts); !os.IsNotExist(e) {
		t.Fatal("missing directory should reconcile", e)
	}
	_, e = c.Stat(ctx, "/1/1", "")
	must(t, e)
}

func TestDiskHistoryBlocks(t *testing.T) {
	ctx := t.Context()
	s, c, r := nodes(t, 2)
	db := s.Tree("/apps/demo")
	raw := bytes.Repeat([]byte("large-file-test!"), (12<<20)/16+1)
	for off := 0; off+512 < len(raw); off += 2048 {
		copy(raw[off+257:], "ustar")
		copy(raw[off+136:], fmt.Sprintf("%020d", off))
	}
	file := filepath.Join(t.TempDir(), "src")
	var tip string
	for step := range 4 {
		raw[len(raw)-1] = byte(step)
		must(t, os.WriteFile(file, raw, 0644))
		p, e := c.Sync(ctx, file, "/src", packfs.Options{PartMiB: 5, Workers: 2})
		must(t, e)
		if p.Blobs != 3 {
			t.Fatal(p)
		}
		tip = p.Revision
		if step == 0 {
			var old bytes.Buffer
			must(t, c.Download(ctx, "/src", tip, false, &old))
			if !bytes.Equal(old.Bytes(), raw) {
				t.Fatal("first version mismatch")
			}
		}
	}
	var size int64
	must(t, db.DB.Walk(ctx, db.Key("uploads/"), func(key string, _ time.Time) error {
		file, _, err := db.DB.Get(ctx, key, 0, -1)
		if err != nil {
			return err
		}
		defer file.Close()
		n, err := io.Copy(io.Discard, file)
		size += n
		return err
	}))
	if size >= int64(len(raw)) {
		t.Fatal("no compression", size)
	}
	for _, hours := range []int{48, 96} {
		_, err := db.Collect(ctx, time.Now().Add(time.Duration(hours)*time.Hour))
		must(t, err)
	}
	var dst bytes.Buffer
	must(t, r.Download(ctx, "/src", tip, false, &dst))
	if !bytes.Equal(dst.Bytes(), raw) {
		t.Fatal("corrupt file after collection")
	}
	frozen, e := r.Freeze(ctx, tip)
	must(t, e)
	dst.Reset()
	must(t, r.Download(ctx, "/", frozen.ID, true, &dst))
	z, e := zip.NewReader(bytes.NewReader(dst.Bytes()), int64(dst.Len()))
	must(t, e)
	f, e := z.Open("src")
	must(t, e)
	got, e := io.ReadAll(f)
	must(t, e)
	must(t, f.Close())
	if sha256.Sum256(got) != sha256.Sum256(raw) {
		t.Fatal("corrupt archive")
	}
}

// An incomplete or corrupt batch must never appear as a new checkout.
func TestCorruptCheckout(t *testing.T) {
	s, c, _ := nodes(t, 2)
	files := map[string][]byte{}
	for i := range 12 {
		files[fmt.Sprint(i)] = []byte(fmt.Sprint(i))
	}
	_, err := c.Seed(t.Context(), files)
	must(t, err)
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/sync/downloads" {
			s.ServeHTTP(w, r)
			return
		}
		z := zip.NewWriter(w)
		for k, v := range files {
			a, e := z.Create(k)
			if e != nil {
				t.Error(e)
				return
			}
			if k == "5" {
				v = []byte("x")
			}
			if _, e = a.Write(v); e != nil {
				t.Error(e)
				return
			}
		}
		if e := z.Close(); e != nil {
			t.Error(e)
		}
	}))
	defer h.Close()
	client, err := packfs.New(h.URL, s.Token, "/apps/demo", packfs.WithAPIVersion("v2"))
	must(t, err)
	parent := t.TempDir()
	dest := filepath.Join(parent, "out")
	_, err = client.Sync(t.Context(), dest, "/", packfs.Options{Pull: true})
	if err == nil || err.Error() != "download checksum mismatch" {
		t.Fatal("corrupt file", err)
	}
	list, err := os.ReadDir(parent)
	must(t, err)
	if len(list) != 0 {
		t.Fatalf("partial checkout: %v", list)
	}
}

// Exclude local hashing and measure the requests needed to reconcile an
// unchanged root. The prepared inventory pins the same local input.
func BenchmarkRootSync(b *testing.B) {
	s, c, _ := nodes(b, 8)
	s.Cache = tree.NewCache(4 << 20)
	ctx := b.Context()
	local := b.TempDir()
	must(b, os.WriteFile(filepath.Join(local, "hello"), []byte("hello"), 0600))
	inv, err := packfs.Prepare(ctx, local, "/", packfs.Options{})
	must(b, err)
	opts := packfs.Options{Prepared: inv}
	_, err = c.Sync(ctx, local, "/", opts)
	must(b, err)
	var requests atomic.Int64
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); s.ServeHTTP(w, r) }))
	defer h.Close()
	client, err := packfs.New(h.URL, s.Token, "/apps/demo")
	must(b, err)
	for b.Loop() {
		plan, e := client.Sync(ctx, local, "/", opts)
		if e != nil || plan.Sent != 0 || plan.Added != 0 {
			b.Fatal(plan, e)
		}
	}
	b.ReportMetric(float64(requests.Load())/float64(b.N), "requests/op")
}

// Measure the SDK on disk with a fresh remote root or a reusable local index.
// Include hashing, packing, HTTP and server allocations in the same process.
func BenchmarkDirectorySync(b *testing.B) {
	dir := b.TempDir()
	then := time.Now().Add(-time.Minute)
	data := bytes.Repeat([]byte("func Example() {}\n"), 128)
	for n := range 512 {
		name := filepath.Join(dir, fmt.Sprintf("file%04d", n))
		must(b, os.WriteFile(name, data, 0600))
		must(b, os.Chtimes(name, then, then))
	}
	s, _, _ := nodes(b, 2)
	h := httptest.NewServer(s)
	defer h.Close()
	client := func(b *testing.B, n int) *packfs.Client {
		c, err := packfs.New(h.URL, s.Token, fmt.Sprintf("/test%d", n))
		must(b, err)
		return c
	}
	n := 0
	b.Run("First", func(b *testing.B) {
		opts := packfs.Options{CacheDir: b.TempDir()}
		for b.Loop() {
			n++
			p, err := client(b, n).Sync(b.Context(), dir, "/", opts)
			if err != nil || p.Sent == 0 {
				b.Fatal(p, err)
			}
		}
	})
	b.Run("Unchanged", func(b *testing.B) {
		opts := packfs.Options{CacheDir: b.TempDir(), Delete: true}
		c := client(b, 0)
		p, err := c.Sync(b.Context(), dir, "/", opts)
		must(b, err)
		for b.Loop() {
			next, err := c.Sync(b.Context(), dir, "/", opts)
			if err != nil || next != (packfs.Plan{Revision: p.Revision}) {
				b.Fatal(next, err)
			}
		}
	})
}

func TestColdChangesReadsOnlyCurrentHead(t *testing.T) {
	ctx := t.Context()
	s, writer, _ := nodes(t, 1)
	dir := t.TempDir()
	name := filepath.Join(dir, "x")
	must(t, os.WriteFile(name, []byte("abc"), 0600))
	first, err := writer.Sync(ctx, dir, "/", packfs.Options{})
	must(t, err)
	db := &cloudStore{Store: s.DB}
	s.DB = db
	h := httptest.NewServer(s)
	defer h.Close()
	c, err := packfs.New(h.URL, s.Token, "/apps/demo")
	must(t, err)
	d, err := c.Changes(ctx, "/", first.Revision, "")
	must(t, err)
	if db.gets.Load() != 1 || d.Revision != first.Revision || len(d.Removed)+len(d.Files) != 0 {
		t.Fatal("unchanged", d, db.gets.Load())
	}
	must(t, os.WriteFile(name, []byte("new"), 0600))
	_, err = writer.Sync(ctx, dir, "/", packfs.Options{})
	must(t, err)
	_, err = c.Changes(ctx, "/", first.Revision, first.Revision)
	status(t, err, 404)
	_, err = c.Changes(ctx, "/", first.Revision, "")
	status(t, err, 404)
}
