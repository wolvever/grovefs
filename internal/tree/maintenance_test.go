package tree

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

// Missing objects must fail the check even after a reader cached the data.
func TestRecoveryRejectsPartialBackup(t *testing.T) {
	ctx := t.Context()
	tr := &Tree{DB: store.Disk(t.TempDir()), Root: "root", Keep: 1, Cache: NewCache(8 << 20)}
	content := bytes.Repeat([]byte("recover me"), 160000)
	x := putDiskFiles(t, tr, content)
	key := verifyDiskFile(t, x, "/a", content)
	r, err := x.recipe(key)
	ok(t, err)
	head, _, err := store.Read(ctx, tr.DB, tr.Key("head"))
	ok(t, err)
	ok(t, tr.Check(ctx))
	pack := tr.Key(r.Blocks[0].Key)
	data, _, err := store.Read(ctx, tr.DB, pack)
	ok(t, err)
	ok(t, tr.DB.Delete(ctx, pack))
	if err = tr.Check(ctx); !errors.Is(err, Missing) {
		t.Fatal(err)
	}
	if _, err = tr.Collect(ctx, time.Now()); !errors.Is(err, Missing) {
		t.Fatal(err)
	}
	ok(t, tr.DB.Delete(ctx, tr.Key("head")))
	if err = tr.RestoreHead(ctx, head); !errors.Is(err, Missing) {
		t.Fatal(err)
	}
	ok(t, store.Save(ctx, tr.DB, pack, data, ""))
	for _, age := range []time.Duration{4 * time.Hour, 48 * time.Hour} {
		if n, err := tr.Collect(ctx, time.Now().Add(age)); n != 0 || !errors.Is(err, errMissingHead) {
			t.Fatal(n, err)
		}
	}
	tx, err := tr.Open(ctx, "")
	if tx != nil || !errors.Is(err, errMissingHead) {
		t.Fatal(tx, err)
	}
	if _, err = tr.WriteContent(ctx, "/new", "0", "new", false, bytes.NewReader(nil)); !errors.Is(err, errMissingHead) {
		t.Fatal(err)
	}
	ok(t, tr.RestoreHead(ctx, head))
	if err = tr.RestoreHead(ctx, head); !errors.Is(err, Conflict) {
		t.Fatal(err)
	}
	ok(t, tr.Check(ctx))
	tr.Cache = nil
	tx, err = tr.Open(ctx, x.ID)
	ok(t, err)
	verifyDiskFile(t, tx, "/a", content)
}

func TestShortRecipeStopsCollection(t *testing.T) {
	ctx := t.Context()
	tr := &Tree{DB: store.Disk(t.TempDir()), Root: "root"}
	x, err := tr.Open(ctx, "")
	ok(t, err)
	ok(t, x.reserveRoot())
	prefix := "uploads/" + ID() + "/"
	a, z := prefix+ID(), prefix+ID()
	save := func(key string, data []byte) { ok(t, store.Save(ctx, tr.DB, tr.Key(key), data, "")) }
	save(a, []byte("a"))
	save(z, []byte("z"))
	key := prefix + ID() + ".blocks"
	// A valid JSON prefix is not a complete two-byte file.
	save(key, JSON(recipe{FormatVersion: 1, Blocks: []block{{Key: a, Size: 1, Length: 1, Hash: packfs.Hash([]byte("a"))}}}))
	x.Head.Candidates = "gc/" + ID()
	save(x.Head.Candidates, JSON(map[string]time.Time{z: time.Now()}))
	ok(t, x.Set(Entry{File: packfs.File{Path: "/pair", Size: 2}, Data: []Segment{{Key: key, Length: 2}}}))
	_, err = x.Commit("", "")
	ok(t, err)
	if err = tr.Check(ctx); !errors.Is(err, errMetadata) {
		t.Fatal(err)
	}
	if n, err := tr.Collect(ctx, time.Now().Add(48*time.Hour)); n != 0 || !errors.Is(err, errMetadata) {
		t.Fatal(n, err)
	}
	if _, _, err = store.Read(ctx, tr.DB, tr.Key(z)); err != nil {
		t.Fatal(err)
	}
}

func TestEmptyReservation(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(73)
	tr := Tree{Root: "demo", DB: db, Cache: NewCache(1 << 20)}
	initial := putDiskFiles(t, &tr, []byte("retained"))
	saved, _, err := store.Read(ctx, db, tr.Key("head"))
	ok(t, err)
	_, err = tr.Collect(ctx, db.Now())
	ok(t, err)
	collected, err := tr.Open(ctx, "")
	ok(t, err)
	db.DeleteKeyRaw(tr.Key("head"))
	ok(t, tr.RestoreHead(ctx, saved))
	restored, err := tr.Open(ctx, "")
	ok(t, err)
	// Lose only the recent receipts. A published or repaired root
	// must never pass for an interrupted first publication.
	for _, h := range []Head{initial.Head, collected.Head, restored.Head, {}, {Epoch: "broken"}, {Epoch: ID(), Candidates: "gc/" + ID()}} {
		h.History = nil
		_, tag, err := store.Read(ctx, db, tr.Key("head"))
		ok(t, err)
		ok(t, store.Save(ctx, db, tr.Key("head"), encodeHead(h), tag))
		if _, err := tr.Open(ctx, ""); !IsMetadataError(err) {
			t.Fatalf("accepted invalid reservation: %v", err)
		}
		puts := db.Puts
		if _, err := tr.WriteContent(ctx, "/new", "0", "new", false, bytes.NewReader(nil)); !IsMetadataError(err) || db.Puts != puts {
			t.Fatalf("invalid reservation allowed publication: %v", err)
		}
	}
}
