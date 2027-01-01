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

func TestRecipeCloseFailure(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(95)
	tr := Tree{Root: "project", DB: db, ChunkCloud: true, Keep: 2, Cache: NewCache(8 << 20)}
	data := bytes.Repeat([]byte("a"), 2<<20)
	first := putDiskFiles(t, &tr, data)
	key := verifyDiskFile(t, first, "/a", data)
	if !blocked(key) {
		t.Fatal("expected a block recipe")
	}
	tip, err := tr.WriteContent(ctx, "/a", first.ID, "edit", false, strings.NewReader("new"))
	ok(t, err)
	restore := func() error {
		_, err := tr.Publish(ctx, tip.ID, "restore", api.RevisionRequest{Operations: []api.RevisionOperation{
			{Op: "copy", Path: "/", From: &api.RevisionSource{Path: "/", Revision: first.ID}, Overwrite: true},
		}})
		return err
	}

	// The server has already cached the recipe. Both operations must reread it.
	tr.DB = closeFaultStore{db, key}
	puts, deletes := db.Puts, db.Deletes
	if err := restore(); !errors.Is(err, store.ErrSimInjected) {
		t.Errorf("restore error = %v", err)
	}
	if n, err := tr.Collect(ctx, db.Advance(3*time.Hour)); n != 0 || !errors.Is(err, store.ErrSimInjected) {
		t.Errorf("collection removed %d objects, error %v", n, err)
	}
	if db.Puts != puts || db.Deletes != deletes {
		t.Fatal("restore or collection changed storage after a recipe close error")
	}

	tr.DB = db
	ok(t, restore())
	ok(t, tr.CheckContent(ctx))
}
