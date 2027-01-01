package tree

import (
	"bytes"
	"fmt"
	"io"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

func TestCheckpointOlderReceipt(t *testing.T) {
	const keep = 41
	for _, count := range []int{4, historyEntries + 3, keep + 2} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			ctx := t.Context()
			db := store.NewSimStore(4)
			tr := Tree{DB: db, Root: "app", Keep: keep}
			write := func() {
				tx, err := tr.Open(ctx, "")
				ok(t, err)
				_, err = tx.Commit(ID(), "request")
				ok(t, err)
			}
			var full, delta bytes.Buffer
			write()
			ok(t, tr.BackupMetadata(ctx, &full))
			base := io.NewSectionReader(bytes.NewReader(full.Bytes()), 0, int64(full.Len()))
			write()
			write()
			ok(t, tr.BackupMetadataSince(ctx, &delta, base))
			latest := io.NewSectionReader(bytes.NewReader(delta.Bytes()), 0, int64(delta.Len()))

			// A legacy writer lost the second commit's retry identity.
			// The checkpoint tip and the entire chain of revision IDs survive.
			tx, err := tr.Open(ctx, "")
			ok(t, err)
			tx.Head.History[1].Token = ID()
			ok(t, store.Save(ctx, db, tr.Key("head"), encodeHead(tx.Head), tx.tag))
			for i := 3; i < count; i++ {
				write()
			}
			ok(t, tr.Check(ctx))
			_, _, err = tr.Checkpoint(ctx, latest, base)
			if count == keep+2 {
				// Only the checkpoint tip remains. Earlier receipts have expired.
				ok(t, err)
			} else if !IsMetadataError(err) {
				t.Fatal("accepted a changed receipt behind the checkpoint", err)
			}
		})
	}
}
