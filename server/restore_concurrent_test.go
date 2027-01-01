package server

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

// Pause after the immutable view reaches disk, before the conditional head write.
type pausedRestore struct {
	store.Store
	ready  chan string
	resume chan struct{}
}

func (p pausedRestore) Put(ctx context.Context, key string, r io.Reader, n int64, tag string) error {
	if err := p.Store.Put(ctx, key, r, n, tag); err != nil || !strings.Contains(key, "/views/") {
		return err
	}
	select {
	case p.ready <- key:
		select {
		case <-p.resume:
		case <-ctx.Done():
		}
	case <-p.resume:
	case <-ctx.Done():
	}
	return ctx.Err()
}

func TestRestoreAcrossNodes(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, writer, cold := nodes(t, 2)
	const root = "/apps/demo"
	tr := s.Tree(root)
	write := func(c *packfs.Client, base, key, data string) packfs.Revision {
		t.Helper()
		rev, err := c.WriteContent(ctx, "/dir/f", base, key, false, strings.NewReader(data), int64(len(data)))
		must(t, err)
		return rev
	}
	read := func(c *packfs.Client, id, want string) {
		t.Helper()
		var out strings.Builder
		must(t, c.Download(ctx, "/dir/f", id, &out))
		if out.String() != want {
			t.Fatalf("revision %q: got %q, want %q", id, out.String(), want)
		}
	}
	collect := func(now time.Time) {
		t.Helper()
		for _, age := range []time.Duration{3 * time.Hour, 28 * time.Hour} {
			_, err := tr.Collect(ctx, now.Add(age))
			must(t, err)
		}
	}
	absent := func(key string) {
		t.Helper()
		if _, _, err := store.Read(ctx, s.DB, key); !errors.Is(err, store.Missing) {
			t.Fatalf("expected collection of %s, got %v", key, err)
		}
	}
	old := write(writer, "0", "first", "original")
	base := write(writer, old.ID, "edit", "current")
	req := packfs.RevisionRequest{Operations: []packfs.RevisionOperation{{
		Op: "copy", Path: "/", Overwrite: true, From: &packfs.RevisionSource{Path: "/", Revision: old.ID},
	}}}
	p := pausedRestore{s.DB, make(chan string), make(chan struct{})}
	worker := s
	worker.DB = p
	h := httptest.NewServer(worker)
	t.Cleanup(h.Close)
	client, err := packfs.New(h.URL, s.Token, root)
	must(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := client.Publish(ctx, base.ID, "restore", req)
		done <- err
	}()
	select {
	case staged := <-p.ready:
		// A second root can use the same path and key while this request is pending.
		peer := httptest.NewServer(s)
		t.Cleanup(peer.Close)
		other, err := packfs.New(peer.URL, s.Token, root+"2")
		must(t, err)
		write(other, "0", "restore", "unrelated")
		read(writer, "", "current")
		collect(time.Now())
		absent(staged)
		close(p.resume)
		status(t, <-done, 409)
		read(other, "", "unrelated")
	case err := <-done:
		t.Fatalf("restore did not stage a view: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// GC changed the generation but left the same base. Lose the successful
	// retry's storage reply and let another writer advance the head.
	lost := &lostHeadReply{Store: s.DB}
	worker.DB = lost
	_, err = worker.Tree(root).Publish(ctx, base.ID, "restore", req)
	if !errors.Is(err, io.ErrUnexpectedEOF) || !lost.failed {
		t.Fatalf("expected a lost head reply, got %v", err)
	}
	history, err := writer.History(ctx)
	must(t, err)
	if len(history) != 2 || history[1] != base || history[0].Parent != base.ID {
		t.Fatal("unexpected restored history", history)
	}
	restored := history[0]
	next := write(writer, restored.ID, "next", "later")
	collect(time.Now().Add(30 * time.Hour))
	absent(tr.Key("views/" + old.ID))
	absent(tr.Key("views/" + base.ID))

	// Neither input exists anymore. A cold node must resolve the receipt.
	again, err := cold.Publish(ctx, base.ID, "restore", req)
	must(t, err)
	history, err = cold.History(ctx)
	must(t, err)
	if again != restored || !slices.Equal(history, []packfs.Revision{next, restored}) {
		t.Fatal("lost or duplicated restore", history)
	}
	read(cold, restored.ID, "original")
	read(cold, "", "later")
	must(t, tr.CheckContent(ctx))
}
