package server

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSnapshotAcrossServers(t *testing.T) {
	t.Setenv("PACKFS_API_VERSION", "v1")
	s, c, d := nodes(t, 1)
	exerciseSnapshot(t, c, d, s.Tree("/apps/demo"), nil)
}

func exerciseSnapshot(t *testing.T, c, d *packfs.Client, tr *tree.Tree, m *cloudStore) {
	ctx := t.Context()
	dir := t.TempDir()
	for _, name := range []string{"source", "same"} {
		must(t, os.WriteFile(filepath.Join(dir, name), []byte("original"), 0600))
	}
	report := func(phase string, start time.Time) {
		if m != nil {
			m.report(t, phase, start)
		}
	}
	start := time.Now()
	first, e := c.Sync(ctx, dir, "/", packfs.Options{ReuseFiles: true})
	must(t, e)
	if first.Reused != 1 || first.Sent == 0 {
		t.Fatal(first)
	}
	report("first", start)
	if m != nil {
		if db, ok := m.Store.(*store.S3); ok {
			key := tr.Key("head")
			v, e := db.Client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &db.Bucket, Key: &key})
			must(t, e)
			if v.VersionId != nil && *v.VersionId != "" && *v.VersionId != "null" {
				t.Fatal("expected unversioned test bucket")
			}
		}
	}
	start = time.Now()
	snap, e := d.CreateSnapshot(ctx, "stable", first.Revision)
	must(t, e)
	report("snapshot", start)
	if again, e := c.CreateSnapshot(ctx, "stable", first.Revision); e != nil || again != snap {
		t.Fatal("retry", again, e)
	}
	must(t, os.Rename(filepath.Join(dir, "source"), filepath.Join(dir, "moved")))
	start = time.Now()
	after, e := d.Sync(ctx, dir, "/", packfs.Options{Delete: true, ReuseFiles: true})
	must(t, e)
	if after.Sent != 0 || after.Reused != 1 || after.Removed != 1 {
		t.Fatal(after)
	}
	report("rename", start)
	start = time.Now()
	_, e = d.CreateSnapshot(ctx, "stable", after.Revision)
	status(t, e, 409)
	status(t, c.DeleteSnapshot(ctx, "stable", after.Revision), 409)
	refs, e := c.Snapshots(ctx)
	must(t, e)
	if len(refs) != 1 || refs[0] != snap {
		t.Fatal(refs)
	}
	_, e = d.Apply(ctx, "delete", packfs.Operation{Path: "/", Recursive: true, ContentsOnly: true})
	must(t, e)
	now := time.Now().Add(4 * time.Hour)
	for _, n := range []int{0, 48} {
		_, e = tr.Collect(ctx, now.Add(time.Duration(n)*time.Hour))
		must(t, e)
	}
	var out bytes.Buffer
	must(t, d.Download(ctx, "/source", first.Revision, false, &out))
	if out.String() != "original" {
		t.Fatal("lost snapshot")
	}
	if m == nil {
		h, err := c.FileHistory(ctx, "/source", first.Revision, 2)
		must(t, err)
		if h.Truncated || len(h.Changes) != 1 || h.Changes[0].Action != "created" {
			t.Fatal(h)
		}
	}
	_, e = d.Revision(ctx, after.Revision)
	status(t, e, 404)
	report("verify", start)
	start = time.Now()
	restore, e := d.Apply(ctx, "copy", packfs.Operation{Path: "/", To: "/", Overwrite: true, Revision: first.Revision})
	must(t, e)
	report("restore", start)
	start = time.Now()
	if restore.ID == first.Revision || restore.Parent == first.Revision {
		t.Fatal(restore)
	}
	must(t, c.DeleteSnapshot(ctx, "stable", first.Revision))
	must(t, d.DeleteSnapshot(ctx, "stable", first.Revision))
	_, e = d.Revision(ctx, first.Revision)
	status(t, e, 404)
	out.Reset()
	must(t, c.Download(ctx, "/same", restore.ID, false, &out))
	if out.String() != "original" {
		t.Fatal("lost copy")
	}
	// Simulate loss only within this disposable test root. Recovery uses
	// the exact saved record and cannot replace a concurrent publication.
	report("unpin", start)
	start = time.Now()
	must(t, tr.Check(ctx))
	head, _, e := store.Read(ctx, tr.DB, tr.Key("head"))
	must(t, e)
	must(t, tr.DB.Delete(ctx, tr.Key("head")))
	if n, err := tr.Collect(ctx, now); n != 0 || !errors.Is(err, store.Missing) {
		t.Fatal(n, err)
	}
	must(t, tr.RestoreHead(ctx, head))
	if !errors.Is(tr.RestoreHead(ctx, head), store.Conflict) {
		t.Fatal("replaced an existing head")
	}
	must(t, tr.Check(ctx))
	out.Reset()
	must(t, c.Download(ctx, "/same", restore.ID, false, &out))
	if out.String() != "original" {
		t.Fatal("lost recovered file")
	}
	report("recovery", start)
}

func TestGuardAndReuse(t *testing.T) {
	_, a, b := nodes(t, 12)
	ctx := t.Context()
	dir := t.TempDir()
	write := func(name, data string) { must(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0600)) }
	write("a", "initial")
	first, e := a.Sync(ctx, dir, "/", packfs.Options{})
	must(t, e)
	write("a", "A")
	second, e := b.SyncChanges(ctx, dir, "/", []string{"a"}, packfs.Options{Base: first.Revision})
	must(t, e)
	write("b", "B")
	strict := packfs.Options{Base: first.Revision}
	_, e = a.SyncChanges(ctx, dir, "/", []string{"b"}, strict)
	status(t, e, 409)
	op := packfs.Options{Base: first.Revision, Token: packfs.Token(), Paths: true}
	third, e := a.SyncChanges(ctx, dir, "/", []string{"b"}, op)
	must(t, e)
	retry, e := b.SyncChanges(ctx, dir, "/", []string{"b"}, op)
	must(t, e)
	if retry.Revision != third.Revision {
		t.Fatal("lost retry")
	}
	write("a", "bad")
	_, e = a.SyncChanges(ctx, dir, "/", []string{"a"}, packfs.Options{Paths: true, Base: first.Revision})
	var conflict *packfs.PathConflict
	if !errors.As(e, &conflict) || conflict.Paths[0] != "/a" || conflict.Head != third.Revision || conflict.Base != first.Revision {
		t.Fatal(e)
	}
	h, e := a.Revision(ctx, third.Revision)
	must(t, e)
	if h.Parent != second.Revision {
		t.Fatal(h)
	}
	for key, want := range map[string]string{"/a": "A", "/b": "B"} {
		var out bytes.Buffer
		must(t, b.Download(ctx, key, "", false, &out))
		if out.String() != want {
			t.Fatal(key)
		}
	}
	u := packfs.Upload{Operation: packfs.Operation{Path: "/", Base: third.Revision}, Copies: []packfs.FileCopy{{From: "/b", Path: "/c", Digest: packfs.Hash([]byte("forged"))}}}
	ticket, e := a.Begin(ctx, u)
	must(t, e)
	_, e = b.Commit(ctx, ticket.ID)
	status(t, e, 409)
	u.Overwrite = true
	u.Paths = true
	_, e = a.Begin(ctx, u)
	status(t, e, 400)
}

func TestPathDiffReads(t *testing.T) {
	ctx := t.Context()
	meter := &cloudStore{Store: &scratchObjects{}}
	tr := tree.Tree{DB: meter, Root: "bench", Keep: 2}
	x, e := tr.Open(ctx, "")
	must(t, e)
	n := 4096
	if os.Getenv("PACKFS_INDEX_BENCH") == "1" {
		n = 65536
	}
	for j := range n {
		must(t, x.Set(tree.Entry{File: packfs.File{Path: fmt.Sprintf("/other/%06d", j), Digest: packfs.Hash(nil)}}))
	}
	must(t, x.Set(tree.Entry{File: packfs.File{Path: "/wanted/note", Digest: packfs.Hash(nil)}}))
	first, e := x.Commit(packfs.Token(), "")
	must(t, e)
	x, e = tr.Open(ctx, "")
	must(t, e)
	for j := range n / 1024 {
		must(t, x.Set(tree.Entry{File: packfs.File{Path: fmt.Sprintf("/other/%06d", j*1024+9), Digest: packfs.Hash([]byte("change"))}}))
	}
	second, e := x.Commit(packfs.Token(), "")
	must(t, e)
	meter.report(t, "setup", time.Now())
	for _, name := range []string{"/wanted", "/"} {
		start := time.Now()
		v, e := tr.Changes(ctx, name, first.ID, second.ID)
		must(t, e)
		if name == "/wanted" && (len(v.Files) != 0 || meter.gets.Load() != 3) || name == "/" && len(v.Files) != n/1024 {
			t.Fatal(name, len(v.Files), meter.gets.Load())
		}
		meter.report(t, "diff"+name, start)
	}
}

func TestStrictPathsAndRootReplacement(t *testing.T) {
	_, c, d := nodes(t, 8)
	ctx := t.Context()
	dir := t.TempDir()
	f := filepath.Join(dir, "child")
	must(t, os.WriteFile(f, []byte("same"), 0600))
	_, e := c.Sync(ctx, f, "/dst", packfs.Options{})
	must(t, e)
	_, e = d.Sync(ctx, dir, "/dst", packfs.Options{Overwrite: true, ReuseFiles: true})
	must(t, e)
	v, e := c.Stat(ctx, "/dst/child", "")
	must(t, e)
	if v.Digest != packfs.Hash([]byte("same")) {
		t.Fatal(v)
	}
	root, e := d.Apply(ctx, "create", packfs.Operation{Directory: true, Path: "/empty"})
	must(t, e)
	u := packfs.Upload{Operation: packfs.Operation{Path: "/", Base: root.ID}, Paths: true, Remove: []string{"/empty"}}
	ticket, e := c.Begin(ctx, u)
	must(t, e)
	_, e = d.Commit(ctx, ticket.ID)
	status(t, e, 400)
	if _, e = c.Stat(ctx, "/empty", ""); e != nil {
		t.Fatal(e)
	}
	must(t, os.Mkdir(filepath.Join(dir, "dst"), 0700))
	must(t, os.WriteFile(filepath.Join(dir, "dst", "next"), []byte("next"), 0600))
	_, e = d.Apply(ctx, "delete", packfs.Operation{Path: "/dst", Recursive: true})
	must(t, e)
	_, e = c.SyncChanges(ctx, dir, "/", []string{"dst/next"}, packfs.Options{Base: root.ID, Paths: true})
	var clash *packfs.PathConflict
	if !errors.As(e, &clash) || clash.Paths[0] != "/dst" {
		t.Fatal(e)
	}
	_, e = d.SyncChanges(ctx, dir, "/", []string{"child"}, packfs.Options{Base: "0", Paths: true})
	must(t, e)
	_, e = c.SyncChanges(ctx, dir, "/", []string{"child"}, packfs.Options{Base: "0", Paths: true})
	status(t, e, 409)
}

func TestPrefixDiffAcrossPages(t *testing.T) {
	_, c, d := nodes(t, 8)
	ctx := t.Context()
	edits := []packfs.Edit{{Op: "mkdir", Path: "/a"}}
	content := "before"
	for i := range 600 {
		edits = append(edits, packfs.Edit{Op: "write", Path: fmt.Sprintf("/a.%04d", i), Content: &content})
	}
	edits = append(edits, packfs.Edit{Op: "write", Path: "/a/b", Content: &content})
	first, e := c.ApplyBatch(ctx, packfs.Batch{Base: "0", Changes: edits})
	must(t, e)
	after := "after"
	_, e = d.ApplyBatch(ctx, packfs.Batch{Base: first.ID, Changes: []packfs.Edit{{Op: "write", Path: "/a.0001", Content: &after}, {Op: "write", Path: "/a/b", Content: &after}}})
	must(t, e)
	v, e := c.Changes(ctx, "/a", first.ID, "")
	must(t, e)
	if len(v.Files) != 1 || v.Files[0].Path != "/a/b" {
		t.Fatal(v)
	}
}
