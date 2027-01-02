package tree

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// A reply is lost, the head advances, and the client retries. Checking
// only the current view can acknowledge an unreadable older revision.
func TestRetriedRevisionViews(t *testing.T) {
	ctx := t.Context()
	for _, mode := range []string{"current", "recent", "rotated"} {
		t.Run(mode, func(t *testing.T) {
			db := store.NewSimStore(42)
			tr := Tree{DB: db, Root: "project", Cache: NewCache(1 << 20)}
			seed, err := tr.WriteContent(ctx, "/a", "0", "seed", false, strings.NewReader("old"))
			ok(t, err)
			loser, err := tr.Open(ctx, "")
			ok(t, err)
			write := func(node *Tree, data string) (api.Revision, error) {
				return node.WriteContent(ctx, "/a", seed.ID, "edit", false, strings.NewReader(data))
			}
			winner, err := write(&tr, "new")
			ok(t, err)
			x, err := tr.Open(ctx, "")
			ok(t, err)
			hash := x.Head.History[0].Hash
			advance := map[string]int{"current": 0, "recent": 1, "rotated": historyEntries + 1}[mode]
			for range advance {
				_, err = x.Commit(ID(), "other")
				ok(t, err)
				x, err = tr.Open(ctx, "")
				ok(t, err)
			}
			_, err = x.History() // Warm the receipt block too.
			ok(t, err)
			keys := []string{"views/" + winner.ID}
			if mode != "current" {
				keys = append(keys, "views/"+x.ID)
			}
			if mode == "rotated" {
				keys = append(keys, x.Head.Blocks[0].Key)
			}
			for _, key := range keys {
				k := tr.Key(key)
				raw, _, err := store.Read(ctx, db, k)
				ok(t, err)
				ok(t, db.Delete(ctx, k))
				for _, cache := range []*Cache{tr.Cache, nil} {
					node := tr
					node.Cache = cache
					puts := db.Puts
					if got, err := write(&node, "new"); !IsMetadataError(err) || got.ID != "" || db.Puts != puts {
						t.Errorf("retry acknowledged missing %s (warm=%t): %v", key, cache != nil, err)
					}
				}
				if got, err := loser.Commit("edit", hash); !IsMetadataError(err) || got.ID != "" {
					t.Errorf("conflicting retry acknowledged missing %s: %v", key, err)
				}
				ok(t, store.Save(ctx, db, k, raw, ""))
			}

			// A successful retry reads the head, each distinct required
			// view and, for an archived token, the matching block once.
			empty := NewCache(1 << 20)
			for _, cache := range []*Cache{tr.Cache, nil, empty} {
				node := tr
				node.Cache = cache
				gets, puts := db.Gets, db.Puts
				got, err := write(&node, "new")
				ok(t, err)
				limit := int64(1 + len(keys))
				if got != winner || db.Puts != puts || db.Gets-gets > limit {
					t.Errorf("retry returned %s after %d GETs and %d PUTs", got.ID, db.Gets-gets, db.Puts-puts)
				}
				if _, err := write(&node, "changed"); !errors.Is(err, Conflict) {
					t.Fatal("changed request did not conflict", err)
				}
			}
		})
	}
}

func TestMinIORetriedTicket(t *testing.T) {
	ctx := t.Context()
	db := localMinIO(t)
	tr := Tree{DB: db, Root: "ticket", Cache: NewCache(1 << 20)}
	ticket, err := tr.Begin(ctx, api.Upload{Operation: api.Operation{Path: "/dir", Base: "0"}, Dirs: []string{"/dir"}})
	ok(t, err)
	first, err := tr.Finish(ctx, ticket.ID)
	ok(t, err)
	tip, err := tr.WriteContent(ctx, "/next", first.ID, "next", false, strings.NewReader("data"))
	ok(t, err)
	key := tr.Key("views/" + first.ID)
	raw, _, err := store.Read(ctx, db, key)
	ok(t, err)
	ok(t, db.Delete(ctx, key))
	if got, err := tr.Finish(ctx, ticket.ID); !IsMetadataError(err) || got.ID != "" {
		t.Fatal("ticket acknowledged missing retained view")
	}
	ok(t, store.Save(ctx, db, key, raw, ""))
	got, err := tr.Finish(ctx, ticket.ID)
	ok(t, err)
	h, err := tr.History(ctx)
	ok(t, err)
	if got != first || len(h) != 2 || h[0].ID != tip.ID {
		t.Fatal("lost receipt or duplicate publication")
	}
}

type pairedViews struct {
	store.Store
	store.Direct
	started chan string
	release chan struct{}
}

func (s pairedViews) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if strings.Contains(key, "/views/") {
		select {
		case s.started <- key:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
		select {
		case <-s.release:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	return s.Store.Get(ctx, key, off, n)
}

func TestParallelReceiptViews(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	tr := Tree{DB: store.NewSimStore(42), Root: "paired"}
	write := func() (api.Revision, error) {
		return tr.WriteContent(ctx, "/file", "0", "token", false, strings.NewReader("data"))
	}
	first, err := write()
	ok(t, err)
	tip, err := tr.WriteContent(ctx, "/file", first.ID, "other", false, strings.NewReader("new"))
	ok(t, err)
	pair := pairedViews{Store: tr.DB, started: make(chan string, 2), release: make(chan struct{})}
	tr.DB = pair
	tr.Cache = NewCache(1 << 20)
	done := make(chan error, 1)
	go func() {
		got, err := write()
		if err == nil && got != first {
			err = errors.New("wrong receipt")
		}
		done <- err
	}()
	want := map[string]bool{tr.Key("views/" + first.ID): true, tr.Key("views/" + tip.ID): true}
	for range 2 {
		select {
		case k := <-pair.started:
			if !want[k] {
				t.Fatal("unexpected view read", k)
			}
			delete(want, k)
		case <-ctx.Done():
			t.Fatal("receipt checks did not overlap")
		}
	}
	close(pair.release)
	ok(t, <-done)
	if len(pair.started) != 0 {
		t.Fatal("duplicate view read")
	}
}
