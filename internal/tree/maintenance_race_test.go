package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

// Let another writer publish just before maintenance swaps the head.
type beforeHead struct {
	store.Store
	once func()
}

func (s *beforeHead) Put(ctx context.Context, key string, body io.Reader, n int64, match string) error {
	if strings.HasSuffix(key, "/head") && s.once != nil {
		s.once()
		s.once = nil
	}
	return s.Store.Put(ctx, key, body, n, match)
}

func TestCompactDuringPublication(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(7)
	tr := Tree{Root: "demo", DB: db, Keep: 8}
	names := []string{"a", "b", "c", "d"}
	base := "0"
	for _, name := range names {
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		w, err := z.Create(name)
		ok(t, err)
		_, err = io.WriteString(w, name)
		ok(t, err)
		ok(t, z.Close())
		rev, err := tr.MergeZIP(ctx, "/", base, name, &buf, store.Hash(buf.Bytes()))
		ok(t, err)
		base = rev.ID
	}

	// A truncated donor must interrupt compaction before publication.
	x, err := tr.Open(ctx, base)
	ok(t, err)
	key := tr.Key(verifyDiskFile(t, x, "/a", []byte("a")))
	pack, tag, err := store.Read(ctx, db, key)
	ok(t, err)
	ok(t, store.Save(ctx, db, key, pack[:1], tag))
	if _, err := tr.Compact(ctx, 1<<20); err == nil {
		t.Fatal("accepted truncated donor")
	}
	db.DeleteKeyRaw(key)
	ok(t, store.Save(ctx, db, key, pack, ""))
	worker := tr
	var winner string
	worker.DB = &beforeHead{db, func() {
		rev, err := tr.WriteContent(ctx, "/extra", base, "edit", false, strings.NewReader("new"))
		ok(t, err)
		winner = rev.ID
	}}
	result, err := worker.Compact(ctx, 1<<20)
	ok(t, err)
	head, err := tr.Open(ctx, "")
	ok(t, err)
	if result.Repacked != len(names) || head.ID != result.Revision || head.Parent != winner {
		t.Fatal("compaction did not retry against the winning revision", result)
	}
	verifyDiskFile(t, head, "/extra", []byte("new"))
	old, err := tr.Open(ctx, base)
	ok(t, err)
	for _, name := range names {
		verifyDiskFile(t, old, "/"+name, []byte(name))
		verifyDiskFile(t, head, "/"+name, []byte(name))
	}
	ok(t, tr.Check(ctx))
}

func TestCollectDuringPublication(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(8)
	tr := Tree{Root: "demo", DB: db, Keep: 2}
	base, err := tr.WriteContent(ctx, "/file", "0", "base", false, strings.NewReader("old"))
	ok(t, err)
	orphan := tr.Key("uploads/" + ID() + "/0")
	ok(t, store.Save(ctx, db, orphan, []byte("orphan"), ""))
	_, err = tr.Collect(ctx, db.Advance(3*time.Hour))
	ok(t, err)
	worker := tr
	worker.DB = &beforeHead{db, func() {
		_, err := tr.WriteContent(ctx, "/file", base.ID, "edit", false, strings.NewReader("new"))
		ok(t, err)
	}}
	if n, err := worker.Collect(ctx, db.Advance(25*time.Hour)); !errors.Is(err, Conflict) || n != 0 {
		t.Fatalf("stale collector deleted %d, err %v", n, err)
	}
	_, _, err = store.Read(ctx, db, orphan)
	ok(t, err)
	// Interrupt deletion after the new GC epoch has already been saved.
	db.FailDeleteRate = 1
	if _, err := tr.Collect(ctx, db.Now()); !errors.Is(err, store.ErrSimInjected) {
		t.Fatal("expected interrupted collection", err)
	}
	db.FailDeleteRate = 0
	for _, age := range []time.Duration{3 * time.Hour, 25 * time.Hour} {
		_, err = tr.Collect(ctx, db.Advance(age))
		ok(t, err)
	}
	if _, _, err := store.Read(ctx, db, orphan); !errors.Is(err, Missing) {
		t.Fatal("orphan survived resumed collection", err)
	}
	ok(t, tr.Check(ctx))
	for rev, want := range map[string]string{base.ID: "old", "": "new"} {
		x, err := tr.Open(ctx, rev)
		ok(t, err)
		verifyDiskFile(t, x, "/file", []byte(want))
	}
}
