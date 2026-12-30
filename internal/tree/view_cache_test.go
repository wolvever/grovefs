package tree

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestCachedUploadPlan(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(42)
	writer := Tree{DB: db, Root: "project", Cache: NewCache(1 << 20)}
	upload, err := writer.StartUpload(ctx, api.Upload{
		Operation: api.Operation{Path: "/dir"}, Dirs: []string{"/dir"},
	}, "sync")
	ok(t, err)
	read := func(node *Tree, wantGets int64) {
		t.Helper()
		before := db.Gets
		plan, err := node.ticket(ctx, upload.ID)
		ok(t, err)
		if got := db.Gets - before; got != wantGets {
			t.Fatalf("plan used %d GETs, want %d", got, wantGets)
		}
		if len(plan.Dirs) != 1 || plan.Dirs[0] != "/dir" {
			t.Fatal("caller changed the cached upload plan")
		}
		plan.Dirs[0] = "/changed"
	}
	read(&writer, 0)
	read(&writer, 0)
	remote := writer
	remote.Cache = NewCache(1 << 20)
	read(&remote, 1)
	read(&remote, 0)

	id := ID()
	expired := session{Kind: "sync", Expires: time.Now().Add(-time.Minute)}
	ok(t, store.Save(ctx, db, writer.Key(ticketKey(id)), JSON(expired), ""))
	for range 2 {
		if _, err := writer.ticket(ctx, id); !errors.Is(err, Bad) {
			t.Fatalf("expired plan returned %v", err)
		}
	}
}

func TestPublishedViewCache(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(42)
	writer := Tree{DB: db, Root: "project", Keep: 1, GroupPages: true, Cache: NewCache(1 << 20)}
	remote := writer
	remote.Cache = NewCache(1 << 20)
	x, err := writer.Open(ctx, "")
	ok(t, err)
	ok(t, x.Set(Entry{File: api.File{Path: "/a", Digest: api.Hash(nil)}}))
	first, err := x.Commit("", "")
	ok(t, err)
	x.Counts.Files = 99

	open := func(node *Tree, wantGets int64) *Tx {
		t.Helper()
		before := db.Gets
		tx, err := node.Open(ctx, first.ID)
		ok(t, err)
		if got := db.Gets - before; got != wantGets {
			t.Fatalf("open used %d GETs, want %d", got, wantGets)
		}
		if tx.Counts.Files != 1 || len(tx.Pages) != 1 || tx.Pages[0].Max != "/a" {
			t.Fatal("a transaction changed the published view")
		}
		return tx
	}
	warm := open(&writer, 1) // Only the authoritative head.
	warm.Counts.Files = 0
	warm.Pages[0].Max = "/changed"
	open(&writer, 1)
	open(&remote, 2) // A cold node also reads the view.
	other := open(&remote, 1)
	ok(t, other.Set(Entry{File: api.File{Path: "/b", Digest: api.Hash(nil)}}))
	second, err := other.Commit("", "")
	ok(t, err)

	if _, err := writer.Open(ctx, first.ID); !errors.Is(err, Missing) {
		t.Fatalf("expired view remained readable: %v", err)
	}
	current, err := writer.Open(ctx, "")
	ok(t, err)
	if current.ID != second.ID || current.Counts.Files != 2 {
		t.Fatal("writer did not observe the other node's commit")
	}
	ok(t, db.Delete(ctx, writer.Key("views/"+second.ID)))
	if err := writer.Check(ctx); !IsMetadataError(err) {
		t.Fatalf("cache hid missing storage metadata from recovery checks: %v", err)
	}
}

func TestPublishedHeadCache(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(33)
	writer := Tree{DB: db, Root: "project", Keep: 41, Cache: NewCache(1 << 20)}
	for i := range 44 {
		x, err := writer.Open(ctx, "")
		ok(t, err)
		token := ID()
		if i == 42 {
			writer.Keep = 0
		}
		if i == 43 {
			token = "bad\xff"
		}
		_, err = x.Commit(token, ID())
		ok(t, err)
		if i == 42 {
			// Unlimited retention must not alias the transaction's slices.
			x.Head.History[0].ID = ""
			x.Head.Blocks[0].Count = 0
		}
		raw, _, digest, err := store.ReadHead(ctx, db, writer.Key("head"))
		ok(t, err)
		want, err := decodeHead(raw)
		ok(t, err)
		cached, err := memo[Head](writer.Cache, ctx, "head:"+writer.Root+":"+digest, nil)
		ok(t, err)
		if i < 43 && !reflect.DeepEqual(cached, want) {
			t.Fatalf("published head %d missing or different from storage", i)
		}
		before := db.Gets
		next, err := writer.readHead(ctx)
		ok(t, err)
		if db.Gets != before+1 || !reflect.DeepEqual(next.Head, want) {
			t.Fatalf("head %d differs from an authoritative read", i)
		}
	}
}
