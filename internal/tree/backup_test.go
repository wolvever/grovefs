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
	tr := Tree{DB: store.Disk(t.TempDir()), Root: "demo", GroupPages: true, Keep: 42, Cache: NewCache(8 << 20)}
	data := bytes.Repeat([]byte("working copy"), 180000)
	first := putDiskFiles(t, &tr, data)
	recipeKey := verifyDiskFile(t, first, "/a", data)
	if !blocked(recipeKey) {
		t.Fatal("fixture needs a recipe")
	}
	recipe, e := first.recipe(recipeKey)
	ok(t, e)
	ok(t, tr.Snapshot(ctx, packfs.Snapshot{Name: "pin", Revision: first.ID}, false))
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
	if x.ID != current.ID || len(rs) != 42 {
		t.Fatal(x.ID, len(rs))
	}
	replay, e := x.Check("0", "token4", "same")
	ok(t, e)
	if replay == nil || replay.ID != rs[len(rs)-1].ID {
		t.Fatal("lost retry receipt")
	}
	_, e = x.Commit("advance", "")
	ok(t, e)
	if err := restore(tr, raw); !errors.Is(err, Conflict) {
		t.Fatal("accepted stale backup", err)
	}
}

func TestLegacyMetadataBackup(t *testing.T) {
	ctx := t.Context()
	tr := Tree{DB: store.NewSimStore(10), Root: "legacy"}
	id, key := ID(), "pages/"+ID()
	save := func(k, v string) { ok(t, store.Save(ctx, tr.DB, tr.Key(k), []byte(v), "")) }
	save("head", fmt.Sprintf(`{"History":[{"revision":%q}]}`, id))
	save("views/"+id, fmt.Sprintf(`{"revision":%q,"Pages":[{"Max":"/file","Key":%q}]}`, id, key))
	save(key, `[{"path":"/file","size":0}]`)
	var out bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &out))
	tr.DB = store.NewSimStore(11)
	restore := func() error { return tr.RestoreMetadata(ctx, bytes.NewReader(out.Bytes()), int64(out.Len())) }
	ok(t, restore())
	ok(t, tr.Check(ctx))
	x, e := tr.Open(ctx, id)
	ok(t, e)
	_, e = x.Lookup("/file")
	ok(t, e)
	ok(t, tr.DB.Delete(ctx, tr.Key(key)))
	save(key, "broken")
	if e := restore(); e == nil {
		t.Fatal("overwrote conflicting object")
	}
	got, _, e := store.Read(ctx, tr.DB, tr.Key(key))
	ok(t, e)
	if string(got) != "broken" {
		t.Fatal("changed existing object")
	}
}

type headChanged struct {
	store.Store
	reads int
}

func (s *headChanged) Get(ctx context.Context, k string, o, n int64) (io.ReadCloser, string, error) {
	r, tag, e := s.Store.Get(ctx, k, o, n)
	if strings.HasSuffix(k, "/head") {
		s.reads++
		if s.reads > 1 {
			tag = "changed"
		}
	}
	return r, tag, e
}
func TestMetadataBackupConcurrentWrite(t *testing.T) {
	tr := Tree{DB: store.NewSimStore(3), Root: "test"}
	ctx := t.Context()
	_, err := tr.WriteV2(ctx, "/a", "0", "", false, strings.NewReader("file"))
	ok(t, err)
	tr.DB = &headChanged{Store: tr.DB}
	if e := tr.BackupMetadata(ctx, io.Discard); !errors.Is(e, Conflict) {
		t.Fatal(e)
	}
}
