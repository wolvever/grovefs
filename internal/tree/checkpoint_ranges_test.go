package tree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

func snapshotCheckpoint(t testing.TB, tr *Tree) *BackupCheckpoint {
	t.Helper()
	var buf bytes.Buffer
	if err := tr.BackupMetadata(t.Context(), &buf); err != nil {
		t.Fatal(err)
	}
	r := io.NewSectionReader(bytes.NewReader(buf.Bytes()), 0, int64(buf.Len()))
	cp, same, err := tr.Checkpoint(t.Context(), r, nil)
	if err != nil || !same {
		t.Fatal("invalid checkpoint", err)
	}
	return cp
}

func TestCheckpointRangeGap(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(38)
	x, _ := fragmentedSnapshot(t, db, 12)
	cp := snapshotCheckpoint(t, x.Tree)
	ok(t, x.CheckAgainst(ctx, cp, false))
	// Change only the unused gap. Frame hashes and the head still agree.
	k := x.Key(x.Pages[0].Key)
	raw, tag, err := store.Read(ctx, db, k)
	ok(t, err)
	offset := bytes.Index(raw, []byte("unused"))
	if offset < 0 {
		t.Fatal("missing gap")
	}
	raw[offset] ^= 1
	ok(t, store.Save(ctx, db, k, raw, tag))
	ok(t, x.Tree.Check(ctx))
	if !IsMetadataError(x.CheckAgainst(ctx, cp, false)) {
		t.Fatal("range reads masked a changed group")
	}
}

func BenchmarkCheckpointRanges(b *testing.B) {
	x, _ := fragmentedSnapshot(b, store.NewSimStore(38), 32)
	cp := snapshotCheckpoint(b, x.Tree)
	s := &slowPageStore{Store: x.DB}
	x.DB = s
	for b.Loop() {
		if err := x.CheckAgainst(b.Context(), cp, false); err != nil {
			b.Fatal(err)
		}
	}
	if int(s.reads.Load()) != 32*b.N || s.active.Load() != 0 || s.peak.Load() > 6 {
		b.Fatal("wrong number of page reads or leaked worker", s.reads.Load(), s.peak.Load())
	}
	b.ReportMetric(float64(s.peak.Load()), "peak/op")
	b.ReportMetric(float64(s.reads.Load())/float64(b.N), "reads/op")
}

// A whole-group GET fails while a sibling waits for cancellation.
// Both must finish before CheckAgainst returns.
type failWholeGroup struct{ *slowPageStore }

func (s failWholeGroup) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if n >= 0 {
		return s.Store.Get(ctx, key, off, n)
	}
	return s.slowPageStore.Get(ctx, key, off, n)
}

func TestCheckpointGroupFailure(t *testing.T) {
	db := store.NewSimStore(39)
	x, _ := fragmentedSnapshot(t, db, 12)
	cp := snapshotCheckpoint(t, x.Tree)
	s := &slowPageStore{Store: db, fail: true}
	x.DB = failWholeGroup{s}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	err := x.CheckAgainst(ctx, cp, false)
	if !errors.Is(err, store.ErrSimInjected) || s.active.Load() != 0 {
		t.Fatal("failed to stop peer readers", err, s.active.Load())
	}
	x.DB = db
	ok(t, x.CheckAgainst(ctx, cp, false))
}

func TestCheckpointGroupEviction(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		db := store.NewSimStore(40)
		x, _ := fragmentedSnapshot(t, db, 1)
		cp := snapshotCheckpoint(t, x.Tree)
		meter := &pageRanges{Store: db}
		x.DB = &checkpointStore{Store: meter, prefix: x.Key(""), expected: cp.digests, remaining: maps.Clone(cp.digests)}
		scan := pageScan{groups: NewCache(1)} // Force eviction between spans.
		last := x.Pages[2]
		want := [2]int64{last.Start, last.Length}
		if legacy {
			last.SHA256 = ""
			want = [2]int64{0, -1}
		}
		for i := range x.Pages {
			_, err := scan.next(x, x.Pages[i:])
			ok(t, err)
		}
		if len(meter.reads) != 2 || meter.reads[0] != [2]int64{0, -1} || meter.reads[1] != want {
			t.Fatalf("legacy=%t: %v", legacy, meter.reads)
		}
	}
}
