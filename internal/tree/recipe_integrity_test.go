package tree

import (
	"bytes"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

func TestRecipeIntegrity(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(94)
	tr := Tree{Root: "project", DB: db, ChunkCloud: true}
	a, b := bytes.Repeat([]byte("a"), 2<<20), bytes.Repeat([]byte("b"), 2<<20)
	x := putDiskFiles(t, &tr, a, b)
	key := verifyDiskFile(t, x, "/a", a)
	r, err := x.recipe(key)
	ok(t, err)
	other, err := x.recipe(verifyDiskFile(t, x, "/b", b))
	ok(t, err)
	raw, _, err := store.Read(ctx, db, tr.Key(key))
	ok(t, err)
	copyKey := "uploads/" + ID() + "/" + ID() + ".blocks"
	ok(t, store.Save(ctx, db, tr.Key(copyKey), raw, ""))
	if _, err = x.recipe(copyKey); !IsMetadataError(err) {
		t.Error("accepted a recipe under a different key", err)
	}

	// A valid pack key and unchanged ranges can pass a presence check
	// while making the only copy of the original bytes look obsolete.
	pack := r.Blocks[0].Key
	changed := bytes.ReplaceAll(raw, []byte(pack), []byte(other.Blocks[0].Key))
	if bytes.Equal(raw, changed) {
		t.Fatal("expected different pack keys")
	}
	db.DeleteKeyRaw(tr.Key(key))
	ok(t, store.Save(ctx, db, tr.Key(key), changed, ""))
	puts, deletes := db.Puts, db.Deletes
	if err = tr.Check(ctx); !IsMetadataError(err) {
		t.Error("accepted a changed pack reference", err)
	}
	for _, age := range []time.Duration{3 * time.Hour, 25 * time.Hour} {
		if n, err := tr.Collect(ctx, db.Advance(age)); n != 0 || !IsMetadataError(err) {
			t.Errorf("collection removed %d objects, error %v", n, err)
		}
	}
	if _, _, err := store.Read(ctx, db, tr.Key(pack)); err != nil {
		t.Fatal("lost original pack", err)
	}
	if db.Puts != puts || db.Deletes != deletes {
		t.Fatal("collection modified damaged root")
	}
	// A legacy recipe remains readable at its original key.
	db.DeleteKeyRaw(tr.Key(key))
	ok(t, store.Save(ctx, db, tr.Key(key), JSON(r), ""))
	ok(t, tr.CheckContent(ctx))
}
