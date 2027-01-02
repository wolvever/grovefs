package tree

import (
	"bytes"
	"io"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

func TestCheckpointExpiredReceipt(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(44)
	tr := Tree{DB: db, Root: "project", Keep: 41}
	commit := func() {
		x, err := tr.Open(ctx, "")
		ok(t, err)
		_, err = x.Commit(ID(), "edit")
		ok(t, err)
	}
	for range tr.Keep + 1 {
		commit()
	}
	var buf bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &buf))
	saved := io.NewSectionReader(bytes.NewReader(buf.Bytes()), 0, int64(buf.Len()))

	// A longer retention period can keep new revisions. It cannot
	// bring back a receipt that had expired before this checkpoint.
	tr.Keep += 2
	commit()
	_, same, err := tr.Checkpoint(ctx, saved, nil)
	ok(t, err)
	if same {
		t.Fatal("expected a newer revision")
	}

	// Restore the old count while the full block and view still exist.
	// The parent chain, hints and checksums all remain valid.
	x, err := tr.Open(ctx, "")
	ok(t, err)
	if len(x.Head.Blocks) != 1 || x.Head.Blocks[0].Count != historyEntries-1 {
		t.Fatal("expected one expired receipt")
	}
	x.Head.Blocks[0].Count++
	ok(t, store.Save(ctx, db, x.Key("head"), storedHead(x.Head), x.tag))
	ok(t, tr.Check(ctx))
	if _, _, err := tr.Checkpoint(ctx, saved, nil); !IsMetadataError(err) {
		t.Fatal("accepted a receipt that expired before the checkpoint", err)
	}
}
