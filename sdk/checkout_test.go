package packfs

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPullAfterCheckoutRemoval(t *testing.T) {
	data := []byte("hello")
	rev := Token()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/files":
			json.NewEncoder(w).Encode(Listing{Revision: rev, Files: []File{{Path: "/a", Size: int64(len(data)), Digest: Hash(data)}}})
		case "/api/v2/revisions/changes":
			json.NewEncoder(w).Encode(Listing{Revision: rev})
		case "/api/v2/files/content":
			w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c, err := New(server.URL, Token(), "/")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "checkout")
	opts := Options{Pull: true, CacheDir: t.TempDir()}
	for i := range 3 {
		plan, e := c.Sync(t.Context(), path, "/", opts)
		if e != nil || plan.Added != []int{2, 2, 1}[i] {
			t.Fatal(i, plan, e)
		}
		file := filepath.Join(path, "a")
		got, e := os.ReadFile(file)
		if e != nil || !bytes.Equal(got, data) {
			t.Fatal(i, got, e)
		}
		switch i {
		case 0:
			if e = os.Remove(file); e != nil {
				t.Fatal(e)
			}
			if e = os.Remove(path); e != nil {
				t.Fatal(e)
			}
		case 1:
			if e = os.WriteFile(file, []byte("local edit"), 0600); e != nil {
				t.Fatal(e)
			}
		}
	}
}

func TestMixedCheckout(t *testing.T) {
	blob := bytes.Repeat([]byte("X"), SmallFile+1)
	rev := Token()
	listing := Listing{Revision: rev}
	var zipData bytes.Buffer
	zw := zip.NewWriter(&zipData)
	for _, key := range []string{"a", "b", "c", "d", "e"} {
		data := blob
		if key < "d" {
			data = []byte(key)
			f, e := zw.Create(key)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = f.Write(data); e != nil {
				t.Fatal(e)
			}
		}
		listing.Files = append(listing.Files, File{Path: "/" + key, Size: int64(len(data)), Digest: Hash(data)})
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"success", "short", "oversized", "corrupt", "incomplete-zip", "serial"} {
		t.Run(mode, func(t *testing.T) {
			workers := 2
			if mode == "serial" {
				workers = 1
			}
			var inFlight atomic.Int32
			startBlob, startZip := make(chan struct{}), make(chan struct{})
			var signal sync.Once
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v2/files" {
					json.NewEncoder(w).Encode(listing)
					return
				}
				if r.URL.Path != "/api/v2/files/content" {
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(400)
					return
				}
				if inFlight.Add(1) > int32(workers) {
					t.Error("too many download workers")
				}
				defer inFlight.Add(-1)
				if r.Method == "GET" {
					if r.URL.Query().Get("revision") != rev {
						t.Error("unpinned blob")
					}
					signal.Do(func() { close(startBlob) })
					if workers > 1 {
						select {
						case <-startZip:
						case <-r.Context().Done():
							return
						}
					}
					if mode == "short" {
						w.Write(blob[:len(blob)-1])
						return
					}
					if mode == "oversized" {
						w.Write(append(bytes.Clone(blob), '!'))
						return
					}
					w.Write(blob)
					return
				}
				var s Selection
				if e := json.NewDecoder(r.Body).Decode(&s); e != nil || s.Revision != rev || s.Path != "/" || !slices.Equal(s.Paths, []string{"/a", "/b", "/c"}) {
					t.Error("selection", s, e)
				}
				close(startZip)
				if workers > 1 {
					select {
					case <-startBlob:
					case <-r.Context().Done():
						return
					}
				}
				if mode == "corrupt" || mode == "incomplete-zip" {
					bad := zip.NewWriter(w)
					if mode == "corrupt" {
						for _, key := range []string{"a", "b", "c"} {
							f, _ := bad.Create(key)
							io.WriteString(f, "x")
						}
					}
					bad.Close()
					return
				}
				w.Write(zipData.Bytes())
			}))
			defer h.Close()
			c, e := New(h.URL, Token(), "/")
			if e != nil {
				t.Fatal(e)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			parent := t.TempDir()
			dir := filepath.Join(parent, "src")
			opts := Options{CacheDir: t.TempDir(), Pull: true, Workers: workers}
			key := c.localKey(opts.CacheDir, dir, "/")
			plan, e := c.Sync(ctx, dir, "/", opts)
			if mode != "success" && mode != "serial" {
				if e == nil || errors.Is(e, context.DeadlineExceeded) {
					t.Fatal("bad response accepted or stalled", e)
				}
				if _, err := os.Stat(key); !os.IsNotExist(err) {
					t.Fatal("cached failed checkout")
				}
				if contents, err := os.ReadDir(parent); err != nil || len(contents) != 0 {
					t.Fatal("checkout left partial data", contents, err)
				}
				return
			}
			if e != nil || plan.Sent != int64(zipData.Len()+2*len(blob)) {
				t.Fatal(plan, e)
			}
			var state diskIndex
			if !readLocal(key, &state) || state.Remote.Revision != rev || len(state.Local) != 5 {
				t.Fatal("missing checkout index")
			}
			for _, f := range listing.Files {
				name := filepath.Join(dir, f.Path[1:])
				info, err := os.Stat(name)
				if err != nil {
					t.Fatal(err)
				}
				st := state.Local[f.Path]
				if st.Size != f.Size || st.Digest != f.Digest || st.Identity != identity(info) || st.Modified != info.ModTime().UnixNano() {
					t.Errorf("stale stamp %s, %v %v: %v %v", f.Path, st.Modified, info.ModTime().UnixNano(), st.Identity, identity(info))
				}
			}
			if e = os.WriteFile(filepath.Join(dir, "a"), []byte("!"), 0644); e != nil {
				t.Fatal(e)
			}
			// A stale directory count must not hide a same-size edit.
			for _, hint := range []int{0, len(listing.Files), MaxFiles} {
				current, _, e := inspectSized(ctx, dir, "/", Options{previous: state.Local}, hint)
				if e != nil || len(current) != len(listing.Files)+1 || current["/a"].Digest != Hash([]byte("!")) {
					t.Fatal("lost same-size edit", hint, e)
				}
			}
		})
	}
}

func TestScanBatches(t *testing.T) {
	dir := t.TempDir()
	for i := range 270 {
		name := filepath.Join(dir, fmt.Sprintf("%04d", 269-i))
		if err := os.WriteFile(name, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "skip"), 0755); err != nil {
		t.Fatal(err)
	}
	a, e := Prepare(t.Context(), dir, "/dst", Options{ScanWorkers: 4})
	if e != nil || a.Files != 270 {
		t.Fatal("scan", e)
	}
	b, e := Prepare(t.Context(), dir, "/dst", Options{ScanWorkers: 1})
	if e != nil || a.Digest != b.Digest {
		t.Fatal("non-deterministic inventory", e)
	}
	var names []string
	c, e := Prepare(t.Context(), dir, "/dst", Options{ScanWorkers: 4, Exclude: func(p string) bool { names = append(names, p); return p == "skip" }})
	if e != nil || !slices.IsSorted(names) || c.items["/dst/skip"] != nil || len(names) != 271 {
		t.Fatal("filter", len(names), e)
	}
}

func TestFullCheckoutValidatesAllNames(t *testing.T) {
	listing := Listing{Revision: Token()}
	for i := range 10 {
		listing.Files = append(listing.Files, File{Path: fmt.Sprintf("/%d", i), Size: 1, Digest: Hash([]byte("x"))})
	}
	for _, extra := range []string{"", "0", "1", "unknown"} {
		t.Run("extra-"+extra, func(t *testing.T) {
			var payload bytes.Buffer
			z := zip.NewWriter(&payload)
			names := []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9"}
			if extra != "" {
				names = append(names, extra)
			}
			for _, name := range names {
				f, e := z.Create(name)
				if e != nil {
					t.Fatal(e)
				}
				if _, e = io.WriteString(f, "x"); e != nil {
					t.Fatal(e)
				}
			}
			if e := z.Close(); e != nil {
				t.Fatal(e)
			}
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v2/files" {
					json.NewEncoder(w).Encode(listing)
					return
				}
				if r.Method != "GET" || r.URL.Query().Has("format") || r.URL.Query().Get("path") != "/" {
					t.Error("expected full ZIP")
				}
				w.Write(payload.Bytes())
			}))
			defer h.Close()
			c, e := New(h.URL, Token(), "/")
			if e != nil {
				t.Fatal(e)
			}
			dir := t.TempDir()
			if e = os.WriteFile(filepath.Join(dir, "0"), []byte("x"), 0644); e != nil {
				t.Fatal(e)
			}
			plan, e := c.Sync(t.Context(), dir, "/", Options{Pull: true})
			if extra == "" {
				if e != nil || plan.Added != 9 {
					t.Fatal(plan, e)
				}
				return
			}
			if !errors.Is(e, Invalid) {
				t.Fatal("accepted duplicate or unknown entry", extra, e)
			}
			if found, err := os.ReadDir(dir); err != nil || len(found) != 1 || found[0].Name() != "0" {
				t.Fatal("partial write", found, err)
			}
		})
	}
}

func TestZipBufferSpillAndConcurrentRead(t *testing.T) {
	dir := t.TempDir()
	buf := &zipBuffer{tempDir: dir}
	defer buf.close()
	src := bytes.Repeat([]byte("abcdefghijk"), (8<<20)/11+500)
	for _, end := range []int{zipChunk - 1, zipChunk + 17, 8 << 20, len(src)} {
		if _, err := buf.Write(src[buf.n:end]); err != nil {
			t.Fatal(err)
		}
		if (buf.file != nil) != (end > 8<<20) {
			t.Fatalf("spill at %d", end)
		}
		var wg sync.WaitGroup
		for _, off := range []int{0, zipChunk - 11, end - 1, end} {
			wg.Go(func() {
				var data [35]byte
				want := src[off:min(end, off+len(data))]
				n, err := buf.ReadAt(data[:], int64(off))
				if n != len(want) || !bytes.Equal(data[:n], want) || (n < len(data) && err != io.EOF) || (n == len(data) && err != nil) {
					t.Errorf("read at %d of %d: %d, %v", off, end, n, err)
				}
			})
		}
		wg.Wait()
	}
}

// BenchmarkCheckoutFiles measures ZIP extraction and checked writes. The
// fixture and HTTP response are identical for fresh and existing targets.
func BenchmarkCheckoutFiles(b *testing.B) {
	const count = 4096
	var body bytes.Buffer
	zw := zip.NewWriter(&body)
	src := map[string]File{"/": {Path: "/", Directory: true}}
	for i := range count {
		dir := fmt.Sprintf("/src/mod-%03d", i/32)
		src[dir] = File{Path: dir, Directory: true}
		key := fmt.Sprintf("%s/file-%04d.txt", dir, i)
		data := bytes.Repeat([]byte(key+"\n"), 64)
		f, err := zw.Create(key[1:])
		if err != nil {
			b.Fatal(err)
		}
		if _, err = f.Write(data); err != nil {
			b.Fatal(err)
		}
		src[key] = File{Path: key, Size: int64(len(data)), Digest: Hash(data)}
	}
	if err := zw.Close(); err != nil {
		b.Fatal(err)
	}
	names := make([]string, 0, len(src))
	for k := range src {
		names = append(names, k)
	}
	slices.Sort(names)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write(body.Bytes()); err != nil {
			b.Error(err)
		}
	}))
	defer s.Close()
	c, err := New(s.URL, Token(), "/")
	if err != nil {
		b.Fatal(err)
	}
	for _, existing := range []bool{false, true} {
		b.Run(fmt.Sprintf("existing=%t", existing), func(b *testing.B) {
			dir := b.TempDir()
			cache := b.TempDir()
			target := filepath.Join(dir, "copy")
			rev := Token()
			run := func() {
				p := Plan{Bytes: count * 2048}
				if err := c.pull(b.Context(), target, "/", rev, src, names, nil, &p, Options{CacheDir: cache}, map[string]*item{}); err != nil {
					b.Fatal(err)
				}
			}
			if existing {
				run()
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if !existing {
					target = filepath.Join(dir, fmt.Sprint(i))
				}
				run()
			}
		})
	}
}

// Start with 18 unchanged files and replace 135 siblings across a batch
// boundary. The ZIP order differs from the local directory order.
func TestDensePullSelectsOnlyEdits(t *testing.T) {
	local := t.TempDir()
	cache := t.TempDir()
	listing := Listing{Revision: Token()}
	want := make(map[string][]byte)
	var paths []string
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := 152; i >= 0; i-- {
		name := fmt.Sprintf("pkg/sub/f%02d", i)
		if i == 0 {
			name = "root.txt"
		}
		dst := filepath.Join(local, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			t.Fatal(err)
		}
		size := 4096
		// Cover an empty entry and both sides of the buffered ZIP read limit.
		if i < 3 {
			size = []int{0, (32 << 10) - bytes.MinRead - 1, (32 << 10) - bytes.MinRead}[i]
		}
		data := bytes.Repeat([]byte{byte(i)}, size)
		want[name] = data
		listing.Files = append(listing.Files, File{Path: "/" + name, Size: int64(len(data)), Digest: Hash(data)})
		if i < 135 {
			paths = append(paths, "/"+name)
			z, e := zw.Create(name)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = z.Write(data); e != nil {
				t.Fatal(e)
			}
			data = []byte("before")
		}
		if err := os.WriteFile(dst, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(paths)
	var requests atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/files" {
			json.NewEncoder(w).Encode(listing)
			return
		}
		requests.Add(1)
		var q Selection
		if r.Header.Get("Accept") != SelectionMediaType || r.Method != "POST" || r.URL.Path != "/api/v2/files/content" || json.NewDecoder(r.Body).Decode(&q) != nil || !slices.Equal(q.Paths, paths) || q.Path != "/" || q.Revision != listing.Revision {
			t.Error("expected one pinned selection of the changed files")
			w.WriteHeader(400)
			return
		}
		w.Write(buf.Bytes())
	}))
	defer h.Close()
	c, err := New(h.URL, Token(), "/")
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.Sync(t.Context(), local, "/", Options{Pull: true, CacheDir: cache, CASCache: true})
	if err != nil || p.Added != len(paths) || p.Sent != int64(buf.Len()) || requests.Load() != 1 {
		t.Fatal(p, err)
	}
	for name, data := range want {
		got, err := os.ReadFile(filepath.Join(local, filepath.FromSlash(name)))
		if err != nil || !bytes.Equal(got, data) {
			t.Fatal(name, err)
		}
	}
	for _, path := range paths {
		data := want[path[1:]]
		got, err := os.ReadFile(casPath(cache, Hash(data)))
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("bad cached copy of %s: %v", path, err)
		}
	}
}

// Compare the first metadata scan with the same walk using stable stamps.
// Hashing for the initial upload happens later, in the pack workers.
func BenchmarkInventory(b *testing.B) {
	dir := b.TempDir()
	const count = 4096
	prior := make(map[string]stamp, count)
	then := time.Now().Add(-time.Minute)
	for i := range count {
		rel := fmt.Sprintf("d%02d/f%04d", i/512, i)
		file := filepath.Join(dir, rel)
		if i%512 == 0 {
			if err := os.Mkdir(filepath.Dir(file), 0700); err != nil {
				b.Fatal(err)
			}
		}
		if err := os.WriteFile(file, []byte("x"), 0600); err != nil {
			b.Fatal(err)
		}
		if err := os.Chtimes(file, then, then); err != nil {
			b.Fatal(err)
		}
		st, err := os.Stat(file)
		if err != nil {
			b.Fatal(err)
		}
		prior["/"+rel] = stamp{Digest: Hash([]byte("cached")), Size: 1, Modified: st.ModTime().UnixNano(), Identity: identity(st)}
	}
	for _, cached := range []bool{false, true} {
		b.Run(fmt.Sprintf("Cached=%t", cached), func(b *testing.B) {
			o := Options{pipeline: !cached}
			if cached {
				o.previous = prior
			}
			want := ""
			if cached {
				want = prior["/d00/f0000"].Digest
			}
			b.ReportAllocs()
			for b.Loop() {
				files, skip, err := inspect(b.Context(), dir, "/", o)
				if err != nil || skip != 0 || len(files) != count+9 || files["/d00/f0000"].Digest != want {
					b.Fatal(len(files), skip, err)
				}
			}
		})
	}
}
