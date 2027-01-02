package tree

import (
	"bytes"
	"fmt"
	"io"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

// Keep the same last edit. Measure how much work depends on retained
// history even when only one revision separates the backup and the head.
func BenchmarkRecovery(b *testing.B) {
	ctx := b.Context()
	db := &recoveryMeter{SimStore: store.NewSimStore(1)}
	tr := Tree{DB: db, Root: "bench", Keep: 512, GroupPages: true}
	base := "0"
	for i := 1; i <= 500; i++ {
		measure := i == 2 || i == 100 || i == 500
		var full bytes.Buffer
		if measure {
			if err := tr.BackupMetadata(ctx, &full); err != nil {
				b.Fatal(err)
			}
		}
		data := bytes.Repeat([]byte{byte(i)}, 4096)
		rev, err := tr.WriteContent(ctx, "/main", base, "", false, bytes.NewReader(data))
		if err != nil || rev.Parent != base {
			b.Fatal(i, err, rev.Parent)
		}
		base = rev.ID
		if !measure {
			continue
		}
		saved := io.NewSectionReader(bytes.NewReader(full.Bytes()), 0, int64(full.Len()))
		bench := func(name string, fn func() error) {
			b.Run(fmt.Sprintf("%s/%d", name, i), func(b *testing.B) {
				db.Gets = 0
				db.read.Store(0)
				db.lists.Store(0)
				puts := db.Puts
				for b.Loop() {
					if err := fn(); err != nil {
						b.Fatal(err)
					}
				}
				if db.Puts != puts || db.Deletes != 0 {
					b.Fatal("unexpected store mutation")
				}
				b.ReportMetric(float64(db.Gets)/float64(b.N), "GET/op")
				b.ReportMetric(float64(db.read.Load())/float64(b.N), "read-B/op")
				b.ReportMetric(float64(db.lists.Load())/float64(b.N), "LIST/op")
			})
		}
		var snapshot bytes.Buffer
		if err := tr.BackupMetadata(ctx, &snapshot); err != nil {
			b.Fatal(err)
		}
		current := io.NewSectionReader(bytes.NewReader(snapshot.Bytes()), 0, int64(snapshot.Len()))
		checkpoint, same, err := tr.Checkpoint(ctx, current, nil)
		if err != nil || !same {
			b.Fatal("checkpoint mismatch", err)
		}
		bench("Checkpoint", func() error { return tr.CheckAgainst(ctx, checkpoint, false) })
		bench("CheckpointContent", func() error { return tr.CheckAgainst(ctx, checkpoint, true) })
		bench("Full", func() error { return tr.BackupMetadata(ctx, io.Discard) })
		bench("Differential", func() error { return tr.BackupMetadataSince(ctx, io.Discard, saved) })
		bench("Check", func() error { return tr.Check(ctx) })
		bench("Verify", func() error { return tr.CheckContent(ctx) })
	}
}
