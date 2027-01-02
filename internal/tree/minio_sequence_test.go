package tree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

// Lose the response only after MinIO has accepted the conditional PUT.
type lostRepairReply struct {
	*store.S3
	key string
}

func (s lostRepairReply) Put(ctx context.Context, key string, r io.Reader, n int64, match string) error {
	err := s.S3.Put(ctx, key, r, n, match)
	if err == nil && key == s.key {
		return store.ErrSimInjected
	}
	return err
}

func TestMinIODifferentialRetry(t *testing.T) {
	ctx := t.Context()
	db := localMinIO(t)
	tr := Tree{DB: db, Root: "project", Keep: 3, Cache: NewCache(2 << 20)}
	first, err := tr.WriteContent(ctx, "/main", "0", "seed", false, strings.NewReader("old"))
	ok(t, err)
	var full, delta bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &full))
	base := func() *io.SectionReader {
		return io.NewSectionReader(bytes.NewReader(full.Bytes()), 0, int64(full.Len()))
	}
	tip, err := tr.WriteContent(ctx, "/main", first.ID, "edit", false, strings.NewReader("new"))
	ok(t, err)
	ok(t, tr.BackupMetadataSince(ctx, &delta, base()))
	restore := func(s store.Store) error {
		node := Tree{DB: s, Root: tr.Root, Keep: tr.Keep}
		return node.RestoreMetadataWithBase(ctx, bytes.NewReader(delta.Bytes()), int64(delta.Len()), "", base())
	}
	head, view := tr.Key("head"), tr.Key("views/"+first.ID)
	for _, key := range []string{head, view, tr.Key("views/" + tip.ID)} {
		ok(t, db.Delete(ctx, key))
	}
	if err = restore(lostRepairReply{db, view}); !errors.Is(err, store.ErrSimInjected) {
		t.Fatal("expected lost view reply", err)
	}
	if _, err = tr.Open(ctx, ""); !IsMetadataError(err) {
		t.Fatal("warm reader accepted partial recovery", err)
	}

	// An existing object of the expected length must still match the base.
	raw, tag, err := store.Read(ctx, db, view)
	ok(t, err)
	raw[0] ^= 1
	ok(t, store.Save(ctx, db, view, raw, tag))
	if err = restore(db); !IsMetadataError(err) {
		t.Fatal("accepted a corrupt partial repair", err)
	}
	if _, _, err = store.Read(ctx, db, head); !errors.Is(err, Missing) {
		t.Fatal("published incomplete history", err)
	}
	ok(t, db.Delete(ctx, view))
	if err = restore(lostRepairReply{db, head}); !errors.Is(err, store.ErrSimInjected) {
		t.Fatal("expected lost head reply", err)
	}
	saved, _, err := store.Read(ctx, db, head)
	ok(t, err)
	ok(t, restore(db))
	retry, err := tr.WriteContent(ctx, "/main", first.ID, "edit", false, strings.NewReader("new"))
	ok(t, err)
	current, _, err := store.Read(ctx, db, head)
	ok(t, err)
	if retry != tip || !bytes.Equal(saved, current) {
		t.Fatal("repair or edit retry changed the published head")
	}
	tr.Cache = nil
	cp, same, err := tr.Checkpoint(ctx, io.NewSectionReader(bytes.NewReader(delta.Bytes()), 0, int64(delta.Len())), base())
	ok(t, err)
	if !same {
		t.Fatal("repaired history differs from the checkpoint")
	}
	ok(t, tr.CheckAgainst(ctx, cp, true))
	for id, want := range map[string]string{first.ID: "old", tip.ID: "new", "": "new"} {
		x, err := tr.Open(ctx, id)
		ok(t, err)
		verifyDiskFile(t, x, "/main", []byte(want))
	}
}
