package tree

import (
	"bytes"
	"io"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

// Include ZIP verification and the actual no-change decision, before any
// optional deep check. Both cases point at the same 100-revision history.
func BenchmarkCheckpointArchive(b *testing.B) {
	ctx := b.Context()
	db := store.NewSimStore(41)
	x, _ := fragmentedSnapshot(b, db, 16)
	tr := x.Tree
	save := func(base *io.SectionReader) *io.SectionReader {
		var buf bytes.Buffer
		if err := tr.BackupMetadataSince(ctx, &buf, base); err != nil {
			b.Fatal(err)
		}
		return io.NewSectionReader(bytes.NewReader(buf.Bytes()), 0, int64(buf.Len()))
	}
	var base *io.SectionReader
	for i := 1; i < 100; i++ {
		if i == 50 {
			base = save(nil)
		}
		tx, err := tr.Open(ctx, "")
		if err != nil {
			b.Fatal(err)
		}
		if _, err = tx.Commit(ID(), "edit"); err != nil {
			b.Fatal(err)
		}
	}
	bench := func(name string, prior *io.SectionReader) {
		top := save(prior)
		b.Run(name, func(b *testing.B) {
			before, puts := db.Gets, db.Puts
			for b.Loop() {
				if _, same, err := tr.Checkpoint(ctx, top, prior); err != nil || !same {
					b.Fatal("checkpoint changed", err)
				}
			}
			if db.Gets-before != int64(b.N) || db.Puts != puts {
				b.Fatal("expected one head read per check")
			}
			b.ReportMetric(float64(db.Gets-before)/float64(b.N), "GET/op")
		})
	}
	bench("Full", nil)
	bench("Differential", base)
}
