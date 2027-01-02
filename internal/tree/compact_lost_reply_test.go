package tree

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestCompactLostReplyDuringCollection(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(49)
	tr := Tree{DB: db, Root: "demo", Keep: 3}
	dirs := []string{"/a", "/b", "/c", "/d"}
	base, first := "0", ""
	for _, dir := range dirs {
		raw := storedSource(t, dir)
		rev, err := tr.MergeZIP(ctx, dir, base, dir, bytes.NewReader(raw), api.Hash(raw))
		ok(t, err)
		if base == "0" {
			first = rev.ID
		}
		base = rev.ID
	}

	// Only the head reply is lost. A second node sees the compacted view
	// and publishes a child before the first node retries maintenance.
	worker := tr
	worker.DB = &beforeHead{db, func() { db.DropAfterPutRate = 1 }}
	out, err := worker.Compact(ctx, api.PackLimit)
	db.DropAfterPutRate = 0
	if !errors.Is(err, store.ErrSimLostReply) || db.LostReplies != 1 || out.Repacked != len(dirs) {
		t.Fatalf("expected lost compact reply, got %+v, %v", out, err)
	}
	compacted, err := tr.Open(ctx, "")
	ok(t, err)
	if compacted.Parent != base {
		t.Fatal("compaction did not publish on the expected base")
	}
	edit, err := tr.WriteContent(ctx, "/extra", compacted.ID, "edit", false, strings.NewReader("new"))
	ok(t, err)

	// The first view can expire. Its pack is still live in the base view.
	for _, age := range []time.Duration{3 * time.Hour, 25 * time.Hour} {
		_, err = tr.Collect(ctx, db.Advance(age))
		ok(t, err)
	}
	if _, _, err := store.Read(ctx, db, tr.Key("views/"+first)); !errors.Is(err, Missing) {
		t.Fatal("expected collection of the first view", err)
	}
	retry, err := worker.Compact(ctx, api.PackLimit)
	ok(t, err)
	if retry.Revision != edit.ID || retry.Repacked != 0 {
		t.Fatal("retry repeated compaction or lost the later edit", retry)
	}
	for _, id := range []string{base, compacted.ID, ""} {
		x, err := tr.Open(ctx, id)
		ok(t, err)
		for _, dir := range dirs {
			verifyDiskFile(t, x, dir+"/main", []byte(dir))
		}
		if id == "" {
			if x.ID != edit.ID || x.Parent != compacted.ID {
				t.Fatal("unexpected head after retry")
			}
			verifyDiskFile(t, x, "/extra", []byte("new"))
		} else if _, err := x.Lookup("/extra"); !errors.Is(err, Missing) {
			t.Fatal("later edit appeared in a historical view", id, err)
		}
	}
	ok(t, tr.CheckContent(ctx))
}
