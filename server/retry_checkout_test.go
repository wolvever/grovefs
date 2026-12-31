package server

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

func TestPullCaseOnlyRename(t *testing.T) {
	ctx := t.Context()
	_, w, c := nodes(t, 8)
	_, err := w.Seed(ctx, map[string][]byte{"Readme": []byte("hello")})
	must(t, err)
	dst := t.TempDir()
	opt := packfs.Options{Pull: true, Delete: true, CacheDir: t.TempDir()}
	_, err = c.Sync(ctx, dst, "/", opt)
	must(t, err)
	_, err = w.Apply(ctx, "move", packfs.Operation{Path: "/Readme", To: "/README"})
	must(t, err)
	_, err = c.Sync(ctx, dst, "/", opt)
	must(t, err)
	b, err := os.ReadFile(filepath.Join(dst, "README"))
	must(t, err)
	if string(b) != "hello" {
		t.Error("successful case-only pull lost file")
	}
}

// Fail the first publication after the view exists, leaving an empty
// head and an unreachable view. A retry must still work on another node.
type interruptFirst struct {
	store.Store
	failed, view bool
}

func (f *interruptFirst) Put(ctx context.Context, k string, r io.Reader, n int64, tag string) error {
	if strings.Contains(k, "/views/") {
		f.view = true
	}
	if strings.HasSuffix(k, "/head") && f.view && !f.failed {
		f.failed = true
		return errors.New("head write interrupted")
	}
	return f.Store.Put(ctx, k, r, n, tag)
}
func TestRetryInterruptedFirstPublish(t *testing.T) {
	ctx := t.Context()
	db := &interruptFirst{Store: store.Disk(t.TempDir())}
	tr := tree.Tree{DB: db, Root: "demo", Keep: 20}
	write := func() (packfs.Revision, error) {
		return tr.WriteContent(ctx, "/a", "0", "tok", false, strings.NewReader("abc"))
	}
	if _, e := write(); e == nil || !db.failed {
		t.Fatal("expected interrupted publication")
	}
	tr.Cache = tree.NewCache(1 << 20)
	r, e := write()
	must(t, e)
	again, e := write()
	must(t, e)
	if r.ID != again.ID {
		t.Fatal("retry changed revision")
	}
	must(t, tr.Check(ctx))
}
func TestCheckoutRetainedRevision(t *testing.T) {
	ctx := t.Context()
	_, w, c := nodes(t, 2)
	rev, e := w.Seed(ctx, map[string][]byte{"a": []byte("original")})
	must(t, e)
	_, e = w.Mkdir(ctx, "/b", rev.ID, "")
	must(t, e)
	info, id, e := c.StatWithRevision(ctx, "/a", rev.ID)
	must(t, e)
	dst := filepath.Join(t.TempDir(), "a")
	_, e = c.CheckoutFile(ctx, info, id, dst, false)
	must(t, e)
	b, e := os.ReadFile(dst)
	must(t, e)
	if string(b) != "original" {
		t.Fatal("unexpected bytes from retained revision")
	}
}
func TestPullRenamedFolder(t *testing.T) {
	ctx := t.Context()
	_, w, c := nodes(t, 8)
	_, e := w.Seed(ctx, map[string][]byte{"Src/a": []byte("keep"), "Src/b": []byte("drop")})
	must(t, e)
	dst := t.TempDir()
	opt := packfs.Options{Pull: true, Delete: true}
	_, e = c.Sync(ctx, dst, "/", opt)
	must(t, e)
	_, e = w.Apply(ctx, "move", packfs.Operation{Path: "/Src", To: "/src"})
	must(t, e)
	_, e = w.Apply(ctx, "delete", packfs.Operation{Path: "/src/b"})
	must(t, e)
	_, e = c.Sync(ctx, dst, "/", opt)
	must(t, e)
	list, e := os.ReadDir(dst)
	must(t, e)
	if len(list) != 1 || list[0].Name() != "src" {
		t.Fatal(list)
	}
	b, e := os.ReadFile(filepath.Join(dst, "src", "a"))
	must(t, e)
	if string(b) != "keep" {
		t.Fatal("wrong content")
	}
	plan, e := c.Sync(ctx, dst, "/", opt)
	must(t, e)
	if plan.Added+plan.Removed != 0 {
		t.Fatal(plan)
	}
}

type finishBarrier struct {
	store.Store
	arrivals chan struct{}
	n        atomic.Int64
}

func (f *finishBarrier) Put(ctx context.Context, k string, r io.Reader, n int64, tag string) error {
	if strings.HasSuffix(k, "/head") {
		switch f.n.Add(1) {
		case 1:
			select {
			case <-f.arrivals:
			case <-time.After(5 * time.Second):
				return errors.New("second commit did not arrive")
			}
		case 2:
			close(f.arrivals)
		}
	}
	return f.Store.Put(ctx, k, r, n, tag)
}
func TestConcurrentFinishSameTicket(t *testing.T) {
	ctx := t.Context()
	db := &finishBarrier{Store: store.Disk(t.TempDir())}
	tr := tree.Tree{DB: db, Root: "test", Keep: 10}
	db.n.Store(3)
	base, err := tr.WriteContent(ctx, "/a", "0", "first", false, strings.NewReader("a"))
	must(t, err)
	db.n.Store(0)
	db.arrivals = make(chan struct{})
	tick, e := tr.Begin(ctx, packfs.Upload{Operation: packfs.Operation{Path: "/", Token: "same", Base: base.ID}, Dirs: []string{"/demo"}})
	must(t, e)
	var wg sync.WaitGroup
	ids := make(chan string, 2)
	for range 2 {
		wg.Go(func() {
			r, e := tr.Finish(ctx, tick.ID)
			ids <- r.ID
			if e != nil {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	r, e := tr.Finish(ctx, tick.ID)
	must(t, e)
	if r.ID != <-ids || r.ID != <-ids {
		t.Fatal("inconsistent receipts")
	}
}

func TestRetryBatchRemoval(t *testing.T) {
	ctx := t.Context()
	_, c, _ := nodes(t, 1)
	rev, e := c.Seed(ctx, map[string][]byte{"f": []byte("original")})
	must(t, e)
	in := packfs.Batch{Base: rev.ID, Token: packfs.Token(), Changes: []packfs.Edit{{Op: "remove", Path: "/f"}}}
	r, e := c.ApplyBatch(ctx, in)
	must(t, e)
	again, e := c.ApplyBatch(ctx, in)
	if e != nil || again.ID != r.ID {
		t.Errorf("delete replay=%+v error=%v", again, e)
	}
}

func TestBatchRejectDirectoryAndMissing(t *testing.T) {
	ctx := t.Context()
	_, w, c := nodes(t, 8)
	rev, e := w.Seed(ctx, map[string][]byte{"src/f": []byte("keep")})
	must(t, e)
	for _, name := range []string{"/src", "/missing"} {
		_, e = c.ApplyBatch(ctx, packfs.Batch{Base: rev.ID, Changes: []packfs.Edit{{Op: "remove", Path: name}}})
		if e == nil {
			t.Fatalf("accepted %s", name)
		}
	}
	_, id, e := w.StatWithRevision(ctx, "/src/f")
	must(t, e)
	if id != rev.ID {
		t.Fatal("invalid batch advanced head")
	}
}

func TestNoClobberCaseAlias(t *testing.T) {
	ctx := t.Context()
	_, w, c := nodes(t, 3)
	dst := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dst, "README"), []byte("local"), 0600))
	if _, e := os.Stat(filepath.Join(dst, "readme")); os.IsNotExist(e) {
		t.Skip("case-sensitive volume")
	}
	_, e := w.Seed(ctx, map[string][]byte{"readme": []byte("remote")})
	must(t, e)
	_, e = c.Sync(ctx, dst, "/", packfs.Options{Pull: true, NoClobber: true})
	if !errors.Is(e, os.ErrExist) {
		t.Fatal(e)
	}
	data, e := os.ReadFile(filepath.Join(dst, "README"))
	must(t, e)
	if string(data) != "local" {
		t.Fatal("overwrote local file")
	}
}

func TestLostFirstCommitReply(t *testing.T) {
	ctx := t.Context()
	db := &lostHeadReply{Store: store.Disk(t.TempDir())}
	tr := &tree.Tree{Root: "lost-reply", DB: db, Keep: 8}
	data := func() io.Reader { return strings.NewReader("bytes") }
	r, err := tr.WriteContent(ctx, "/a", "0", "same", false, data())
	if err == nil || r.ID != "" || !db.failed {
		t.Fatalf("unexpected commit result %+v %v", r, err)
	}
	retry, err := tr.WriteContent(ctx, "/a", "0", "same", false, data())
	must(t, err)
	h, err := tr.Open(ctx, "")
	must(t, err)
	if h.ID != retry.ID || len(h.Head.History) != 1 {
		t.Fatal(h.Head)
	}
	if _, err := tr.WriteContent(ctx, "/a", "0", "same", false, strings.NewReader("other")); !errors.Is(err, tree.Conflict) {
		t.Fatalf("unexpected token conflict %v", err)
	}
}

type lostHeadReply struct {
	store.Store
	failed bool
}

func (db *lostHeadReply) Put(ctx context.Context, k string, r io.Reader, n int64, tag string) error {
	if err := db.Store.Put(ctx, k, r, n, tag); err != nil {
		return err
	}
	if strings.HasSuffix(k, "/head") && tag != "" && !db.failed {
		db.failed = true
		return io.ErrUnexpectedEOF
	}
	return nil
}

type failedContent struct{ store.Store }

func (db failedContent) Put(ctx context.Context, key string, r io.Reader, n int64, match string) error {
	if strings.Contains(key, "/uploads/") {
		return io.ErrShortWrite
	}
	return db.Store.Put(ctx, key, r, n, match)
}
func TestContentFailureDoesNotPublish(t *testing.T) {
	ctx := t.Context()
	disk := store.Disk(t.TempDir())
	tr := tree.Tree{Root: "write", DB: failedContent{disk}}
	_, e := tr.WriteContent(ctx, "/a", "0", "", false, strings.NewReader("a"))
	if !errors.Is(e, io.ErrShortWrite) {
		t.Fatal(e)
	}
	empty, e := tr.Open(ctx, "")
	must(t, e)
	if empty.ID != "0" || len(empty.Head.History) != 0 {
		t.Fatal("published failed content")
	}
	tr.DB = disk
	_, e = tr.WriteContent(ctx, "/a", "0", "", false, strings.NewReader("a"))
	must(t, e)
	must(t, tr.Check(ctx))
}
