package tree

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

// A changed request hash leaves both lookup hints and the parent chain
// intact. It must never turn a different request into a successful retry.
func TestHistoryReceiptIntegrity(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(95)
	tr := Tree{DB: db, Root: "app", Keep: 41}
	for i := range 46 {
		x, err := tr.Open(ctx, "")
		ok(t, err)
		_, err = x.Commit(fmt.Sprint(i), store.Hash([]byte{byte(i)}))
		ok(t, err)
	}
	x, err := tr.Open(ctx, "")
	ok(t, err)
	b := x.Head.Blocks[0]
	key := tr.Key(b.Key)
	raw, tag, err := store.Read(ctx, db, key)
	ok(t, err)
	var rows []Receipt
	ok(t, json.Unmarshal(raw, &rows)) // Previous reader.
	if len(rows) != historyEntries || b.Count >= len(rows) {
		t.Fatal("need a partially retained history block")
	}
	r := rows[b.Count-1]
	changed := "a"
	if r.Hash[0] == 'a' {
		changed = "b"
	}
	hash := changed + r.Hash[1:]
	bad := bytes.Replace(raw, []byte(r.Hash), []byte(hash), 1)
	ok(t, store.Save(ctx, db, key, bad, tag))
	tr.Cache = NewCache(1 << 20)
	short := b
	short.Count--
	_, err = x.readBlock(ctx, short)
	ok(t, err) // The damaged row has expired for this reader.
	if _, err = x.Check("", r.Token, hash); !IsMetadataError(err) {
		t.Errorf("retry trusted a changed request: %v", err)
	}
	tr.Cache = nil
	if _, err = tr.History(ctx); !IsMetadataError(err) {
		t.Errorf("history accepted a changed receipt: %v", err)
	}
	puts, deletes := db.Puts, db.Deletes
	if _, err = tr.Collect(ctx, db.Now()); !IsMetadataError(err) || db.Puts != puts || db.Deletes != deletes {
		t.Fatalf("collection trusted damaged history: %v", err)
	}
}
