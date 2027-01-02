package tree

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestRestoreExtendedObject(t *testing.T) {
	checkExtendedObject(t, store.Disk(t.TempDir()))
}

func TestMinIORestoreExtendedObject(t *testing.T) {
	checkExtendedObject(t, localMinIO(t))
}

// A direct download returns the entire object. An accidental append
// preserves every referenced byte but changes what that download returns.
func checkExtendedObject(t *testing.T, db store.Store) {
	ctx := t.Context()
	tr := Tree{DB: db, Root: "demo", Keep: 3, Cache: NewCache(2 << 20)}
	first, err := tr.WriteContent(ctx, "/main", "0", "seed", false, strings.NewReader("old"))
	ok(t, err)
	tip, err := tr.WriteContent(ctx, "/main", first.ID, "edit", false, strings.NewReader("new"))
	ok(t, err)
	old, err := tr.Open(ctx, first.ID)
	ok(t, err)
	key := tr.Key(verifyDiskFile(t, old, "/main", []byte("old")))
	replace := func(data string) {
		t.Helper()
		ok(t, db.Delete(ctx, key))
		ok(t, store.Save(ctx, db, key, []byte(data), ""))
	}
	restore := func() (api.Revision, error) {
		return tr.Publish(ctx, tip.ID, "restore", api.RevisionRequest{Operations: []api.RevisionOperation{
			{Op: "copy", Path: "/", From: &api.RevisionSource{Path: "/", Revision: first.ID}, Overwrite: true},
		}})
	}
	head, _, err := store.Read(ctx, db, tr.Key("head"))
	ok(t, err)
	cp := snapshotCheckpoint(t, &tr)
	replace("old!")
	if tr.CheckAgainst(ctx, cp, false) == nil {
		t.Error("checkpoint lost the sized listing")
	}
	if tr.CheckContent(ctx) == nil {
		t.Fatal("verified an extended object")
	}
	if tr.Check(ctx) == nil {
		t.Error("inventory accepted an extended object")
	}
	if tr.BackupMetadata(ctx, io.Discard) == nil {
		t.Error("backed up an extended object")
	}
	if _, err = tr.Collect(ctx, time.Now()); err == nil {
		t.Error("collected despite an extended object")
	}
	if _, err = restore(); !IsMetadataError(err) {
		t.Fatalf("restore with extended object: %v", err)
	}
	got, _, err := store.Read(ctx, db, tr.Key("head"))
	ok(t, err)
	if !bytes.Equal(head, got) {
		t.Fatal("failed recovery changed the head")
	}
	replace("old")
	recovered, err := restore()
	ok(t, err)
	tr.Cache = nil
	retry, err := restore()
	ok(t, err)
	if recovered.Parent != tip.ID || retry != recovered {
		t.Fatal("wrong restore parent or duplicate publication")
	}
	ok(t, tr.CheckContent(ctx))
}

func TestMinIOShortLinkedZIP(t *testing.T) {
	ctx := t.Context()
	db := localMinIO(t)
	const key = "legacy/release.zip"
	raw := storedSource(t, "old")
	sum := api.Hash(raw)
	ok(t, store.Save(ctx, db, key, raw, ""))
	tr := Tree{DB: db, Root: "project", Keep: 3, Cache: NewCache(2 << 20),
		SourceDB: db, SourceZIPs: map[string]string{sum: key}}
	first, err := tr.LinkZIP(ctx, "0", sum)
	ok(t, err)
	tip, err := tr.WriteContent(ctx, "/main", first.ID, "edit", false, strings.NewReader("new"))
	ok(t, err)
	x, err := tr.Open(ctx, first.ID)
	ok(t, err)
	verifyDiskFile(t, x, "/main", []byte("old"))
	replace := func(data []byte) {
		t.Helper()
		ok(t, db.Delete(ctx, key))
		ok(t, store.Save(ctx, db, key, data, ""))
	}
	// The last byte is outside the truncated object. A range error
	// must have the same meaning here as an empty read on disk.
	replace(raw[:len(raw)-1])
	if err := tr.Check(ctx); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("expected a short read, got %T", err)
	}
	req := api.RevisionRequest{Operations: []api.RevisionOperation{
		{Op: "copy", Path: "/", From: &api.RevisionSource{Path: "/", Revision: first.ID}, Overwrite: true},
	}}
	if _, err = tr.Publish(ctx, tip.ID, "restore", req); !IsMetadataError(err) {
		t.Fatalf("expected a metadata error, got %T", err)
	}
	current, err := tr.Open(ctx, "")
	ok(t, err)
	if current.ID != tip.ID {
		t.Fatal("failed restore changed the head")
	}

	replace(append(bytes.Clone(raw), '!'))
	if !IsMetadataError(tr.Check(ctx)) {
		t.Error("accepted a longer linked ZIP")
	}
	if _, err = tr.Publish(ctx, tip.ID, "restore", req); !IsMetadataError(err) {
		t.Fatal("restored a longer linked ZIP", err)
	}

	// A same-size replacement passes the probe but fails verification.
	other := storedSource(t, "bad")
	if len(other) != len(raw) {
		t.Fatal("expected matching source lengths")
	}
	replace(other)
	ok(t, tr.Check(ctx))
	if tr.CheckContent(ctx) == nil {
		t.Fatal("accepted a replacement ZIP")
	}
	replace(raw)
	recovered, err := tr.Publish(ctx, tip.ID, "restore", req)
	ok(t, err)
	tr.Cache = nil
	x, err = tr.Open(ctx, recovered.ID)
	ok(t, err)
	verifyDiskFile(t, x, "/main", []byte("old"))
	ok(t, tr.CheckContent(ctx))
}
