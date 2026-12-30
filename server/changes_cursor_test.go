package server

import (
	"fmt"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
	"slices"
	"testing"
)

func TestChangePagesMixed(t *testing.T) {
	ctx := t.Context()
	tr, c, db, _ := measuredClient(t)
	base, e := c.Mkdir(ctx, "/a", "0", "")
	must(t, e)
	rev := publishEmptyFiles(t, tr, 4200)
	db.reads.Store(0)
	page, e := c.ChangesPage(ctx, "/a", base.ID, rev, "", 1)
	must(t, e)
	if len(page.Files) != 1 || page.Next == "" || db.reads.Load() > 4 {
		t.Fatal(page, db.reads.Load())
	}
	var ops []packfs.RevisionOperation
	var want []string
	for i := 0; i < 4200; i += 7 {
		n := fmt.Sprintf("/a/f%06d", i)
		op := "delete"
		if i%2 == 0 {
			n += "b"
			op = "create"
		}
		want = append(want, n)
		ops = append(ops, packfs.RevisionOperation{Op: op, Path: n})
	}
	ops = append(ops, packfs.RevisionOperation{Op: "create", Path: "/a.txt"})
	next, e := c.Publish(ctx, rev, packfs.Token(), packfs.RevisionRequest{Operations: ops})
	must(t, e)
	for _, limit := range []int{49, 100, 600, 1000} {
		var got []string
		cursor := ""
		for {
			p, e := c.ChangesPage(ctx, "/a", rev, next.ID, cursor, limit)
			must(t, e)
			names := p.Removed
			for _, f := range p.Files {
				names = append(names, f.Path)
			}
			if len(names) > limit || len(names) == 0 || len(got)+len(names) > len(want) {
				t.Fatal(len(names))
			}
			slices.Sort(names)
			got = append(got, names...)
			cursor = p.Next
			if cursor == "" {
				break
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("limit %d returned wrong changes", limit)
		}
	}
}

func TestRemoveAcrossPages(t *testing.T) {
	ctx := t.Context()
	for _, n := range []int{0, 3000} {
		tr, _, _, _ := measuredClient(t)
		x, e := tr.Open(ctx, "")
		must(t, e)
		add := func(x *tree.Tx, p string) {
			must(t, x.Set(tree.Entry{File: packfs.File{Path: p, Digest: packfs.Hash(nil)}}))
		}
		add(x, "/a.txt")
		for i := range 1600 {
			add(x, fmt.Sprintf("/a/d/%04d", i))
		}
		for i := range n {
			add(x, fmt.Sprintf("/b/%04d", i))
		}
		base, e := x.Commit("", "")
		must(t, e)
		y, e := tr.Open(ctx, "")
		must(t, e)
		add(y, "/a/new")
		add(y, "/a2")
		must(t, y.Remove("/a", true, false))
		add(y, "/a/again")
		_, e = y.Commit("", "")
		must(t, e)
		z, e := tr.Open(ctx, "")
		must(t, e)
		dirs := 1
		if n > 0 {
			dirs++
		}
		if z.Counts.Files != n+3 || z.Counts.Directories != dirs {
			t.Fatal(z.Counts)
		}
		_, e = z.Lookup("/a.txt")
		must(t, e)
		_, e = z.Lookup("/a/again")
		must(t, e)
		old, e := tr.Open(ctx, base.ID)
		must(t, e)
		_, e = old.Lookup("/a/d/0100")
		must(t, e)
		must(t, z.Remove("/", true, true))
		add(z, "/new")
		_, e = z.Commit("", "")
		must(t, e)
		z, e = tr.Open(ctx, "")
		must(t, e)
		if z.Counts.Files != 1 || z.Counts.Directories != 0 {
			t.Fatal(z.Counts)
		}
		must(t, tr.Check(ctx))
	}
}
func TestNamedDeleteMixed(t *testing.T) {
	ctx := t.Context()
	_, c, _, req := measuredClient(t)
	files := map[string][]byte{"zz/f": []byte("keep")}
	var names []string
	for i := range 80 {
		n := fmt.Sprintf("a%03d", i)
		files[n] = []byte("text")
		if i < 24 {
			names = append(names, n)
		}
	}
	rev, e := c.Seed(ctx, files)
	must(t, e)
	dir := t.TempDir()
	opts := packfs.Options{Base: rev.ID, Delete: true}
	if _, e = c.SyncChanges(ctx, dir, "/", append(names, "zz"), opts); e == nil {
		t.Fatal("removed directory")
	}
	req.Store(0)
	p, e := c.SyncChanges(ctx, dir, "/", append(names, "a079", "missing"), opts)
	must(t, e)
	if p.Removed != 25 || req.Load() > 5 {
		t.Fatal(p, req.Load())
	}
	_, e = c.Stat(ctx, "/zz/f", p.Revision)
	must(t, e)
}
