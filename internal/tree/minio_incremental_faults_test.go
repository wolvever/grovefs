package tree

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go/middleware"
	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// restic/restic#22361. A failed LIST is not evidence of missing packs.
// Return the first real page with a deletion candidate, then fail the next
// request at SDK initialization. All metadata and data reads still work.
func TestMinIOPartialInventory(t *testing.T) {
	ctx := t.Context()
	db := localMinIO(t)
	peer := otherMinIOClient(t, db)
	opts := peer.Client.Options()
	opts.APIOptions = append(opts.APIOptions, func(stack *middleware.Stack) error {
		return stack.Initialize.Add(middleware.InitializeMiddlewareFunc("failContinuation",
			func(ctx context.Context, in middleware.InitializeInput, next middleware.InitializeHandler) (middleware.InitializeOutput, middleware.Metadata, error) {
				if list, ok := in.Parameters.(*s3.ListObjectsV2Input); ok {
					if aws.ToString(list.ContinuationToken) != "" {
						return middleware.InitializeOutput{}, middleware.Metadata{}, store.ErrSimInjected
					}
					list.MaxKeys = aws.Int32(1)
				}
				return next.HandleInitialize(ctx, in)
			}), middleware.Before)
	})
	peer.Client = s3.New(opts)
	tr := Tree{Root: "inventory", DB: db}
	failed := Tree{Root: tr.Root, DB: peer}
	first, err := tr.WriteContent(ctx, "/main", "0", "seed", false, strings.NewReader("live"))
	ok(t, err)
	// This name sorts before the active schedule, head, pages and views.
	orphan := tr.Key("gc/" + strings.Repeat("0", 32))
	ok(t, store.Save(ctx, db, orphan, []byte("{}"), ""))
	start := time.Now().Add(48 * time.Hour)
	_, err = tr.Collect(ctx, start)
	ok(t, err)
	head := tr.Key("head")
	before, _, err := store.Read(ctx, db, head)
	ok(t, err)
	var backup bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &backup))
	interrupted := func(err error) {
		t.Helper()
		if !errors.Is(err, store.ErrSimInjected) || errors.Is(err, Missing) {
			t.Fatalf("expected the continuation error, got %T", err)
		}
	}
	interrupted(failed.CheckContent(ctx))
	var partial bytes.Buffer
	interrupted(failed.BackupMetadata(ctx, &partial))
	if partial.Len() != 0 {
		t.Fatal("wrote backup from a partial inventory")
	}
	deadline := start.Add(25 * time.Hour)
	removed, err := failed.Collect(ctx, deadline)
	interrupted(err)
	after, _, err := store.Read(ctx, db, head)
	ok(t, err)
	if removed != 0 || !bytes.Equal(before, after) {
		t.Fatal("partial inventory changed the collection schedule")
	}
	if _, _, err = store.Read(ctx, db, orphan); err != nil {
		t.Fatal("deleted a candidate before finishing inventory")
	}
	_, err = tr.Collect(ctx, deadline)
	ok(t, err)
	if _, _, err = store.Read(ctx, db, orphan); !errors.Is(err, Missing) {
		t.Fatal("control did not collect the expired candidate")
	}
	// Recovery also needs a complete listing before creating missing views.
	view := tr.Key("views/" + first.ID)
	ok(t, db.Delete(ctx, head))
	ok(t, db.Delete(ctx, view))
	restore := func(node Tree) error {
		return node.RestoreMetadata(ctx, bytes.NewReader(backup.Bytes()), int64(backup.Len()))
	}
	interrupted(restore(failed))
	for _, k := range []string{view, head} {
		if _, _, err := store.Read(ctx, db, k); !errors.Is(err, Missing) {
			t.Fatal("incomplete inventory allowed repair", k)
		}
	}
	ok(t, restore(tr))
	ok(t, tr.CheckContent(ctx))
}

// kopia/kopia#3492 and minio/minio#11527. Simulate a lagging replica
// by copying the seed once and withholding the primary's delete marker.
// A cached original and an intact release cannot authorize a new snapshot.
func TestMinIODeletedSource(t *testing.T) {
	ctx := t.Context()
	db, replica := localMinIO(t), localMinIO(t)
	peer := otherMinIOClient(t, db)
	_, err := db.Client.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
		Bucket: &db.Bucket, VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled},
	})
	ok(t, err)
	const source = "input/project.zip"
	raw := storedSource(t, "old")
	sum := api.Hash(raw)
	for _, dest := range []*store.S3{db, replica} {
		ok(t, store.Save(ctx, dest, source, raw, ""))
	}
	target, err := NewSnapshotTarget("releases/{version_id}.zip", "private", db.Bucket, "", true)
	ok(t, err)
	tr := Tree{Root: "private/app", DB: db, SourceDB: db, SourceZIPs: map[string]string{sum: source}, Snapshot: target, Cache: NewCache(1 << 20)}
	first, err := tr.LinkZIP(ctx, "0", sum)
	ok(t, err)
	warm, err := tr.Open(ctx, first.ID)
	ok(t, err)
	verifyDiskFile(t, warm, "/main", []byte("old"))
	cold := tr
	cold.Cache, cold.DB, cold.SourceDB = nil, peer, peer
	receipt, err := cold.VerifySnapshot(ctx, first.ID, "")
	ok(t, err)
	update := func(node *Tree) (api.Revision, error) {
		return node.WriteContent(ctx, "/added", first.ID, "edit", false, strings.NewReader("new"))
	}
	reject := func() {
		t.Helper()
		for _, node := range []*Tree{&tr, &cold} {
			if _, err := update(node); err == nil {
				t.Fatal("published with an unavailable unchanged member")
			}
			if _, err := node.VerifySnapshot(ctx, first.ID, ""); err == nil {
				t.Fatal("confirmed a snapshot without a valid source")
			}
		}
		history, err := cold.History(ctx)
		ok(t, err)
		if len(history) != 1 || history[0].ID != first.ID {
			t.Fatal("failed edit changed history")
		}
		ok(t, peer.Walk(ctx, "releases/", func(k string, _ time.Time) error {
			if k != receipt.Key {
				t.Fatal("produced an invalid release")
			}
			return nil
		}))
		data, _, err := store.Read(ctx, peer, receipt.Key)
		ok(t, err)
		if api.Hash(data) != receipt.SHA256 {
			t.Fatal("changed the previous release")
		}
	}
	ok(t, peer.Delete(ctx, source))
	if _, _, err := store.Read(ctx, db, source); !errors.Is(err, Missing) {
		t.Fatal("expected a hidden source version")
	}
	reject()
	wrong := storedSource(t, "bad")
	if len(wrong) != len(raw) {
		t.Fatal("expected equal-length ZIPs")
	}
	ok(t, store.Save(ctx, peer, source, wrong, ""))
	reject()
	recovered, _, err := store.Read(ctx, replica, source)
	ok(t, err)
	if api.Hash(recovered) != sum {
		t.Fatal("wrong replica seed")
	}
	ok(t, peer.Delete(ctx, source))
	ok(t, store.Save(ctx, peer, source, recovered, ""))
	tip, err := update(&cold)
	ok(t, err)
	retry, err := update(&tr)
	ok(t, err)
	if retry != tip || tip.Parent != first.ID {
		t.Fatal("failed requests consumed the receipt or duplicated a revision")
	}
	x, err := cold.Open(ctx, tip.ID)
	ok(t, err)
	verifyDiskFile(t, x, "/main", []byte("old"))
	verifyDiskFile(t, x, "/added", []byte("new"))
	again, err := cold.VerifySnapshot(ctx, first.ID, "")
	ok(t, err)
	if again != receipt {
		t.Fatal("source recovery changed the historical receipt")
	}
	_, err = cold.VerifySnapshot(ctx, tip.ID, "")
	ok(t, err)
	ok(t, tr.CheckContent(ctx))
}
