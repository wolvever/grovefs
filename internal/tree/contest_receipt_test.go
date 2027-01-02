package tree

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

type waiterReads struct {
	store.Store
	heads int
}

func (s *waiterReads) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if strings.HasSuffix(key, "/head") {
		s.heads++
	}
	return s.Store.Get(ctx, key, off, n)
}

// Hold the writer before publication until each contender is waiting on
// this exact head. Only wrap the store when resolving the returned conflicts.
func diskWaiters(t testing.TB, tr *Tree, token string, keys ...string) (api.Revision, []error) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	x, err := tr.Open(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	waiter := *x
	ready := make(chan struct{}, len(keys))
	waiter.ctx = waitingContext{ctx, ready}
	errs := make([]error, len(keys))
	var wg sync.WaitGroup
	winner, err := x.commitWith(token, "hash", func(context.Context) error {
		for i, key := range keys {
			wg.Go(func() {
				y := waiter
				_, errs[i] = y.commit(key, "hash", nil)
			})
		}
		for range keys {
			select {
			case <-ready:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	return winner, errs
}

func TestDiskWaiterReceipts(t *testing.T) {
	tr := Tree{DB: store.Disk(t.TempDir()), Root: "app"}
	var first api.Revision
	for i := range historyEntries + 3 {
		x, err := tr.Open(t.Context(), "")
		ok(t, err)
		rev, err := x.Commit(ID(), "hash")
		ok(t, err)
		if i == 0 {
			first = rev
		}
	}
	head, err := tr.readHead(t.Context())
	ok(t, err)
	history, err := head.History()
	ok(t, err)
	old := history[len(history)-1].Token
	// Even an unused key can match a block hint by chance.
	fresh := ID()
	for head.Head.mayHaveToken(fresh) {
		fresh = ID()
	}
	win, errs := diskWaiters(t, &tr, "winner", fresh, "winner", "winner", old)
	probe := &waiterReads{Store: tr.DB}
	tr.DB = probe
	tx := Tx{Tree: &tr, ctx: t.Context()}
	for i, tc := range []struct {
		key, hash string
		want      api.Revision
		err       error
		reads     int
	}{
		{fresh, "hash", api.Revision{}, Conflict, 0},
		{"winner", "hash", win, nil, 1},
		{"winner", "changed", api.Revision{}, Conflict, 1},
		{old, "hash", first, nil, 1},
	} {
		probe.heads = 0
		got, err := tx.resolveCommitError(tc.key, tc.hash, errs[i])
		if got != tc.want || !errors.Is(err, tc.err) || probe.heads != tc.reads {
			t.Errorf("case %d: got %v, %v, %d head reads", i, got, err, probe.heads)
		}
	}
}

func BenchmarkDiskWaiters(b *testing.B) {
	tr := Tree{DB: store.Disk(b.TempDir()), Root: "app", Cache: NewCache(4 << 20), Keep: 16}
	_, err := tr.WriteContent(b.Context(), "/a", "0", "seed", false, strings.NewReader("value"))
	if err != nil {
		b.Fatal(err)
	}
	probe := &waiterReads{Store: tr.DB}
	reader := tr
	reader.DB = probe
	tx := Tx{Tree: &reader, ctx: b.Context()}
	keys := []string{"a", "b", "c", "d", "e", "f", "g"}
	for b.Loop() {
		_, errs := diskWaiters(b, &tr, ID(), keys...)
		for i, err := range errs {
			if _, err = tx.resolveCommitError(keys[i], "hash", err); !errors.Is(err, Conflict) {
				b.Fatal(err)
			}
		}
	}
	b.ReportMetric(float64(probe.heads)/float64(b.N), "heads/op")
}
