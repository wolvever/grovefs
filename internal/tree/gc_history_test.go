package tree

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

func TestCollectionRejectsSkippedHistory(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(541)
	tr := Tree{DB: db, Root: "project", Keep: 64}
	base := "0"
	for i := range 67 {
		r, err := tr.WriteContent(ctx, "/x", base, "", false, strings.NewReader(fmt.Sprint(i)))
		ok(t, err)
		base = r.ID
	}
	// A shortened final block is legal. Shortening an interior block
	// would make a retained revision and its only payload look obsolete.
	ok(t, tr.Check(ctx))
	x, err := tr.Open(ctx, "")
	ok(t, err)
	if len(x.Head.Blocks) != 2 || x.Head.Blocks[1].Count >= historyEntries {
		t.Fatal("expected a partially retained final block")
	}
	records, err := x.History()
	ok(t, err)
	index := len(x.Head.History) + x.Head.Blocks[0].Count - 1
	skipped := records[index].ID
	view := tr.Key("views/" + skipped)
	x.Head.Blocks[0].Count--
	raw := encodeHead(x.Head)
	ok(t, store.Save(ctx, db, tr.Key("head"), raw, x.tag))
	puts, deletes := db.Puts, db.Deletes
	if err := tr.Check(ctx); !IsMetadataError(err) {
		t.Errorf("check accepted broken history: %v", err)
	}
	if err := tr.BackupMetadata(ctx, io.Discard); !IsMetadataError(err) {
		t.Errorf("backup accepted broken history: %v", err)
	}
	for _, age := range []time.Duration{3 * time.Hour, 25 * time.Hour} {
		if n, err := tr.Collect(ctx, db.Advance(age)); n != 0 || !IsMetadataError(err) {
			t.Errorf("collector removed %d objects from broken history: %v", n, err)
		}
	}
	if _, _, err := store.Read(ctx, db, view); err != nil {
		t.Errorf("lost retained view: %v", err)
	}
	if db.Puts != puts || db.Deletes != deletes {
		t.Fatal("maintenance changed the damaged store")
	}
	db.DeleteKeyRaw(tr.Key("head"))
	if err := tr.RestoreHead(ctx, raw); !IsMetadataError(err) {
		t.Fatalf("restored broken history: %v", err)
	}
}

// An embedded server may use the same store for source ZIPs and private
// objects. A prefix alone is not evidence that PackFS owns a key.
func TestCollectionLeavesUnknownObjects(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(467)
	tr := Tree{DB: db, SourceDB: db, Root: "project"}
	base, err := tr.WriteContent(ctx, "/x", "0", "", false, strings.NewReader("old"))
	ok(t, err)
	folder := "uploads/" + ID() + "/"
	unknown := []string{
		folder + "source.zip", folder + "next/0", folder + "unknown.blob", folder + "01",
		folder + "10000.blob", "views/" + ID() + ".bak", "pages/a", "gc/index", "history/full.zip",
	}
	orphan := []string{
		folder + "0", folder + "9999.blob", folder + ID(), folder + ID() + ".blocks",
		folder + "plan", folder + "ticket", folder + "ticket-v2",
		"views/" + ID(), "pages/" + ID(), "gc/" + ID(), "history/" + ID(),
	}
	raw := storedSource(t, "source")
	sum := store.Hash(raw)
	for _, key := range append(unknown, orphan...) {
		ok(t, store.Save(ctx, db, tr.Key(key), raw, ""))
	}
	tr.SourceZIPs = map[string]string{sum: tr.Key(unknown[0])}
	_, err = tr.LinkZIP(ctx, base.ID, sum)
	ok(t, err)
	for _, age := range []time.Duration{3 * time.Hour, 25 * time.Hour} {
		_, err = tr.Collect(ctx, db.Advance(age))
		ok(t, err)
	}
	for _, key := range orphan {
		if _, _, err = store.Read(ctx, db, tr.Key(key)); !errors.Is(err, Missing) {
			t.Errorf("kept orphan %q: %v", key, err)
		}
	}
	for _, key := range unknown {
		if _, _, err = store.Read(ctx, db, tr.Key(key)); err != nil {
			t.Errorf("lost unknown key %q: %v", key, err)
		}
	}
	ok(t, tr.CheckContent(ctx))
}
