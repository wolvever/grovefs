package tree

import (
	"errors"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

func TestMinIOConditionalAbsence(t *testing.T) {
	ctx := t.Context()
	db := localMinIO(t)
	peer := otherMinIOClient(t, db)
	ok(t, store.Probe(ctx, db, "private/probe"))
	const key = "private/app/head"
	ok(t, store.Save(ctx, db, key, []byte("first"), ""))
	_, tag, err := store.Read(ctx, peer, key)
	ok(t, err)
	ok(t, db.Delete(ctx, key))
	if err = store.Save(ctx, peer, key, []byte("stale"), tag); !errors.Is(err, store.Missing) && !errors.Is(err, store.Conflict) {
		t.Fatalf("stale If-Match on missing object: %T", err)
	}
	if _, _, err = store.Read(ctx, db, key); !errors.Is(err, store.Missing) {
		t.Fatal("stale writer revived head")
	}
}
