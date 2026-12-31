package tree

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

type revisionProbe struct {
	*store.SimStore
	store.Direct
	viewSaved   chan struct{}
	failHistory bool
	orphan      string
	readers     chan struct{}
	gets        atomic.Int32
}

func (s *revisionProbe) Put(ctx context.Context, key string, body io.Reader, n int64, match string) error {
	if s.failHistory && strings.Contains(key, "/history/") {
		return store.ErrSimInjected
	}
	if s.viewSaved != nil && strings.Contains(key, "/pages/") {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.viewSaved:
			return store.ErrSimInjected
		}
	}
	err := s.SimStore.Put(ctx, key, body, n, match)
	if err == nil && s.viewSaved != nil && strings.Contains(key, "/views/") {
		s.orphan = key
		close(s.viewSaved)
	}
	return err
}

func (s *revisionProbe) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if s.readers != nil && strings.Contains(key, "/history/") {
		if s.gets.Add(1) == 2 {
			close(s.readers)
		}
		select {
		case <-ctx.Done():
			return nil, "", ctx.Err()
		case <-s.readers:
		}
	}
	return s.SimStore.Get(ctx, key, off, n)
}

func TestFailedPageAfterView(t *testing.T) {
	t.Run("direct", func(t *testing.T) { testFailedPageAfterView(t, true) })
	t.Run("ordinary", func(t *testing.T) { testFailedPageAfterView(t, false) })
}

func testFailedPageAfterView(t *testing.T, direct bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := &revisionProbe{SimStore: store.NewSimStore(42)}
	tr := Tree{DB: db, Root: "app", GroupPages: true, Cache: NewCache(1 << 20)}
	if !direct {
		tr.DB = struct{ store.Store }{db}
	}
	first, err := tr.WriteContent(ctx, "/f", "0", "first", false, strings.NewReader("before"))
	ok(t, err)
	write := func() error {
		rev, err := tr.WriteContent(ctx, "/f", first.ID, "second", false, strings.NewReader("after"))
		if err != nil && rev.ID != "" {
			t.Fatal("failed write returned a revision")
		}
		return err
	}
	// Let the view PUT finish before the page PUT fails.
	db.viewSaved = make(chan struct{})
	if err := write(); !errors.Is(err, store.ErrSimInjected) {
		t.Fatalf("page failure returned %v", err)
	}
	db.viewSaved = nil
	other := tr
	other.Cache = NewCache(1 << 20)
	for _, node := range []*Tree{&tr, &other} {
		tx, err := node.Open(ctx, "")
		ok(t, err)
		if tx.ID != first.ID {
			t.Fatal("unpublished view replaced head")
		}
	}
	ok(t, write())
	_, err = tr.Collect(ctx, db.Advance(3*time.Hour))
	ok(t, err)
	_, err = tr.Collect(ctx, db.Advance(25*time.Hour))
	ok(t, err)
	if _, _, err := store.Read(ctx, db, db.orphan); !errors.Is(err, Missing) {
		t.Fatalf("abandoned view survived collection: %v", err)
	}
	ok(t, other.Check(ctx))
}

func TestRetainedHistoryReads(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := &revisionProbe{SimStore: store.NewSimStore(43)}
	writer := Tree{DB: db, Root: "app", Keep: 72}
	reader := writer
	reader.Cache = NewCache(1 << 20)
	var ids []string
	appendRevision := func() {
		x, err := writer.Open(ctx, "")
		ok(t, err)
		r, err := x.Commit(ID(), ID())
		ok(t, err)
		ids = append(ids, r.ID)
	}
	for range 80 {
		appendRevision()
	}
	// Two concurrent reads must reach storage. A serial reader times out.
	db.readers = make(chan struct{})
	check := func() {
		rs, err := reader.History(ctx)
		ok(t, err)
		if len(rs) != reader.Keep || db.gets.Load() != 2 {
			t.Fatalf("history length %d, block GETs %d", len(rs), db.gets.Load())
		}
		for i, r := range rs {
			if r.ID != ids[len(ids)-1-i] {
				t.Fatalf("receipt %d was %s", i, r.ID)
			}
			rs[i].ID = ""
		}
	}
	check()
	appendRevision() // The new head trims a cached block by one receipt.
	check()
	x, err := reader.readHead(ctx)
	ok(t, err)
	b := x.Head.Blocks[0]
	b.IDs = strings.Repeat("0", len(b.IDs))
	if _, err := x.readBlock(ctx, b); !IsMetadataError(err) {
		t.Fatalf("unchecked cached block: %v", err)
	}
	if _, err := reader.Open(ctx, ids[len(ids)-reader.Keep-1]); !errors.Is(err, Missing) {
		t.Fatalf("expired revision: %v", err)
	}
}

func TestFailedHistoryRotation(t *testing.T) {
	ctx := t.Context()
	db := &revisionProbe{SimStore: store.NewSimStore(32)}
	tr := Tree{DB: db, Root: "app", Keep: 512}
	for range 34 {
		x, err := tr.Open(ctx, "")
		ok(t, err)
		_, err = x.Commit(ID(), ID())
		ok(t, err)
	}
	x, err := tr.Open(ctx, "")
	ok(t, err)
	db.failHistory = true
	if _, err := x.Commit("retry", "same"); !errors.Is(err, store.ErrSimInjected) {
		t.Fatalf("history failure returned %v", err)
	}
	db.failHistory = false
	fresh, err := tr.Open(ctx, "")
	ok(t, err)
	if fresh.ID != x.ID || len(fresh.Head.History) != 34 {
		t.Fatal("a failed rotation changed the published head")
	}
	_, err = fresh.Commit("retry", "same")
	ok(t, err)
	all, err := tr.History(ctx)
	ok(t, err)
	if len(all) != 35 || all[0].Token != "retry" {
		t.Fatal("retry lost history")
	}
}

func TestCachedBlockChecksVisiblePrefix(t *testing.T) {
	ctx := t.Context()
	tr := &Tree{Root: "app", DB: store.NewSimStore(1), Cache: NewCache(1 << 20)}
	x := &Tx{Tree: tr, ctx: ctx}
	rs := []Receipt{{Revision: api.Revision{ID: ID()}}, {Revision: api.Revision{ID: "bad"}}}
	b := historyBlock{Key: "history/" + ID(), Count: 1}
	b.IDs, b.Tokens = historyHints(rs)
	ok(t, store.Save(ctx, tr.DB, tr.Key(b.Key), JSON(rs), ""))
	_, err := x.readBlock(ctx, b)
	ok(t, err)
	b.Count = 2
	if _, err = x.readBlock(ctx, b); !IsMetadataError(err) {
		t.Fatal("accepted invalid visible receipt in cached history")
	}
}
