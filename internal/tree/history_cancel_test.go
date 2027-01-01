package tree

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

type stalledHistoryRead struct {
	store.Store
	key     string
	stopped chan error
}

func (s stalledHistoryRead) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if key != s.key {
		return s.Store.Get(ctx, key, off, n)
	}
	<-ctx.Done()
	s.stopped <- ctx.Err()
	return nil, "", ctx.Err()
}

func TestCachedHistoryFailureCancelsRead(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tr := Tree{Root: "app", DB: store.NewSimStore(25), Cache: NewCache(1 << 20)}
	x := Tx{Tree: &tr, ctx: ctx}
	var older, newer Receipt
	older.ID = ID()
	newer.ID, newer.Parent = ID(), older.ID
	block := func(r Receipt) historyBlock {
		b := historyBlock{Key: "history/" + ID(), Count: 1}
		rows := []Receipt{r}
		b.IDs, b.Tokens = historyHints(rows)
		ok(t, store.Save(ctx, tr.DB, tr.Key(b.Key), JSON(rows), ""))
		return b
	}
	cold, warm := block(newer), block(older)
	_, err := x.readBlock(ctx, warm)
	ok(t, err)
	// A later head now requires a checksum absent from the cached row.
	// The cold read can finish only if the failed check cancels its context.
	warm.CheckVersion = 1
	x.Head.Blocks = []historyBlock{cold, warm}
	stopped := make(chan error, 1)
	tr.DB = stalledHistoryRead{tr.DB, tr.Key(cold.Key), stopped}
	if _, err := x.History(); !IsMetadataError(err) || ctx.Err() != nil {
		t.Fatalf("history returned %v with parent error %v", err, ctx.Err())
	}
	select {
	case err := <-stopped:
		if err != context.Canceled {
			t.Fatalf("cold read returned %v", err)
		}
	default:
		t.Fatal("history did not join the cold read")
	}
}

func TestMixedHistoryChecks(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(95)
	tr := Tree{DB: db, Root: "app", Cache: NewCache(2 << 20)}
	rows := make([]Receipt, 2)
	rows[0].ID, rows[1].ID = ID(), ID()
	rows[0].Parent, rows[0].Token, rows[0].Hash = rows[1].ID, ID(), ID()
	b := historyBlock{Key: "history/" + ID(), Count: 2}
	b.IDs, b.Tokens = historyHints(rows)
	raw := JSON([]json.RawMessage{checkedRecord(b.Key, JSON(rows[0])), JSON(rows[1])})
	ok(t, store.Save(ctx, db, tr.Key(b.Key), raw, ""))
	x := Tx{Tree: &tr, ctx: ctx, Head: Head{Blocks: []historyBlock{b}}}
	for range 2 {
		got, err := x.History()
		ok(t, err)
		if len(got) != 2 || got[1] != rows[1] {
			t.Fatal("legacy receipt inherited retry fields")
		}
		got[0].Hash = ""
	}
	x.Head.Blocks[0].CheckVersion = 1
	if _, err := x.History(); !IsMetadataError(err) {
		t.Fatal("accepted legacy row without checksum")
	}
	x.Head.Blocks[0].Count = 1
	got, err := x.History()
	ok(t, err)
	if len(got) != 1 || got[0] != rows[0] || db.Gets != 1 {
		t.Fatal("wrong cached prefix", db.Gets)
	}
}
