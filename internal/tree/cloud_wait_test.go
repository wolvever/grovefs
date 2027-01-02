package tree

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/wolvever/packfs/internal/store"
)

// A failed writer releases ownership, not permission to reuse an
// expired ticket. The next writer must still use its own deadline.
func TestMinIOWaiterExpiry(t *testing.T) {
	tr, calls := contestTree(t)
	x, err := tr.Open(t.Context(), "")
	ok(t, err)
	owner, release, err := x.waitEdit()
	ok(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ready := make(chan struct{}, 1)
	x.ctx = waitingContext{ctx, ready}
	x.expires = time.Now().Add(150 * time.Millisecond)
	calls.puts.Store(0)
	result := make(chan error, 1)
	go func() { _, e := x.Commit("later", "edit"); result <- e }()
	select {
	case <-ready:
	case <-ctx.Done():
		release()
		t.Fatal("writer did not wait for the owner")
	}
	// The owner is still blocked when the ticket expires.
	err = <-result
	release()
	if !errors.Is(err, Bad) || owner.published || calls.puts.Load() != 0 {
		t.Fatalf("expired waiter: published=%v puts=%d err=%v", owner.published, calls.puts.Load(), err)
	}
	_, err = tr.WriteContent(ctx, "/next", x.ID, "fresh", false, strings.NewReader("next"))
	ok(t, err)
}

// Suppress exactly one successful conditional reply. Keep the S3
// client and the provider condition on the normal publication path.
type lostEditReply struct {
	s3.HTTPClient
	sent    chan struct{}
	release chan struct{}
	lost    atomic.Bool
}

func (l *lostEditReply) Do(req *http.Request) (*http.Response, error) {
	r, err := l.HTTPClient.Do(req)
	if err == nil && r.StatusCode == http.StatusOK && req.Method == http.MethodPut && strings.HasSuffix(req.URL.Path, "/head") && l.lost.CompareAndSwap(false, true) {
		r.Body.Close()
		close(l.sent)
		select {
		case <-l.release:
		case <-req.Context().Done():
		}
		return nil, store.ErrSimInjected
	}
	return r, err
}

func TestMinIOUncertainWriter(t *testing.T) {
	tr, _ := contestTree(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	db := tr.DB.(*store.S3)
	other := *db // Keep the original SDK client for an independent read.
	opts := db.Client.Options()
	stop := &lostEditReply{HTTPClient: opts.HTTPClient, sent: make(chan struct{}), release: make(chan struct{})}
	opts.HTTPClient = stop
	opts.RetryMaxAttempts = 1
	db.Client = s3.New(opts)
	a, err := tr.Open(ctx, "")
	ok(t, err)
	b := *a
	ready := make(chan struct{}, 1)
	b.ctx = waitingContext{ctx, ready}
	first := make(chan error, 1)
	go func() { _, err := a.Commit("shared", "edit"); first <- err }()
	select {
	case <-stop.sent:
	case err := <-first:
		t.Fatal("did not lose the reply", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// The original client already sees a complete publication.
	check := Tree{DB: &other, Root: tr.Root}
	h, err := check.History(ctx)
	ok(t, err)
	if len(h) != 2 || h[0].Parent != a.ID {
		t.Fatal("publication incomplete")
	}
	ok(t, check.CheckContent(ctx))
	// Cancel one waiter. It must not remove the still active owner.
	short, abort := context.WithCancel(ctx)
	waiter := *a
	signal := make(chan struct{}, 1)
	waiter.ctx = waitingContext{short, signal}
	canceled := make(chan error, 1)
	go func() { _, e := waiter.Commit("other", "edit"); canceled <- e }()
	select {
	case <-signal:
	case <-ctx.Done():
		abort()
		t.Fatal(ctx.Err())
	}
	abort()
	if !errors.Is(<-canceled, context.Canceled) {
		t.Fatal("canceled writer continued")
	}
	done := make(chan error, 1)
	go func() {
		rev, e := b.Commit("shared", "edit")
		if e == nil && rev != h[0].Revision {
			e = errors.New("different revision after retry")
		}
		done <- e
	}()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(stop.release)
	if !errors.Is(<-first, store.ErrSimInjected) {
		t.Fatal("expected uncertain publication result")
	}
	ok(t, <-done)
	after, err := check.History(ctx)
	ok(t, err)
	if !slices.Equal(h, after) {
		t.Fatal("duplicate publication")
	}
}
