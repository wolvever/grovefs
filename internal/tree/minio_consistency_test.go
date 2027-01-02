package tree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

// Change the archive after its members and the replica inventory passed
// preflight, before recovery reads a missing object for the final PUT.
type changeAfterInventory struct {
	*store.S3
	member []byte
}

func (s *changeAfterInventory) WalkSizes(ctx context.Context, prefix string, visit func(string, time.Time, int64) error) error {
	err := s.S3.WalkSizes(ctx, prefix, visit)
	if err == nil && s.member != nil {
		s.member[0] ^= 1
		s.member = nil
	}
	return err
}

func TestMinIOReplicaConsistency(t *testing.T) {
	ctx := t.Context()
	primary, replica := localMinIO(t), localMinIO(t)
	src := Tree{DB: primary, Root: "project"}
	dst := Tree{DB: replica, Root: src.Root}
	publish := func(base, data string) (string, string) {
		t.Helper()
		rev, err := src.WriteContent(ctx, "/main", base, data, false, strings.NewReader(data))
		ok(t, err)
		x, err := src.Open(ctx, rev.ID)
		ok(t, err)
		return rev.ID, src.Key(verifyDiskFile(t, x, "/main", []byte(data)))
	}
	deliver := func(key string) {
		t.Helper()
		payload, _, err := store.Read(ctx, primary, key)
		ok(t, err)
		ok(t, store.Save(ctx, replica, key, payload, ""))
	}
	var full, delta bytes.Buffer
	base := func() *io.SectionReader {
		return io.NewSectionReader(bytes.NewReader(full.Bytes()), 0, int64(full.Len()))
	}
	first, old := publish("0", "old")
	ok(t, src.BackupMetadata(ctx, &full))
	tip, newer := publish(first, "new")
	ok(t, src.BackupMetadataSince(ctx, &delta, base()))
	want, err := src.History(ctx)
	ok(t, err)
	restore := func() error {
		return dst.RestoreMetadataWithBase(ctx, bytes.NewReader(delta.Bytes()), int64(delta.Len()), "", base())
	}
	deliver(newer)
	if err := restore(); !errors.Is(err, Missing) {
		t.Fatal("accepted delayed historical payload", err)
	}
	deliver(old)

	// The older view exists only in the full base. A damaged create-only
	// object would keep a subsequent restore from using the trusted copy.
	key := src.Key("views/" + first)
	raw, _, err := store.Read(ctx, primary, key)
	ok(t, err)
	off := bytes.Index(full.Bytes(), raw)
	if off < 0 {
		t.Fatal("missing full member")
	}
	change := &changeAfterInventory{replica, full.Bytes()[off : off+len(raw)]}
	dst.DB = change
	if err := restore(); !IsMetadataError(err) || change.member != nil {
		t.Fatal("did not detect altered base", err)
	}
	for _, k := range []string{key, dst.Key("head")} {
		if _, _, err := store.Read(ctx, replica, k); !errors.Is(err, Missing) {
			t.Error("left poisoned recovery object", k, err)
		}
	}
	copy(full.Bytes()[off:], raw)
	dst.DB = replica
	if _, err := dst.Collect(ctx, time.Now().Add(72*time.Hour)); !errors.Is(err, Missing) {
		t.Fatal("collected unpublished replica", err)
	}
	ok(t, restore())
	got, err := dst.History(ctx)
	ok(t, err)
	if !slices.Equal(got, want) {
		t.Fatal("different receipts after retry")
	}
	for id, data := range map[string]string{first: "old", tip: "new"} {
		x, err := dst.Open(ctx, id)
		ok(t, err)
		verifyDiskFile(t, x, "/main", []byte(data))
	}
	ok(t, dst.CheckContent(ctx))
}
