package tree

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

func TestReceiptAgreement(t *testing.T) {
	ctx := t.Context()
	for _, fault := range []string{"gap", "time", "parent", "block", "boundary", "pinned"} {
		t.Run(fault, func(t *testing.T) {
			db := store.NewSimStore(313)
			tr := Tree{DB: db, Root: "app", Cache: NewCache(1 << 20)}
			count := 3
			if fault == "block" || fault == "boundary" {
				count += historyEntries
			}
			tip := "0"
			for i := range count {
				r, err := tr.WriteContent(ctx, "/f", tip, fmt.Sprint(i), false, strings.NewReader(fmt.Sprint(i)))
				ok(t, err)
				tip = r.ID
			}
			x, err := tr.Open(ctx, "")
			ok(t, err)
			if fault == "pinned" {
				old, err := x.At(x.Parent)
				ok(t, err)
				puts := db.Puts
				if _, err := old.Commit("new", "new"); !errors.Is(err, Conflict) || db.Puts != puts {
					t.Fatalf("pinned commit wrote %d objects, err %v", db.Puts-puts, err)
				}
				return
			}
			// Damage valid JSON without changing the immutable view ID.
			raw, tag, err := store.Read(ctx, db, tr.Key("head"))
			ok(t, err)
			h, err := decodeHead(raw)
			ok(t, err)
			switch fault {
			case "gap":
				h.History = []Receipt{h.History[0], h.History[2]}
			case "time":
				h.History[0].Created = h.History[0].Created.Add(time.Second)
			case "parent":
				// Keep the head internally consistent. The view still has
				// the original parent, even on a warm reader.
				h.History = h.History[:1]
				h.History[0].Parent = ID()
			case "boundary":
				h.History = h.History[:2]
			case "block":
				key := tr.Key(h.Blocks[0].Key)
				raw, tag, err := store.Read(ctx, db, key)
				ok(t, err)
				var rs []Receipt
				ok(t, json.Unmarshal(raw, &rs))
				rs[0].Parent = ID()
				ok(t, store.Save(ctx, db, key, JSON(rs), tag))
				if _, err := tr.History(ctx); !IsMetadataError(err) {
					t.Fatalf("accepted disconnected block: %v", err)
				}
				if _, err := tr.Open(ctx, rs[1].ID); !IsMetadataError(err) {
					t.Fatalf("accepted pinned read of disconnected block: %v", err)
				}
				return
			}
			ok(t, store.Save(ctx, db, tr.Key("head"), encodeHead(h), tag))
			puts := db.Puts
			for _, cache := range []*Cache{tr.Cache, nil} {
				tr.Cache = cache
				if _, err := tr.Open(ctx, ""); !IsMetadataError(err) {
					t.Errorf("accepted contradictory head and view: %v", err)
				}
			}
			if _, err := tr.WriteContent(ctx, "/f", tip, "edit", false, strings.NewReader("bad")); !IsMetadataError(err) || db.Puts != puts {
				t.Fatalf("damaged head allowed %d writes, err %v", db.Puts-puts, err)
			}
		})
	}
}
