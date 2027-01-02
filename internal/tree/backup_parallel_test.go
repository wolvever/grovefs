package tree

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

func repairFixture(t testing.TB, fail bool) (func(context.Context) error, *slowPageStore, *store.SimStore) {
	t.Helper()
	db := store.NewSimStore(39)
	x, id := fragmentedSnapshot(t, db, 32)
	var archive bytes.Buffer
	if err := x.BackupMetadata(t.Context(), &archive); err != nil {
		t.Fatal(err)
	}
	if fail {
		if err := db.Delete(t.Context(), x.Key("views/"+id)); err != nil {
			t.Fatal(err)
		}
	}
	probe := &slowPageStore{Store: db, fail: fail}
	x.DB = struct {
		*slowPageStore
		store.Direct
	}{probe, nil}
	return func(ctx context.Context) error {
		return x.RestoreMetadata(ctx, bytes.NewReader(archive.Bytes()), int64(archive.Len()))
	}, probe, db
}

func TestRepairReadFailure(t *testing.T) {
	restore, probe, db := repairFixture(t, true)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	puts := db.Puts
	if err := restore(ctx); !errors.Is(err, store.ErrSimInjected) || probe.active.Load() != 0 || db.Puts != puts {
		t.Fatal("failed to cancel verification before publication", err, probe.active.Load(), db.Puts-puts)
	}
}

func BenchmarkRepairGroups(b *testing.B) {
	restore, probe, db := repairFixture(b, false)
	puts := db.Puts
	for b.Loop() {
		if err := restore(b.Context()); err != nil {
			b.Fatal(err)
		}
	}
	if probe.active.Load() != 0 || probe.peak.Load() > 6 || db.Puts != puts {
		b.Fatal("unexpected verification workers or writes")
	}
	b.ReportMetric(float64(probe.peak.Load()), "peak/op")
	b.ReportMetric(float64(probe.reads.Load())/float64(b.N), "reads/op")
}
