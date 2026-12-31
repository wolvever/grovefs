package tree

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestRootEvidenceStopsInitialization(t *testing.T) {
	ctx := t.Context()
	for _, k := range []string{partKey(ID(), 0), ticketKey(ID()), "history/" + ID(), "pages/" + ID(), "gc/" + ID(), "unknown"} {
		t.Run(k, func(t *testing.T) {
			db := store.NewSimStore(15)
			tr := Tree{DB: db, Root: "app", Cache: NewCache(1 << 20)}
			ok(t, store.Save(ctx, db, tr.Key(k), []byte("orphan"), ""))
			puts := db.Puts
			if _, err := tr.Open(ctx, ""); !IsMetadataError(err) {
				t.Fatalf("root looks empty: %v", err)
			}
			if _, err := tr.WriteContent(ctx, "/new", "0", "retry", false, strings.NewReader("oops")); !IsMetadataError(err) {
				t.Fatalf("first write: %v", err)
			}
			if _, err := tr.Begin(ctx, api.Upload{Operation: api.Operation{Path: "/dir", Base: "0"}, Dirs: []string{"/dir"}}); !IsMetadataError(err) {
				t.Fatalf("new upload: %v", err)
			}
			if _, err := tr.Publish(ctx, "0", "", api.RevisionRequest{Operations: []api.RevisionOperation{{Path: "/dir", Op: "mkdir"}}}); !IsMetadataError(err) {
				t.Fatalf("batch: %v", err)
			}
			if n, err := tr.Collect(ctx, db.Advance(48*time.Hour)); n != 0 || !IsMetadataError(err) {
				t.Fatalf("GC: %d, %v", n, err)
			}
			if db.Puts != puts || db.Deletes != 0 {
				t.Fatal("changed incident objects")
			}
			other := Tree{DB: db, Root: "app2"}
			_, err := other.WriteContent(ctx, "/a", "0", "", false, strings.NewReader("ok"))
			ok(t, err)
		})
	}
}

func TestLostHeadWithLiveTicket(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(20)
	tr := Tree{DB: db, Root: "project", Cache: NewCache(1 << 20)}
	ticket, err := tr.Begin(ctx, api.Upload{Operation: api.Operation{Path: "/dir", Base: "0"}, Dirs: []string{"/dir"}})
	ok(t, err)
	_, err = tr.Finish(ctx, ticket.ID)
	ok(t, err)
	ok(t, db.Walk(ctx, tr.Key(""), func(k string, _ time.Time) error {
		if k != tr.Key(ticketKey(ticket.ID)) {
			db.DeleteKeyRaw(k)
		}
		return nil
	}))
	puts := db.Puts
	cache := tr.Cache
	for _, cache := range []*Cache{tr.Cache, nil} {
		tr.Cache = cache
		if _, err = tr.Finish(ctx, ticket.ID); !errors.Is(err, errMissingHead) {
			t.Fatalf("lost head on retry: %v", err)
		}
	}
	db.DeleteKeyRaw(tr.Key(ticketKey(ticket.ID)))
	tr.Cache = cache
	if _, err = tr.Finish(ctx, ticket.ID); !errors.Is(err, errMissingHead) {
		t.Fatalf("cached ticket published after complete removal: %v", err)
	}
	if db.Puts != puts {
		t.Fatal("retry published new history")
	}
}

type failedScan struct {
	store.Store
	err error
}

func (s failedScan) Walk(context.Context, string, func(string, time.Time) error) error {
	return s.err
}

func TestFailedRootScan(t *testing.T) {
	for _, fault := range []error{store.ErrSimInjected, store.Missing} {
		db := store.NewSimStore(20)
		tr := Tree{DB: failedScan{db, fault}, Root: "project"}
		// A child can disappear during the walk. A partial listing is
		// insufficient evidence of an empty root.
		ok(t, store.Save(t.Context(), db, tr.Key(partKey(ID(), 0)), []byte("keep"), ""))
		puts := db.Puts
		if _, err := tr.Open(t.Context(), ""); err == nil || fault == store.Missing && !IsMetadataError(err) {
			t.Fatalf("open after scan failure %v: %v", fault, err)
		}
		_, err := tr.Begin(t.Context(), api.Upload{Operation: api.Operation{Path: "/dir", Base: "0"}, Dirs: []string{"/dir"}})
		if err == nil || db.Puts != puts {
			t.Fatalf("scan %v, puts %d", err, db.Puts-puts)
		}
	}
}
