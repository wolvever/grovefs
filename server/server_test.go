package server

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	base "github.com/wolvever/base-go/sdk"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func nodes(t testing.TB, keep int) (Server, *packfs.Client, *packfs.Client) {
	t.Helper()
	s := Server{DB: store.Disk(t.TempDir()), Token: packfs.Token(), Prefix: "test", Keep: keep}
	client := func() *packfs.Client {
		h := httptest.NewServer(s)
		t.Cleanup(h.Close)
		c, e := packfs.New(h.URL, s.Token, "/apps/demo")
		must(t, e)
		return c
	}
	return s, client(), client()
}
func must(t testing.TB, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func status(t testing.TB, e error, code int) {
	t.Helper()
	var api *base.APIError
	if !errors.As(e, &api) || api.StatusCode != code {
		t.Fatalf("expected HTTP %d, got %v", code, e)
	}
}
func TestRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, c, reader := nodes(t, 3)
	local := t.TempDir()
	must(t, os.Mkdir(filepath.Join(local, "empty"), 0755))
	for i := 0; i < 16; i++ {
		must(t, os.WriteFile(filepath.Join(local, fmt.Sprintf("%02d.txt", i)), bytes.Repeat([]byte{byte(i)}, 3000), 0644))
	}
	must(t, os.WriteFile(filepath.Join(local, "blob"), bytes.Repeat([]byte("x"), packfs.SmallFile+17), 0644))
	first, e := c.Sync(ctx, local, "/src", packfs.Options{})
	must(t, e)
	if first.Packs != 1 || first.Blobs != 1 {
		t.Fatal(first)
	}
	frozen, e := reader.Freeze(ctx, first.Revision)
	must(t, e)
	same, e := reader.Sync(ctx, local, "/src", packfs.Options{})
	must(t, e)
	if same.Added != 0 || same.Revision != first.Revision {
		t.Fatal(same)
	}
	must(t, os.Remove(filepath.Join(local, "01.txt")))
	must(t, os.WriteFile(filepath.Join(local, "02.txt"), []byte("new"), 0644))
	second, e := c.Sync(ctx, local, "/src", packfs.Options{Delete: true})
	must(t, e)
	if second.Added != 1 || second.Removed != 1 || second.Sent > 1024 {
		t.Fatal(second)
	}
	diff, e := reader.Changes(ctx, "/src", first.Revision, second.Revision)
	must(t, e)
	if len(diff.Files) != 1 || len(diff.Removed) != 1 {
		t.Fatal(diff)
	}
	dest := t.TempDir()
	_, e = reader.Sync(ctx, dest, "/src", packfs.Options{Pull: true, Revision: first.Revision})
	must(t, e)
	p, e := reader.Sync(ctx, dest, "/src", packfs.Options{Pull: true, Delete: true})
	must(t, e)
	if p.Added != 1 || p.Removed != 1 || p.Sent != 3 {
		t.Fatal(p)
	}
	zipFile := filepath.Join(t.TempDir(), "src.zip")
	f, e := os.Create(zipFile)
	must(t, e)
	must(t, c.Download(ctx, "/src", first.Revision, true, f))
	must(t, f.Close())
	_, e = reader.Import(ctx, zipFile, "/restored", packfs.Options{})
	must(t, e)
	check, e := reader.Stat(ctx, "/restored/01.txt", "")
	must(t, e)
	if check.Size != 3000 {
		t.Fatal(check)
	}
	_, e = c.Apply(ctx, "copy", packfs.Operation{Path: "/src", To: "/src", Overwrite: true, Revision: first.Revision})
	must(t, e)
	_, e = c.Revision(ctx, first.Revision)
	status(t, e, 404)
	n, e := s.Tree("/apps/demo").Collect(ctx, time.Now().Add(25*time.Hour))
	must(t, e)
	if n != 0 {
		t.Fatal("deleted on first mark")
	}
	n, e = s.Tree("/apps/demo").Collect(ctx, time.Now().Add(50*time.Hour))
	must(t, e)
	if n == 0 {
		t.Fatal(n)
	}
	must(t, reader.Download(ctx, "/src/01.txt", "", false, io.Discard))
	again, e := reader.Freeze(ctx, first.Revision)
	must(t, e)
	if again != frozen {
		t.Fatal("archive changed")
	}
	var single bytes.Buffer
	must(t, reader.Download(ctx, "/src/01.txt", again.ID, false, &single))
	if !bytes.Equal(single.Bytes(), bytes.Repeat([]byte{1}, 3000)) {
		t.Fatal("wrong bytes from archive")
	}
	_, e = reader.Sync(ctx, t.TempDir(), "/", packfs.Options{Pull: true, Revision: again.ID})
	must(t, e)
}
func TestCAS(t *testing.T) {
	ctx := context.Background()
	_, a, b := nodes(t, 10)
	op := packfs.Operation{Path: "/first", Token: packfs.Token(), Base: "0"}
	v, e := a.Apply(ctx, "create", op)
	must(t, e)
	again, e := b.Apply(ctx, "create", op)
	must(t, e)
	if again.ID != v.ID {
		t.Fatal(again)
	}
	op.Path = "/other"
	_, e = a.Apply(ctx, "create", op)
	status(t, e, 409)
	var wg sync.WaitGroup
	errors := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := []*packfs.Client{a, b}[i%2]
			_, e := c.Apply(ctx, "create", packfs.Operation{Path: fmt.Sprintf("/f%d", i), Base: v.ID})
			errors <- e
		}()
	}
	wg.Wait()
	close(errors)
	wins := 0
	for e := range errors {
		if e == nil {
			wins++
		} else {
			status(t, e, 409)
		}
	}
	if wins != 1 {
		t.Fatal(wins)
	}
}
func TestSingleAndPaths(t *testing.T) {
	ctx := context.Background()
	_, a, b := nodes(t, 0)
	name := filepath.Join(t.TempDir(), "x")
	must(t, os.WriteFile(name, []byte("v"), 0644))
	_, e := a.Sync(ctx, name, "/sub/name", packfs.Options{})
	must(t, e)
	dst := filepath.Join(t.TempDir(), "file")
	_, e = b.Sync(ctx, dst, "/sub/name", packfs.Options{Pull: true})
	must(t, e)
	data, e := os.ReadFile(dst)
	must(t, e)
	if string(data) != "v" {
		t.Fatal(string(data))
	}
	_, e = b.Apply(ctx, "move", packfs.Operation{Path: "/sub", To: "/to"})
	must(t, e)
	_, e = a.Apply(ctx, "delete", packfs.Operation{Path: "/to"})
	status(t, e, 409)
	_, e = a.Apply(ctx, "delete", packfs.Operation{Path: "/to", Recursive: true, ContentsOnly: true})
	must(t, e)
	for _, name := range []string{"/../bad", "/foo//bar", "/bad\\name", "//root", "/a/..", "/bad:C"} {
		_, e = b.Apply(ctx, "create", packfs.Operation{Path: name})
		status(t, e, 400)
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, e := z.Create("../escape")
	must(t, e)
	_, e = w.Write([]byte("no"))
	must(t, e)
	must(t, z.Close())
	u := packfs.Upload{Operation: packfs.Operation{Path: "/to"}, Parts: []packfs.Part{{Kind: "zip", Size: int64(buf.Len()), Digest: packfs.Hash(buf.Bytes())}}}
	tick, e := a.Begin(ctx, u)
	must(t, e)
	must(t, b.Put(ctx, tick, 0, bytes.NewReader(buf.Bytes()), int64(buf.Len())))
	_, e = a.Commit(ctx, tick.ID)
	status(t, e, 400)
	_, e = b.Stat(ctx, "/escape", "")
	status(t, e, 404)
}
func TestSyncKeepsExcludedDescendants(t *testing.T) {
	ctx := t.Context()
	_, writer, reader := nodes(t, 10)
	work := t.TempDir()
	must(t, os.Mkdir(filepath.Join(work, "dir"), 0755))
	for _, file := range []string{"ignored", "obsolete"} {
		must(t, os.WriteFile(filepath.Join(work, "dir", file), []byte(file), 0644))
	}
	_, e := writer.Sync(ctx, work, "/src", packfs.Options{})
	must(t, e)
	opt := packfs.Options{Delete: true, Exclude: func(name string) bool { return name == "dir/ignored" }}
	empty := t.TempDir()
	p, e := reader.Sync(ctx, empty, "/src", opt)
	must(t, e)
	if p.Removed != 1 {
		t.Fatal(p)
	}
	_, e = writer.Stat(ctx, "/src/dir/ignored", "")
	must(t, e)
	opt.Mirror = true
	_, e = writer.Sync(ctx, empty, "/src", opt)
	must(t, e)
	_, e = reader.Stat(ctx, "/src/dir/ignored", "")
	status(t, e, 404)
	opt.Mirror = false
	opt.Pull = true
	p, e = reader.Sync(ctx, work, "/src", opt)
	must(t, e)
	if p.Removed != 1 {
		t.Fatal(p)
	}
	_, e = os.Stat(filepath.Join(work, "dir", "ignored"))
	must(t, e)
}
