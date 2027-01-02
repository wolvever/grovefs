package tree

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestRestoreLostReplyDuringCollection(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(38)
	tr := Tree{DB: db, Root: "demo", Keep: 2}
	first, err := tr.WriteContent(ctx, "/file", "0", "first", false, strings.NewReader("old"))
	ok(t, err)
	base, err := tr.WriteContent(ctx, "/file", first.ID, "base", false, strings.NewReader("new"))
	ok(t, err)
	orphan := tr.Key("uploads/" + ID() + "/0")
	ok(t, store.Save(ctx, db, orphan, []byte("orphan"), ""))
	_, err = tr.Collect(ctx, db.Advance(3*time.Hour))
	ok(t, err)
	db.Advance(25 * time.Hour)

	// All three nodes hold the same head condition. The restore publishes
	// first but the response is lost. Its original receipt now expires.
	req := api.RevisionRequest{Operations: []api.RevisionOperation{
		{Op: "copy", Path: "/", From: &api.RevisionSource{Path: "/", Revision: first.ID}, Overwrite: true},
	}}
	restore := tr
	restore.DB = &beforeHead{db, func() { db.DropAfterPutRate = 1 }}
	collector := tr
	collector.DB = &beforeHead{db, func() {
		_, err := restore.Publish(ctx, base.ID, "recover", req)
		db.DropAfterPutRate = 0
		if !errors.Is(err, store.ErrSimLostReply) || db.LostReplies != 1 {
			t.Fatal("expected lost restore response", err)
		}
	}}
	writer := tr
	writer.DB = &beforeHead{db, func() {
		if n, err := collector.Collect(ctx, db.Now()); n != 0 || !errors.Is(err, Conflict) {
			t.Fatalf("stale GC deleted %d objects, err %v", n, err)
		}
	}}
	_, err = writer.WriteContent(ctx, "/file", base.ID, "stale", false, strings.NewReader("stale"))
	if !errors.Is(err, Conflict) || db.Deletes != 0 {
		t.Fatalf("stale writer error %v, deletes %d", err, db.Deletes)
	}

	// Collect the source view before retrying the restore from a cold node.
	for _, age := range []time.Duration{3 * time.Hour, 25 * time.Hour} {
		_, err = tr.Collect(ctx, db.Advance(age))
		ok(t, err)
	}
	for _, key := range []string{orphan, tr.Key("views/" + first.ID)} {
		if _, _, err = store.Read(ctx, db, key); !errors.Is(err, Missing) {
			t.Fatalf("expected collection of %s, got %v", key, err)
		}
	}
	head, err := tr.Open(ctx, "")
	ok(t, err)
	puts := db.Puts
	got, err := tr.Publish(ctx, base.ID, "recover", req)
	ok(t, err)
	if got.ID != head.ID || got.Parent != base.ID || db.Puts != puts {
		t.Fatal("retry did not resolve the published restore without writing")
	}
	verifyDiskFile(t, head, "/file", []byte("old"))
	old, err := tr.Open(ctx, base.ID)
	ok(t, err)
	verifyDiskFile(t, old, "/file", []byte("new"))
	ok(t, tr.CheckContent(ctx))
}

func TestCollectScheduleDeleteError(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(39)
	tr := Tree{DB: db, Root: "demo"}
	_, err := tr.WriteContent(ctx, "/file", "0", "first", false, strings.NewReader("old"))
	ok(t, err)
	orphan := tr.Key("uploads/" + ID() + "/0")
	ok(t, store.Save(ctx, db, orphan, []byte("orphan"), ""))
	_, err = tr.Collect(ctx, db.Advance(3*time.Hour))
	ok(t, err)

	// Only the old schedule is due for deletion. A cleanup error must
	// reach the operator even when no payload is old enough to remove.
	db.FailDeleteRate = 1
	if n, err := tr.Collect(ctx, db.Now()); n != 0 || !errors.Is(err, store.ErrSimInjected) {
		t.Fatalf("deleted %d objects, err %v, delete calls %d", n, err, db.Deletes)
	}
	db.FailDeleteRate = 0
	_, err = tr.Collect(ctx, db.Advance(25*time.Hour))
	ok(t, err)
	if _, _, err = store.Read(ctx, db, orphan); !errors.Is(err, Missing) {
		t.Fatal("orphan was not collected after retry", err)
	}
	ok(t, tr.CheckContent(ctx))
}
