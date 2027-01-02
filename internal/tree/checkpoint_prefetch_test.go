package tree

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

type overlapCheckpoint struct {
	store.Store
	store.Direct
	view          string
	started, done chan struct{}
}

func (s *overlapCheckpoint) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	switch {
	case key == s.view:
		close(s.started)
		<-ctx.Done()
		close(s.done)
		return nil, "", ctx.Err()
	case strings.Contains(key, "/pages/"):
		select {
		case <-s.started:
			return nil, "", store.ErrSimInjected
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	return s.Store.Get(ctx, key, off, n)
}

func TestCheckpointPrefetchFailure(t *testing.T) {
	tr := Tree{DB: store.NewSimStore(39), Root: "app"}
	first, err := tr.WriteContent(t.Context(), "/a", "0", "initial", false, strings.NewReader("old"))
	ok(t, err)
	_, err = tr.WriteContent(t.Context(), "/a", first.ID, "edit", false, strings.NewReader("new"))
	ok(t, err)
	cp := snapshotCheckpoint(t, &tr)
	s := &overlapCheckpoint{Store: tr.DB, view: tr.Key("views/" + first.ID), started: make(chan struct{}), done: make(chan struct{})}
	tr.DB = s
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err = tr.CheckAgainst(ctx, cp, true); !errors.Is(err, store.ErrSimInjected) || ctx.Err() != nil {
		t.Fatal("page did not interrupt concurrent view read", err)
	}
	select {
	case <-s.done:
	default:
		t.Fatal("pending view outlived check")
	}
	tr.DB = s.Store
	ok(t, tr.CheckAgainst(ctx, cp, true))
}
