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

// Each instance has a separate process, data directory, bucket and identity.
// The fixture copies objects explicitly. PackFS does not replicate on write.
func TestMinIOIndependentReplica(t *testing.T) {
	ctx := t.Context()
	primary, replica := localMinIO(t), localMinIO(t)
	tr := Tree{DB: primary, Root: "project", Keep: 3}
	head := tr.Key("head")
	copyObject := func(from, to *store.S3, key string) {
		t.Helper()
		data, _, err := store.Read(ctx, from, key)
		ok(t, err)
		ok(t, store.Save(ctx, to, key, data, ""))
	}
	// Retain only a trusted digest outside the replica. Read back both
	// archives from its bucket for each recovery attempt.
	protect := func(key string, data []byte) func() *io.SectionReader {
		t.Helper()
		sum := api.Hash(data)
		ok(t, store.Save(ctx, replica, key, data, ""))
		return func() *io.SectionReader {
			t.Helper()
			raw, _, err := store.Read(ctx, replica, key)
			ok(t, err)
			if api.Hash(raw) != sum {
				t.Fatal("wrong replica archive", key)
			}
			return io.NewSectionReader(bytes.NewReader(raw), 0, int64(len(raw)))
		}
	}
	seed := storedSource(t, "old")
	first, err := tr.MergeZIP(ctx, "/", "0", "seed", bytes.NewReader(seed), api.Hash(seed))
	ok(t, err)
	oldHead, _, err := store.Read(ctx, primary, head)
	ok(t, err)
	old, err := tr.Open(ctx, first.ID)
	ok(t, err)
	pack := tr.Key(verifyDiskFile(t, old, "/main", []byte("old")))
	copyObject(primary, replica, pack)
	var archive bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &archive))
	base := protect("backup/full.zip", archive.Bytes())

	tip, err := tr.WriteContent(ctx, "/main", first.ID, "edit", false, strings.NewReader("new"))
	ok(t, err)
	current, err := tr.Open(ctx, tip.ID)
	ok(t, err)
	blob := tr.Key(verifyDiskFile(t, current, "/main", []byte("new")))
	archive.Reset()
	ok(t, tr.BackupMetadataSince(ctx, &archive, base()))
	delta := protect("backup/delta.zip", archive.Bytes())
	restore := func(db store.Store) error {
		target := Tree{DB: db, Root: tr.Root, Keep: tr.Keep}
		d := delta()
		return target.RestoreMetadataWithBase(ctx, d, d.Size(), "", base())
	}
	noHead := func(db store.Store) {
		t.Helper()
		if _, _, err := store.Read(ctx, db, head); !errors.Is(err, Missing) {
			t.Fatal("partial replica has a head", err)
		}
	}
	// Acknowledgement on the primary does not protect the new payload.
	if err = restore(replica); !errors.Is(err, Missing) {
		t.Fatal("expected replica lag", err)
	}
	noHead(replica)
	copyObject(primary, replica, blob)

	// Lose the entire primary root, including its history and payloads.
	var keys []string
	ok(t, primary.Walk(ctx, tr.Key(""), func(key string, _ time.Time) error {
		keys = append(keys, key)
		return nil
	}))
	_, err = primary.DeleteBatch(ctx, keys)
	ok(t, err)
	ok(t, primary.Walk(ctx, tr.Key(""), func(key string, _ time.Time) error {
		return errors.New("primary still has " + key)
	}))
	copyObject(replica, primary, pack)
	copyObject(replica, primary, blob)
	if err = restore(lostRepairReply{primary, tr.Key("views/" + tip.ID)}); !errors.Is(err, store.ErrSimInjected) {
		t.Fatal("expected lost repair response", err)
	}
	noHead(primary)
	ok(t, restore(primary))
	cp, same, err := tr.Checkpoint(ctx, delta(), base())
	ok(t, err)
	if !same {
		t.Fatal("recovered history differs from the replica")
	}
	ok(t, tr.CheckAgainst(ctx, cp, true))

	// A valid replacement ZIP preserves length and the current revision.
	// Verify retained content before putting the recovered root into service.
	bad := storedSource(t, "bad")
	if len(bad) != len(seed) {
		t.Fatal("expected equal-length ZIPs")
	}
	_, tag, err := store.Read(ctx, primary, pack)
	ok(t, err)
	ok(t, store.Save(ctx, primary, pack, bad, tag))
	ok(t, tr.CheckAgainst(ctx, cp, false))
	if tr.CheckAgainst(ctx, cp, true) == nil {
		t.Fatal("accepted substituted historical pack")
	}
	ok(t, primary.Delete(ctx, pack))
	copyObject(replica, primary, pack)
	ok(t, tr.CheckAgainst(ctx, cp, true))
	retry, err := tr.MergeZIP(ctx, "/", "0", "seed", bytes.NewReader(seed), api.Hash(seed))
	ok(t, err)
	last, err := tr.WriteContent(ctx, "/main", first.ID, "edit", false, strings.NewReader("new"))
	ok(t, err)
	if retry != first || last != tip {
		t.Fatal("lost a receipt during failover")
	}
	ok(t, tr.CheckAgainst(ctx, cp, true))

	// A structurally valid but older head must fail both checkpoint paths.
	_, tag, err = store.Read(ctx, primary, head)
	ok(t, err)
	ok(t, store.Save(ctx, primary, head, oldHead, tag))
	ok(t, tr.CheckContent(ctx))
	if !errors.Is(tr.CheckAgainst(ctx, cp, true), Conflict) {
		t.Fatal("accepted rollback against a pinned checkpoint")
	}
	if _, _, err = tr.Checkpoint(ctx, delta(), base()); err == nil {
		t.Fatal("accepted rollback on reopening replica archives")
	}
}
