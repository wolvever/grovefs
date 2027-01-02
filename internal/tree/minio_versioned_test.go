package tree

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/wolvever/packfs/internal/store"
)

// Use only localMinIO. A delete marker hides a head but leaves its
// versions intact. The known good version is recorded before the fault.
func TestMinIOVersionedHead(t *testing.T) {
	ctx := t.Context()
	a := localMinIO(t)
	b := otherMinIOClient(t, a)
	_, err := a.Client.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
		Bucket:                  &a.Bucket,
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled},
	})
	ok(t, err)
	warm := Tree{Root: "versioned", DB: a, Cache: NewCache(1 << 20)}
	peer := Tree{Root: warm.Root, DB: b}
	first, err := warm.WriteContent(ctx, "/main", "0", "first", false, strings.NewReader("old"))
	ok(t, err)
	tip, err := peer.WriteContent(ctx, "/main", first.ID, "edit", false, strings.NewReader("new"))
	ok(t, err)
	x, err := warm.Open(ctx, "")
	ok(t, err)
	verifyDiskFile(t, x, "/main", []byte("new"))
	key := warm.Key("head")
	raw, tag, err := store.Read(ctx, a, key)
	ok(t, err)
	head := &s3.HeadObjectInput{Bucket: &a.Bucket, Key: &key}
	live, err := b.Client.HeadObject(ctx, head)
	ok(t, err)
	version := aws.ToString(live.VersionId)
	if version == "" || version == "null" || tag == "" || tag != aws.ToString(live.ETag) {
		t.Fatal("expected a versioned head with the observed tag")
	}

	ok(t, a.Delete(ctx, key))
	if _, _, err = store.Read(ctx, b, key); !errors.Is(err, store.Missing) {
		t.Fatal("ordinary GET reached a deleted version", err)
	}
	ok(t, b.Walk(ctx, key, func(string, time.Time) error { return errors.New("ordinary LIST exposed a hidden head") }))
	if err = store.Save(ctx, b, key, []byte("stale"), tag); !errors.Is(err, store.Conflict) && !errors.Is(err, store.Missing) {
		t.Fatal("unexpected conditional write result on a delete marker", err)
	}
	for _, node := range []*Tree{&warm, &peer} {
		if _, err = node.Open(ctx, ""); !errors.Is(err, errMissingHead) {
			t.Fatal("surviving revisions failed to block opening the root", err)
		}
		if _, err = node.WriteContent(ctx, "/main", "0", "reset", false, strings.NewReader("lost")); !errors.Is(err, errMissingHead) {
			t.Fatal("surviving revisions failed to block reinitialization", err)
		}
	}
	gens, err := b.Client.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: &b.Bucket, Prefix: &key})
	ok(t, err)
	if aws.ToBool(gens.IsTruncated) || len(gens.DeleteMarkers) != 1 ||
		aws.ToString(gens.DeleteMarkers[0].Key) != key || !aws.ToBool(gens.DeleteMarkers[0].IsLatest) {
		t.Fatal("expected a current delete marker")
	}
	found := false
	for _, v := range gens.Versions {
		if aws.ToString(v.Key) == key && aws.ToString(v.VersionId) == version && !aws.ToBool(v.IsLatest) {
			found = true
		}
	}
	if !found {
		t.Fatal("version listing lost the recorded head")
	}
	old, err := b.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: &b.Bucket, Key: &key, VersionId: &version})
	ok(t, err)
	recovered, err := io.ReadAll(old.Body)
	ok(t, finishRead(old.Body, err))
	if !bytes.Equal(raw, recovered) || aws.ToString(old.VersionId) != version {
		t.Fatal("wrong head in the recorded version")
	}

	// No other writers run during the repair. A new version can have
	// the same ETag as the original when the bytes are identical.
	ok(t, store.Save(ctx, b, key, recovered, ""))
	reader := otherMinIOClient(t, a)
	current, err := reader.Client.HeadObject(ctx, head)
	ok(t, err)
	if id := aws.ToString(current.VersionId); id == "" || id == version || id == "null" {
		t.Fatal("repair did not produce a distinct head version")
	}
	data, _, err := store.Read(ctx, reader, key)
	ok(t, err)
	if !bytes.Equal(raw, data) {
		t.Fatal("repaired head differs from the recorded head")
	}
	cold := Tree{Root: warm.Root, DB: reader}
	for pin, want := range map[string]string{"": "new", first.ID: "old"} {
		x, err = cold.Open(ctx, pin)
		ok(t, err)
		if pin == "" && x.ID != tip.ID || pin != "" && x.ID != pin {
			t.Fatal("wrong revision after repair")
		}
		verifyDiskFile(t, x, "/main", []byte(want))
	}
	retry, err := cold.WriteContent(ctx, "/main", first.ID, "edit", false, strings.NewReader("new"))
	ok(t, err)
	if retry != tip {
		t.Fatal("repair lost the original receipt")
	}
	ok(t, cold.CheckContent(ctx))
}
