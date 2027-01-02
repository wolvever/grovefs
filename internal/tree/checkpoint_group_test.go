package tree

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

func TestCheckpointGroupReads(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(40)
	x, _ := fragmentedSnapshot(t, db, 1)
	cp := snapshotCheckpoint(t, x.Tree)
	meter := &pageRanges{Store: db}
	x.DB = meter
	for range 2 {
		meter.reads = nil
		ok(t, x.CheckAgainst(ctx, cp, false))
		if len(meter.reads) != 1 || meter.reads[0] != [2]int64{0, -1} {
			t.Fatalf("expected one complete group per cold check: %v", meter.reads)
		}
	}
	// The fixture has frame hashes but no empty-file content digests.
	if x.CheckAgainst(ctx, cp, true) == nil {
		t.Fatal("group verification masked a missing file digest")
	}
	// A checkpoint may predate a page group. The ordinary reader must
	// still request only the retained ranges in that case.
	delete(cp.digests, x.Pages[0].Key)
	meter.reads = nil
	ok(t, x.CheckAgainst(ctx, cp, false))
	if len(meter.reads) != 2 || meter.reads[0][1] <= 0 || meter.reads[1][1] <= 0 {
		t.Fatal("unexpected ranges outside the checkpoint", meter.reads)
	}
}

func TestCheckpointGroupReadFaults(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(40)
	x, _ := fragmentedSnapshot(t, db, 1)
	key := x.Key(x.Pages[0].Key)
	cp := snapshotCheckpoint(t, x.Tree)
	x.DB = interruptedSalvage{db, key}
	if err := x.CheckAgainst(ctx, cp, false); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("ignored short read", err)
	}
	x.DB = closeFaultStore{db, key}
	if err := x.CheckAgainst(ctx, cp, false); !errors.Is(err, store.ErrSimInjected) {
		t.Fatal("ignored close error", err)
	}
	x.DB = db
	ok(t, x.CheckAgainst(ctx, cp, false))

	// Legacy objects larger than the group bound still need a full
	// streamed verification, including the suffix outside the buffer.
	raw, tag, err := store.Read(ctx, db, key)
	ok(t, err)
	raw = append(raw, bytes.Repeat([]byte("x"), maxPageGroup)...)
	ok(t, store.Save(ctx, db, key, raw, tag))
	cp = snapshotCheckpoint(t, x.Tree)
	ok(t, x.CheckAgainst(ctx, cp, false))
	raw, tag, err = store.Read(ctx, db, key)
	ok(t, err)
	raw[len(raw)-1] ^= 1
	ok(t, store.Save(ctx, db, key, raw, tag))
	if !IsMetadataError(x.CheckAgainst(ctx, cp, false)) {
		t.Fatal("accepted damaged suffix")
	}
}

func TestRepairGroupReads(t *testing.T) {
	restore, probe, db := repairFixture(t, false)
	puts := db.Puts
	ok(t, restore(t.Context()))
	if probe.reads.Load() != 64 || probe.active.Load() != 0 || probe.peak.Load() > 6 || db.Puts != puts {
		t.Fatal("expected 32 preflight and 32 cold reads", probe.reads.Load(), probe.peak.Load())
	}
}
