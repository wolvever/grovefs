package server

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

// Count object store calls, separately from transfers over presigned URLs.
type revisionMeter struct {
	store.Store
	mu    sync.Mutex
	calls map[string]int64
}

func (m *revisionMeter) counter(op, k string, n int64) {
	kind := "pack"
	for _, name := range []string{"head", "views", "history", "pages", "plan"} {
		if strings.HasSuffix(k, "/"+name) || strings.Contains(k, "/"+name+"/") {
			kind = name
			break
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if op != "" {
		m.calls[op+"."+kind]++
	}
	if n > 0 {
		m.calls["bytes."+kind] += n
	}
}
func (m *revisionMeter) Get(ctx context.Context, k string, off, n int64) (io.ReadCloser, string, error) {
	m.counter("get", k, 0)
	r, tag, err := m.Store.Get(ctx, k, off, n)
	if err != nil {
		return nil, tag, err
	}
	var size atomic.Int64
	return profiledRead{measured{r, &size}, func() { m.counter("", k, size.Load()) }}, tag, nil
}
func (m *revisionMeter) Put(ctx context.Context, k string, r io.Reader, n int64, tag string) error {
	m.counter("put", k, n)
	return m.Store.Put(ctx, k, r, n, tag)
}

func (m *revisionMeter) PutTagged(ctx context.Context, k string, r io.Reader, n int64, tag string) (string, error) {
	if w, ok := m.Store.(store.TaggedWriter); ok {
		m.counter("put", k, n)
		return w.PutTagged(ctx, k, r, n, tag)
	}
	return "", m.Put(ctx, k, r, n, tag)
}

// TestRevisionSeries uses the same workload on disk and on cloud storage.
// A new cache simulates a server that did not see any previous writes.
func TestRevisionSeries(t *testing.T) {
	if os.Getenv("PACKFS_TEST_REVISIONS") == "" {
		t.Skip("set PACKFS_TEST_REVISIONS for a local history")
	}
	revisionSeries(t, Server{DB: store.Disk(t.TempDir()), Prefix: "roots", Token: packfs.Token()})
}
func revisionSeries(t *testing.T, s Server) {
	ctx := t.Context()
	count, err := strconv.Atoi(os.Getenv("PACKFS_TEST_REVISIONS"))
	if err != nil || count < 0 || count > 2048 {
		t.Fatal("choose 0 to 2048 edits")
	}
	const files = 1024
	s.Keep = count + 1
	m := &revisionMeter{Store: s.DB, calls: map[string]int64{}}
	s.DB = m
	if cloud, ok := m.Store.(*cloudStore); ok {
		s.DB = struct {
			*revisionMeter
			store.Direct
			store.SignedReader
		}{m, cloud, cloud}
	}
	var calls, wire, serverUS atomic.Int64
	node := func() *packfs.Client {
		node := s
		node.Cache = tree.NewCache(64 << 20)
		h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			start := time.Now()
			node.ServeHTTP(deltaWriter{w, &wire}, r)
			serverUS.Add(time.Since(start).Microseconds())
		}))
		t.Cleanup(h.Close)
		c, e := packfs.New(h.URL, node.Token, "/project")
		must(t, e)
		return c
	}
	writer, reader := node(), node()
	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "out")
	push := packfs.Options{CacheDir: t.TempDir(), Delete: true}
	pull := packfs.Options{Pull: true, CacheDir: t.TempDir(), Delete: true}
	expected := map[string]string{}
	write := func(i, step int) string {
		name := fmt.Sprintf("src/%04d.txt", i)
		b := []byte(fmt.Sprintf("revision %d file %d\n", step, i) + strings.Repeat("let x = 12345;\n", 64))
		must(t, os.WriteFile(filepath.Join(src, name), b, 0600))
		expected[name] = fmt.Sprintf("%x", sha256.Sum256(b))
		return name
	}
	must(t, os.Mkdir(filepath.Join(src, "src"), 0700))
	for i := range files {
		write(i, 0)
	}
	original := maps.Clone(expected)
	run := func(op string, step int, fn func() (packfs.Plan, error)) packfs.Plan {
		begin := time.Now()
		p, err := fn()
		retries := 0
		// An object PUT can lose its response before commit. A fresh
		// transfer is safe only while the exact base is still current.
		if err != nil && op == "edit" && os.Getenv("PACKFS_TEST_RETRY_EDIT") == "1" {
			history, checkErr := writer.History(ctx)
			if checkErr == nil && len(history) > 0 && history[0].ID == push.Base {
				retries++
				p, err = fn()
			}
		}
		elapsed := time.Since(begin)
		if err != nil {
			t.Fatalf("%s %d failed (%T)", op, step, err)
		}
		m.mu.Lock()
		stats := m.calls
		m.calls = map[string]int64{}
		m.mu.Unlock()
		row, _ := json.Marshal(map[string]any{
			"op": op, "step": step, "us": elapsed.Microseconds(), "retries": retries,
			"handler_us": serverUS.Swap(0),
			"calls":      calls.Swap(0), "wire": wire.Swap(0), "payload": p.Sent, "objects": stats,
		})
		t.Logf("series %s", row)
		return p
	}
	checkout := func(c *packfs.Client, op string, step int, rev, target string, want map[string]string) {
		pull.Revision = rev
		p := run(op, step, func() (packfs.Plan, error) { return c.Sync(ctx, target, "/", pull) })
		if p.Revision != rev || !maps.Equal(deltaDigests(t, target), want) {
			t.Fatalf("%s %d content mismatch", op, step)
		}
		if op == "unchanged" && (p.Added != 0 || p.Removed != 0 || p.Sent != 0) {
			t.Fatal("unexpected transfer")
		}
	}
	first := run("upload", 0, func() (packfs.Plan, error) { return writer.Sync(ctx, src, "/", push) })
	if count == 0 && os.Getenv("PACKFS_TEST_ZIP_READS") == "1" {
		// Isolate the service and network from per-file writes and renames.
		for i := range 8 {
			c := node()
			var out bytes.Buffer
			run("zip", i, func() (packfs.Plan, error) {
				err := c.Download(ctx, "/", first.Revision, &out)
				return packfs.Plan{Sent: int64(out.Len())}, err
			})
			z, e := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
			must(t, e)
			left := maps.Clone(original)
			for _, member := range z.File {
				if member.FileInfo().IsDir() {
					continue
				}
				r, e := member.Open()
				must(t, e)
				h := sha256.New()
				_, e = io.Copy(h, r)
				must(t, e)
				must(t, r.Close())
				if fmt.Sprintf("%x", h.Sum(nil)) != left[member.Name] {
					t.Fatal("unexpected ZIP member or contents")
				}
				delete(left, member.Name)
			}
			if len(left) != 0 {
				t.Fatal("incomplete ZIP")
			}
		}
		return
	}
	checkout(reader, "download", 0, first.Revision, dst, expected)
	if count == 0 {
		// Repeat against the same revision with independent server caches
		// and empty destinations. Use a new process for the other build.
		for i := 1; i <= 2; i++ {
			checkout(node(), "download", i, first.Revision, filepath.Join(t.TempDir(), "copy"), expected)
		}
		return
	}
	ids := []string{first.Revision}
	for i := 1; i <= count; i++ {
		name := write((i*17)%files, i)
		push.Base = ids[i-1]
		edit := run("edit", i, func() (packfs.Plan, error) { return writer.SyncChanges(ctx, src, "/", []string{name}, push) })
		if edit.Revision == push.Base || edit.Added != 1 {
			t.Fatal("edit was not published")
		}
		ids = append(ids, edit.Revision)
		if i <= 3 || i%16 == 0 || i == count {
			checkout(reader, "pull", i, edit.Revision, dst, expected)
		}
	}
	cold := node()
	checkout(cold, "cold", count, ids[count], filepath.Join(t.TempDir(), "full"), expected)
	checkout(reader, "unchanged", count, ids[count], dst, expected)
	checkout(node(), "restore", count, first.Revision, dst, original)
	checkout(reader, "forward", count, ids[count], dst, expected)
	fresh := node()
	run("history", count, func() (packfs.Plan, error) {
		h, e := fresh.History(ctx)
		if e == nil {
			if len(h) != len(ids) {
				t.Fatal("incomplete history")
			}
			for i, r := range h {
				if ids[count-i] != r.ID {
					t.Fatal("history out of order")
				}
			}
		}
		return packfs.Plan{}, e
	})
}
