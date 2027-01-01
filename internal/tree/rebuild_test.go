package tree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func replayFixture(t *testing.T, db store.Store) (Tree, string) {
	t.Helper()
	ctx := t.Context()
	tr := Tree{Root: "test/" + api.Hash([]byte("app")), DB: db, GroupPages: true, Recoverable: true,
		SourceDB: store.NewSimStore(13), SourceZIPs: map[string]string{}}
	first := storedSource(t, "base")
	sum := api.Hash(first)
	tr.SourceZIPs[sum] = "legacy/base.zip"
	ok(t, store.Save(ctx, tr.SourceDB, tr.SourceZIPs[sum], first, ""))
	r, err := tr.LinkZIP(ctx, "0", sum)
	ok(t, err)
	tr.Recoverable = false
	return tr, r.ID
}

// Copy just the uploads that survive loss of all metadata and backups.
func replayTarget(t *testing.T, src Tree) (Tree, *store.SimStore) {
	t.Helper()
	ctx := t.Context()
	db := store.NewSimStore(14)
	ok(t, src.DB.Walk(ctx, src.Key("uploads/"), func(key string, _ time.Time) error {
		if blocked(key) || strings.HasSuffix(key, "/plan") {
			return nil
		}
		raw, _, err := store.Read(ctx, src.DB, key)
		if err != nil {
			return err
		}
		return store.Save(ctx, db, key, raw, "")
	}))
	src.DB = db
	return src, db
}

func TestRebuildRetainedHistory(t *testing.T) {
	ctx := t.Context()
	src, tip := replayFixture(t, store.NewSimStore(12))
	for i := range historyEntries + 2 {
		value := fmt.Sprint(i)
		r, err := src.WriteContent(ctx, "/main", tip, value, false, strings.NewReader(value))
		ok(t, err)
		tip = r.ID
	}
	want, err := src.History(ctx)
	ok(t, err)
	dst, db := replayTarget(t, src)
	// Ignore disconnected uploads, including newer objects from losing writers.
	ok(t, store.Save(ctx, db, dst.Key(partKey(ID(), 0)), []byte("unrelated"), ""))
	ok(t, dst.Rebuild(ctx, tip, ""))
	got, err := dst.History(ctx)
	ok(t, err)
	if !slices.Equal(got, want) || len(got) != historyEntries+3 {
		t.Fatal("lost revision or retry receipt")
	}
	for i, r := range got {
		x, err := dst.Open(ctx, r.ID)
		ok(t, err)
		expected := fmt.Sprint(len(got) - i - 2)
		if i == len(got)-1 {
			expected = "base"
		}
		verifyDiskFile(t, x, "/main", []byte(expected))
	}
	puts := db.Puts
	if err := dst.Rebuild(ctx, tip, ""); !errors.Is(err, Conflict) || db.Puts != puts {
		t.Fatal("accepted an existing head", err)
	}
	r, err := dst.WriteContent(ctx, "/main", got[0].Parent, got[0].Token, false, strings.NewReader(got[0].Token))
	ok(t, err)
	if r.ID != tip || db.Puts != puts {
		t.Fatal("retry published a second revision")
	}
	ok(t, dst.CheckContent(ctx))
}

func TestRebuildExplicitBase(t *testing.T) {
	ctx := t.Context()
	src, first := replayFixture(t, store.NewSimStore(12))
	next := storedSource(t, "replacement")
	sum := api.Hash(next)
	src.SourceZIPs[sum] = "legacy/next.zip"
	ok(t, store.Save(ctx, src.SourceDB, src.SourceZIPs[sum], next, ""))
	base, err := src.LinkZIP(ctx, first, sum)
	ok(t, err)
	tip, err := src.WriteContent(ctx, "/other", base.ID, "extra", false, strings.NewReader("extra"))
	ok(t, err)
	dst, db := replayTarget(t, src)
	dst.Keep = 2
	puts := db.Puts
	for _, stop := range []string{"", first, tip.ID, "invalid", ID()} {
		if err := dst.Rebuild(ctx, tip.ID, stop); err == nil || db.Puts != puts {
			t.Fatal("accepted invalid or overlong chain", stop, err)
		}
	}
	ok(t, src.SourceDB.Delete(ctx, "legacy/base.zip"))
	ok(t, dst.Rebuild(ctx, tip.ID, base.ID))
	got, err := dst.History(ctx)
	ok(t, err)
	if len(got) != 2 || got[1].Revision != base || got[0].Revision != tip {
		t.Fatal("wrong chain after restart at full ZIP")
	}
	x, err := dst.Open(ctx, tip.ID)
	ok(t, err)
	verifyDiskFile(t, x, "/main", []byte("replacement"))
	verifyDiskFile(t, x, "/other", []byte("extra"))
}

type interruptedRebuild struct {
	store.Store
	writes int
}

func (db *interruptedRebuild) Put(ctx context.Context, k string, r io.Reader, n int64, match string) error {
	db.writes++
	if db.writes == 2 {
		return store.ErrSimInjected
	}
	return db.Store.Put(ctx, k, r, n, match)
}

func TestRebuildRejectsIncompleteTargets(t *testing.T) {
	ctx := t.Context()
	src, first := replayFixture(t, store.NewSimStore(12))
	old, err := src.WriteContent(ctx, "/main", first, "old", false, strings.NewReader("old"))
	ok(t, err)
	x, err := src.Open(ctx, old.ID)
	ok(t, err)
	key := src.Key(verifyDiskFile(t, x, "/main", []byte("old")))
	tip, err := src.WriteContent(ctx, "/main", old.ID, "new", false, strings.NewReader("new"))
	ok(t, err)
	for _, mode := range []string{"missing", "corrupt", "plan", "page", "interruption"} {
		t.Run(mode, func(t *testing.T) {
			dst, db := replayTarget(t, src)
			switch mode {
			case "missing":
				db.DeleteKeyRaw(key)
			case "corrupt":
				db.DeleteKeyRaw(key)
				ok(t, store.Save(ctx, db, key, []byte("bad"), ""))
			case "plan":
				ok(t, store.Save(ctx, db, dst.Key(ticketKey(ID())), []byte("plan"), ""))
			case "page":
				ok(t, store.Save(ctx, db, dst.Key("pages/"+ID()), []byte("page"), ""))
			case "interruption":
				dst.DB = &interruptedRebuild{Store: db}
			}
			puts := db.Puts
			err := dst.Rebuild(ctx, tip.ID, "")
			if mode == "interruption" {
				if !errors.Is(err, store.ErrSimInjected) || db.Puts-puts != 1 {
					t.Fatal("expected interrupted metadata copy", err)
				}
			} else if err == nil || db.Puts != puts {
				t.Fatal("incomplete target changed", err)
			}
			if _, found := db.SaveHeadBytes(dst.Key("head")); found {
				t.Fatal("partial revision became visible")
			}
		})
	}
}

func TestRebuildSharedRecipe(t *testing.T) {
	ctx := t.Context()
	src, _ := replayFixture(t, store.Disk(t.TempDir()))
	data := bytes.Repeat([]byte("source code\n"), 120000)
	x := putDiskFiles(t, &src, data)
	key := verifyDiskFile(t, x, "/a", data)
	if !blocked(key) {
		t.Fatal("fixture requires a chunk recipe")
	}
	tip, err := src.Publish(ctx, x.ID, "copy", api.RevisionRequest{Operations: []api.RevisionOperation{
		{Op: "copy", Path: "/b", From: &api.RevisionSource{Path: "/a"}},
	}})
	ok(t, err)
	dst, db := replayTarget(t, src)
	if _, found := db.SaveHeadBytes(dst.Key(key)); found {
		t.Fatal("recipe survived")
	}
	ok(t, dst.Rebuild(ctx, tip.ID, ""))
	ok(t, dst.CheckContent(ctx))
	latest, err := dst.Open(ctx, "")
	ok(t, err)
	for _, path := range []string{"/a", "/b"} {
		if verifyDiskFile(t, latest, path, data) != key {
			t.Fatal("lost shared chunk recipe")
		}
	}
}

type replayReadMeter struct {
	store.Store
	gets atomic.Int64
}

func (db *replayReadMeter) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if strings.Contains(key, "/uploads/") {
		db.gets.Add(1)
	}
	return db.Store.Get(ctx, key, off, n)
}

func TestRebuildInlineZIP(t *testing.T) {
	ctx := t.Context()
	src, base := replayFixture(t, store.NewSimStore(12))
	zip := storedSource(t, "patched")
	tip, err := src.MergeZIP(ctx, "/", base, "patch", bytes.NewReader(zip), api.Hash(zip))
	ok(t, err)
	dst, db := replayTarget(t, src)
	m := &replayReadMeter{Store: db}
	dst.DB = m
	ok(t, dst.Rebuild(ctx, tip.ID, ""))
	if m.gets.Load() != 2 {
		t.Fatal("expected one GET per replay pack", m.gets.Load())
	}
	x, err := dst.Open(ctx, tip.ID)
	ok(t, err)
	if verifyDiskFile(t, x, "/main", []byte("patched")) != partKey(tip.ID, 0) {
		t.Fatal("patched file lost its inline ZIP")
	}
}

func TestRebuildLatestAfterGC(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(12)
	src, first := replayFixture(t, db)
	src.Keep = 3
	next := storedSource(t, "replacement")
	sum := api.Hash(next)
	src.SourceZIPs[sum] = "legacy/next.zip"
	ok(t, store.Save(ctx, src.SourceDB, src.SourceZIPs[sum], next, ""))
	base, err := src.LinkZIP(ctx, first, sum)
	ok(t, err)
	copyRev, err := src.Publish(ctx, base.ID, "copy", api.RevisionRequest{Operations: []api.RevisionOperation{
		{Op: "copy", Path: "/prior", From: &api.RevisionSource{Path: "/main", Revision: first}},
	}})
	ok(t, err)
	tip, err := src.MergeZIP(ctx, "/", copyRev.ID, "edit", bytes.NewReader(storedSource(t, "tip")), "")
	ok(t, err)
	for _, elapsed := range []time.Duration{3 * time.Hour, 25 * time.Hour} {
		db.Advance(elapsed)
		_, err = src.Collect(ctx, db.Now())
		ok(t, err)
	}
	if _, exists := db.SaveHeadBytes(src.Key(partKey(first, 0))); exists {
		t.Fatal("old replay pack should have expired")
	}
	want, err := src.History(ctx)
	ok(t, err)
	if len(want) != 3 || want[2].ID != base.ID {
		t.Fatal("wrong retained interval")
	}
	for _, fault := range []string{"missing middle", "damaged middle", "missing grant", "missing prior ZIP", "missing anchor", "untrusted tip"} {
		t.Run(fault, func(t *testing.T) {
			dst, storage := replayTarget(t, src)
			id := tip.ID
			middle := dst.Key(partKey(copyRev.ID, 0))
			switch fault {
			case "missing middle":
				storage.DeleteKeyRaw(middle)
			case "damaged middle":
				storage.DeleteKeyRaw(middle)
				ok(t, store.Save(ctx, storage, middle, []byte("invalid"), ""))
			case "missing grant":
				dst.SourceZIPs = map[string]string{sum: src.SourceZIPs[sum]}
			case "missing prior ZIP":
				dst.SourceDB = store.NewSimStore(15)
				ok(t, store.Save(ctx, dst.SourceDB, src.SourceZIPs[sum], next, ""))
			case "missing anchor":
				storage.DeleteKeyRaw(dst.Key(partKey(base.ID, 0)))
			case "untrusted tip":
				id = "latest"
			}
			before := storage.Puts
			if err := dst.Rebuild(ctx, id, "latest"); err == nil || storage.Puts != before {
				t.Fatal("damaged interval reached destination", err)
			}
		})
	}
	dst, storage := replayTarget(t, src)
	before := storage.Puts
	dst.Keep = 4
	if err := dst.Rebuild(ctx, tip.ID, ""); err == nil || storage.Puts != before {
		t.Fatal("strict recovery skipped expired parent")
	}
	ok(t, dst.Rebuild(ctx, tip.ID, "latest"))
	got, err := dst.History(ctx)
	ok(t, err)
	if !slices.Equal(got, want) {
		t.Fatal("wrong retained history")
	}
	x, err := dst.Open(ctx, "")
	ok(t, err)
	verifyDiskFile(t, x, "/prior", []byte("base"))
	verifyDiskFile(t, x, "/main", []byte("tip"))
}

func TestRebuildLatestCrossAnchorRestore(t *testing.T) {
	ctx := t.Context()
	src, first := replayFixture(t, store.NewSimStore(12))
	prior, err := src.WriteContent(ctx, "/main", first, "prior", false, strings.NewReader("old"))
	ok(t, err)
	next := storedSource(t, "replacement")
	sum := api.Hash(next)
	src.SourceZIPs[sum] = "legacy/next.zip"
	ok(t, store.Save(ctx, src.SourceDB, src.SourceZIPs[sum], next, ""))
	link, err := src.LinkZIP(ctx, prior.ID, sum)
	ok(t, err)
	tip, err := src.Publish(ctx, link.ID, "restore", api.RevisionRequest{Operations: []api.RevisionOperation{
		{Op: "copy", Path: "/", From: &api.RevisionSource{Path: "/", Revision: prior.ID}, Overwrite: true},
	}})
	ok(t, err)
	dst, storage := replayTarget(t, src)
	before := storage.Puts
	if err := dst.Rebuild(ctx, tip.ID, link.ID); err == nil || storage.Puts != before {
		t.Fatal("explicit anchor ignored a dependency")
	}
	dst.Keep = 3
	if err := dst.Rebuild(ctx, tip.ID, "latest"); err == nil || storage.Puts != before {
		t.Fatal("automatic selection crossed the retention limit")
	}
	dst.Keep = 4
	ok(t, dst.Rebuild(ctx, tip.ID, "latest"))
	got, err := dst.History(ctx)
	ok(t, err)
	want, err := src.History(ctx)
	ok(t, err)
	if !slices.Equal(got, want) || len(got) != 4 {
		t.Fatal("earlier full ZIP was required")
	}
	x, err := dst.Open(ctx, tip.ID)
	ok(t, err)
	verifyDiskFile(t, x, "/main", []byte("old"))
}
