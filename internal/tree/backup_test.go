package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func TestMetadataBackupRoundTrip(t *testing.T) {
	ctx := t.Context()
	tr := Tree{DB: store.Disk(t.TempDir()), Root: "demo", GroupPages: true, Keep: 47, Cache: NewCache(8 << 20)}
	data := bytes.Repeat([]byte("working copy"), 180000)
	first := putDiskFiles(t, &tr, data)
	recipeKey := verifyDiskFile(t, first, "/a", data)
	if !blocked(recipeKey) {
		t.Fatal("fixture needs a recipe")
	}
	recipe, e := first.recipe(recipeKey)
	ok(t, e)
	for i := range 46 {
		x, e := tr.Open(ctx, "")
		ok(t, e)
		if i == 0 {
			for j := range 1200 {
				ok(t, x.Set(Entry{File: packfs.File{Path: fmt.Sprintf("/dir/f%04d", j), Digest: packfs.Hash(nil)}}))
			}
		}
		_, e = x.Commit(fmt.Sprint("token", i), "same")
		ok(t, e)
	}
	current, e := tr.Open(ctx, "")
	ok(t, e)
	if len(current.Head.Blocks) == 0 || len(current.Pages) < 2 {
		t.Fatal("fixture needs history and multiple leaves")
	}
	var out bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &out))
	raw := out.Bytes()
	restore := func(tr Tree, b []byte) error { return tr.RestoreMetadata(ctx, bytes.NewReader(b), int64(len(b))) }
	other := tr
	other.Root = "other"
	if e := restore(other, raw); !errors.Is(e, errMetadata) {
		t.Fatal(e)
	}
	z, e := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	ok(t, e)
	var damaged []byte
	for _, f := range z.File {
		if strings.HasPrefix(f.Name, "uploads/") && f.Name != recipeKey {
			t.Fatal("backup contains payload", f.Name)
		}
		if f.Name == recipeKey {
			damaged = bytes.Clone(raw)
			offset, e := f.DataOffset()
			ok(t, e)
			damaged[offset] ^= 1
		}
	}
	if damaged == nil {
		t.Fatal("missing recipe")
	}
	drop := func(k string) { ok(t, tr.DB.Delete(ctx, tr.Key(k))) }
	// Repair a leaf under a surviving head without changing its version.
	head, tag, e := store.Read(ctx, tr.DB, tr.Key("head"))
	ok(t, e)
	drop(current.Pages[0].Key)
	if tr.Check(ctx) == nil {
		t.Fatal("missing page went undetected")
	}
	ok(t, restore(tr, raw))
	actual, newTag, e := store.Read(ctx, tr.DB, tr.Key("head"))
	ok(t, e)
	if !bytes.Equal(actual, head) || tag != newTag {
		t.Fatal("replaced live head")
	}
	for _, f := range z.File {
		if f.Name != manifestName {
			drop(f.Name)
		}
	}
	noHead := func() {
		t.Helper()
		if _, _, e := store.Read(ctx, tr.DB, tr.Key("head")); !errors.Is(e, Missing) {
			t.Fatal(e)
		}
	}
	if e := restore(tr, damaged); !errors.Is(e, errMetadata) {
		t.Fatal(e)
	}
	noHead()
	payload := recipe.Blocks[0].Key
	p, _, e := store.Read(ctx, tr.DB, tr.Key(payload))
	ok(t, e)
	drop(payload)
	if e := restore(tr, raw); !errors.Is(e, Missing) {
		t.Fatal("accepted absent payload", e)
	}
	noHead()
	ok(t, store.Save(ctx, tr.DB, tr.Key(payload), p, ""))
	ok(t, restore(tr, raw))
	ok(t, restore(tr, raw))
	ok(t, tr.Check(ctx))
	tr.Cache = nil
	old, e := tr.Open(ctx, first.ID)
	ok(t, e)
	verifyDiskFile(t, old, "/a", data)
	x, e := tr.Open(ctx, "")
	ok(t, e)
	rs, e := x.History()
	ok(t, e)
	if x.ID != current.ID || len(rs) != 47 {
		t.Fatal(x.ID, len(rs))
	}
	replay, e := x.Check("0", "token0", "same")
	ok(t, e)
	if replay == nil || replay.ID != rs[len(rs)-2].ID {
		t.Fatal("lost retry receipt")
	}
	_, e = x.Commit("advance", "")
	ok(t, e)
	if err := restore(tr, raw); !errors.Is(err, Conflict) {
		t.Fatal("accepted stale backup", err)
	}
}

type headChanged struct {
	store.Store
	reads    int
	rollback []byte
}

func (s *headChanged) Get(ctx context.Context, k string, o, n int64) (io.ReadCloser, string, error) {
	r, tag, e := s.Store.Get(ctx, k, o, n)
	if strings.HasSuffix(k, "/head") {
		s.reads++
		if s.reads > 1 {
			if e == nil && s.rollback != nil {
				return io.NopCloser(bytes.NewReader(s.rollback)), tag, r.Close()
			}
			tag = "changed"
		}
	}
	return r, tag, e
}
func TestMetadataBackupConcurrentWrite(t *testing.T) {
	tr := Tree{DB: store.NewSimStore(3), Root: "test"}
	ctx := t.Context()
	_, err := tr.WriteContent(ctx, "/a", "0", "", false, strings.NewReader("file"))
	ok(t, err)
	tr.DB = &headChanged{Store: tr.DB}
	if e := tr.BackupMetadata(ctx, io.Discard); !errors.Is(e, Conflict) {
		t.Fatal(e)
	}
}

func TestBackupRelocationRequiresSameLogicalRoot(t *testing.T) {
	ctx := t.Context()
	db := store.Disk(t.TempDir())
	id := packfs.Hash([]byte("/project"))
	src := Tree{DB: db, Root: "old/v1/" + id, Keep: 2}
	dst := src
	dst.Root = "new/v1/" + id
	rev, e := src.WriteContent(ctx, "/file", "0", "initial", false, strings.NewReader("portable"))
	ok(t, e)
	var b bytes.Buffer
	ok(t, src.BackupMetadata(ctx, &b))
	restore := func(tr Tree, from string) error {
		return tr.RestoreMetadataFrom(ctx, bytes.NewReader(b.Bytes()), int64(b.Len()), from)
	}
	for _, from := range []string{"", "wrong", "../old", "new/v1"} {
		if err := restore(dst, from); !errors.Is(err, errMetadata) {
			t.Fatal("expected source mismatch", from, err)
		}
	}
	other := dst
	other.Root = "new/v1/" + packfs.Hash([]byte("/other"))
	if !errors.Is(restore(other, "old/v1"), errMetadata) {
		t.Fatal("wrong logical root")
	}
	if e := restore(dst, "old/v1"); !errors.Is(e, Missing) {
		t.Fatal("missing payload", e)
	}
	if _, _, e := store.Read(ctx, db, dst.Key("head")); !errors.Is(e, Missing) {
		t.Fatal("published without payload")
	}
	x, e := src.Open(ctx, rev.ID)
	ok(t, e)
	file, e := x.Lookup("/file")
	ok(t, e)
	for _, part := range file.Data {
		data, _, e := store.Read(ctx, db, src.Key(part.Key))
		ok(t, e)
		ok(t, store.Save(ctx, db, dst.Key(part.Key), data, ""))
	}
	ok(t, restore(dst, "old/v1"))
	ok(t, dst.Check(ctx))
	y, e := dst.Open(ctx, rev.ID)
	ok(t, e)
	v, e := y.Lookup("/file")
	ok(t, e)
	var out bytes.Buffer
	ok(t, y.File(&out, v))
	if out.String() != "portable" {
		t.Fatal("changed contents")
	}
}

// The final GET returns a complete older head with the original condition.
// An unchanged opaque tag alone cannot certify unchanged head bytes.
func TestMaintenanceHeadRollback(t *testing.T) {
	ctx := t.Context()
	tr := Tree{DB: store.NewSimStore(45), Root: "test"}
	one, err := tr.WriteContent(ctx, "/a", "0", "first", false, strings.NewReader("old"))
	ok(t, err)
	raw, _, err := store.Read(ctx, tr.DB, tr.Key("head"))
	ok(t, err)
	_, err = tr.WriteContent(ctx, "/a", one.ID, "second", false, strings.NewReader("new"))
	ok(t, err)
	for name, run := range map[string]func(Tree) error{
		"check":  func(r Tree) error { return r.Check(ctx) },
		"verify": func(r Tree) error { return r.CheckContent(ctx) },
		"backup": func(r Tree) error { return r.BackupMetadata(ctx, io.Discard) },
	} {
		reader := tr
		db := &headChanged{Store: tr.DB, rollback: raw}
		reader.DB = db
		if err := run(reader); !errors.Is(err, Conflict) || db.reads != 2 {
			t.Errorf("%s accepted changed head or used extra reads: %v, %d", name, err, db.reads)
		}
	}
}

// Valid adjacent parents and matching views can still form a cycle at
// the retention boundary. The older revision must never point to the tip.
func TestRetainedParentCycle(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(45)
	tr := Tree{DB: db, Root: "test", Keep: 2}
	base := "0"
	for _, v := range []string{"expired", "older", "tip"} {
		r, err := tr.WriteContent(ctx, "/a", base, v, false, strings.NewReader(v))
		ok(t, err)
		base = r.ID
	}
	ok(t, tr.CheckContent(ctx))
	tx, err := tr.Open(ctx, "")
	ok(t, err)
	old := &tx.Head.History[1]
	key := tr.Key("views/" + old.ID)
	data, tag, err := store.Read(ctx, db, key)
	ok(t, err)
	var view View
	ok(t, decodeView(data, old.ID, &view))
	view.Parent, old.Parent = base, base
	ok(t, store.Save(ctx, db, key, encodeView(view), tag))
	ok(t, store.Save(ctx, db, tr.Key("head"), encodeHead(tx.Head), tx.tag))
	before := db.Puts
	if err := tr.CheckContent(ctx); !IsMetadataError(err) {
		t.Errorf("check accepted cycle: %v", err)
	}
	if err := tr.BackupMetadata(ctx, io.Discard); !IsMetadataError(err) {
		t.Errorf("backup accepted cycle: %v", err)
	}
	if _, err := tr.Collect(ctx, db.Now()); !IsMetadataError(err) || db.Puts != before {
		t.Errorf("collection advanced cyclic history: %v", err)
	}
}
