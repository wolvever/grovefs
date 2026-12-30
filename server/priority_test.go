package server

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

func TestResumeAfterInterruptedTransfer(t *testing.T) {
	ctx := t.Context()
	s, _, _ := nodes(t, 5)
	var first, second, resumes atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/resume") {
			resumes.Add(1)
		}
		if r.Method == "PUT" {
			if strings.HasSuffix(r.URL.Path, "/0") {
				first.Add(1)
			}
			if strings.HasSuffix(r.URL.Path, "/1") && second.Add(1) == 1 {
				http.Error(w, "interrupted", 400)
				return
			}
		}
		s.ServeHTTP(w, r)
	}))
	defer h.Close()
	c, e := packfs.New(h.URL, s.Token, "/demo")
	must(t, e)
	local := t.TempDir()
	for _, name := range []string{"a", "b"} {
		must(t, os.WriteFile(filepath.Join(local, name), make([]byte, packfs.SmallFile+1), 0600))
	}
	o := packfs.Options{CacheDir: t.TempDir()}
	if _, e = c.Sync(ctx, local, "/", o); e == nil {
		t.Fatal("missing interruption")
	}
	p, e := c.Sync(ctx, local, "/", o)
	must(t, e)
	if first.Load() != 1 || second.Load() != 2 || resumes.Load() != 1 || p.Sent != packfs.SmallFile+1 {
		t.Fatal(first.Load(), second.Load(), resumes.Load(), p)
	}
}
func TestIndexedSync(t *testing.T) {
	ctx := t.Context()
	s, c, b := nodes(t, 10)
	local, cache := t.TempDir(), t.TempDir()
	write := func(name string, data []byte) { must(t, os.WriteFile(filepath.Join(local, name), data, 0644)) }
	for i := range 10 {
		write(fmt.Sprint(i), []byte("abc"))
	}
	large := make([]byte, 400000)
	rand.Read(large)
	write("discard", large)
	o := packfs.Options{CacheDir: cache, Delete: true}
	p, e := c.Sync(ctx, local, "/src", o)
	must(t, e)
	first := p.Revision
	write("1", []byte("event"))
	write("2", []byte("deferred"))
	p, e = b.SyncChanges(ctx, local, "/src", []string{"1", "1"}, packfs.Options{Base: first})
	must(t, e)
	if p.Added != 1 {
		t.Fatal(p)
	}
	must(t, os.Remove(filepath.Join(local, "discard")))
	p, e = c.Sync(ctx, local, "/src", o)
	must(t, e)
	if p.Added != 1 || p.Removed != 1 {
		t.Fatal(p)
	}
	files, e := os.ReadDir(cache)
	must(t, e)
	if len(files) != 1 {
		t.Fatal(len(files))
	}
	must(t, os.WriteFile(filepath.Join(cache, files[0].Name()), []byte("broken"), 0600))
	p, e = c.Sync(ctx, local, "/src", o)
	must(t, e)
	if p.Added+p.Removed != 0 {
		t.Fatal(p)
	}
	tr := s.Tree("/apps/demo")
	result, e := tr.Compact(ctx, 1<<20)
	must(t, e)
	if result.Repacked != 1 || result.Written >= result.Read {
		t.Fatal(result)
	}
	var out bytes.Buffer
	must(t, b.Download(ctx, "/src/discard", first, false, &out))
	if !bytes.Equal(out.Bytes(), large) {
		t.Fatal("old data changed")
	}
	dst := t.TempDir()
	p, e = b.Sync(ctx, dst, "/src", packfs.Options{Pull: true, Exclude: func(s string) bool { return s == "0" }})
	must(t, e)
	if p.Sent > 4096 {
		t.Fatal(p)
	}
	for i := range 10 {
		name := fmt.Sprint(i)
		v, e := os.ReadFile(filepath.Join(dst, name))
		if i == 0 {
			if !os.IsNotExist(e) {
				t.Fatal("excluded file")
			}
			continue
		}
		must(t, e)
		want, e := os.ReadFile(filepath.Join(local, name))
		must(t, e)
		if !bytes.Equal(v, want) {
			t.Fatal(name)
		}
	}
}
func TestHistoryRotation(t *testing.T) {
	ctx := t.Context()
	s := Server{DB: &scratchObjects{}, Prefix: "history", Token: packfs.Token(), Keep: 55, Cache: tree.NewCache(1 << 20)}
	h := httptest.NewServer(s)
	defer h.Close()
	c, e := packfs.New(h.URL, s.Token, "/app")
	must(t, e)
	var ops []packfs.Operation
	var ids []string
	base := "0"
	for i := range 115 {
		op := packfs.Operation{Base: base, Token: packfs.Token(), Path: fmt.Sprintf("/d%d", i)}
		r, e := c.Apply(ctx, "create", op)
		must(t, e)
		base = r.ID
		ops = append(ops, op)
		ids = append(ids, r.ID)
	}
	rs, e := c.History(ctx)
	must(t, e)
	if len(rs) != 55 || rs[54].ID != ids[60] {
		t.Fatal("retention boundary", len(rs))
	}
	r, e := c.Apply(ctx, "create", ops[60])
	must(t, e)
	if r.ID != ids[60] {
		t.Fatal("wrong replay")
	}
	_, e = c.Stat(ctx, "/d59", ids[59])
	status(t, e, 404)
}
func TestIndexScale(t *testing.T) {
	if os.Getenv("PACKFS_INDEX_BENCH") == "" {
		t.Skip("opt in")
	}
	ctx := t.Context()
	db := &scratchObjects{}
	m := &cloudStore{Store: db}
	s := Server{DB: m, Prefix: "bench", Token: packfs.Token(), Keep: 512}
	tr := s.Tree("/app")
	x, e := tr.Open(ctx, "")
	must(t, e)
	f := packfs.File{Digest: packfs.Hash(nil)}
	for i := range 200000 {
		f.Path = fmt.Sprintf("/%06d", i)
		must(t, x.Set(tree.Entry{File: f}))
	}
	r, e := x.Commit(packfs.Token(), "")
	must(t, e)
	var prev string
	for range 511 {
		prev = r.ID
		x, e = tr.Open(ctx, "")
		must(t, e)
		f.Executable = !f.Executable
		must(t, x.Set(tree.Entry{File: f}))
		r, e = x.Commit(packfs.Token(), "")
		must(t, e)
	}
	s.Cache = tree.NewCache(64 << 20)
	h := httptest.NewServer(s)
	defer h.Close()
	c, e := packfs.New(h.URL, s.Token, "/app")
	must(t, e)
	m.puts.Store(0)
	m.out.Store(0)
	m.in.Store(0)
	m.gets.Store(0)
	for _, name := range []string{"stat", "diff", "walk", "walk-warm", "history"} {
		start := time.Now()
		switch name {
		case "stat":
			_, e = c.Stat(ctx, f.Path, "")
		case "diff":
			delta, err := c.Changes(ctx, "/", prev, r.ID)
			must(t, err)
			if len(delta.Files) != 1 {
				t.Fatal("diff")
			}
		case "history":
			_, e = c.History(ctx)
		default:
			var l packfs.Listing
			l, e = c.Walk(ctx, "/", "")
			if len(l.Files) != 200000 {
				t.Fatal(len(l.Files), e)
			}
		}
		must(t, e)
		m.report(t, name, start)
	}
}
