package tree

import (
	"errors"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestStaleBatchReceipt(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(40)
	tr := Tree{DB: db, Root: "stale"}
	req := api.RevisionRequest{Operations: []api.RevisionOperation{{Op: "mkdir", Path: "/src"}}}
	rev, err := tr.Publish(ctx, "0", "mkdir", req)
	ok(t, err)
	got, err := tr.Publish(ctx, "0", "mkdir", req)
	ok(t, err)
	if got != rev {
		t.Fatal("lost retry")
	}
	gets, puts := db.Gets, db.Puts
	if _, err = tr.Publish(ctx, "0", "fresh", req); !errors.Is(err, Conflict) || db.Gets != gets+1 || db.Puts != puts {
		t.Fatal("expected conflict after one head read", err, db.Gets-gets)
	}
}

func BenchmarkStaleBatch(b *testing.B) {
	ctx := b.Context()
	tr := Tree{DB: store.NewSimStore(40), Root: "stale"}
	req := api.RevisionRequest{Operations: []api.RevisionOperation{{Op: "mkdir", Path: "/src"}}}
	if _, err := tr.Publish(ctx, "0", "mkdir", req); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := tr.Publish(ctx, "0", "fresh", req); !errors.Is(err, Conflict) {
			b.Fatal(err)
		}
	}
}
