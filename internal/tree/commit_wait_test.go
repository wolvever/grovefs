package tree

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

func TestCanceledDiskHead(t *testing.T) {
	tr := Tree{DB: store.Disk(t.TempDir()), Root: "r"}
	v, err := tr.WriteContent(t.Context(), "/f", "0", "seed", false, strings.NewReader("value"))
	ok(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, cache := range []*Cache{nil, NewCache(4 << 20)} {
		tr.Cache = cache
		if _, err := tr.Open(ctx, ""); !errors.Is(err, context.Canceled) {
			t.Errorf("canceled open returned %v", err)
		}
		x, err := tr.Open(t.Context(), "")
		ok(t, err)
		if x.ID != v.ID {
			t.Fatal("unexpected head")
		}
		body := strings.NewReader("x")
		if _, err := tr.WriteContent(ctx, "/f", ID(), "late", false, body); !errors.Is(err, context.Canceled) {
			t.Errorf("canceled stale edit returned %v", err)
		}
		if body.Len() != 1 {
			t.Error("consumed a canceled request body")
		}
	}
}

// Publish a revision while its writer's private cache is unavailable.
// A second server uses the same disk but has no cache.
func holdCommitCache(t testing.TB, peer Tree, run func(*Tx, func())) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	leader := peer
	leader.Cache = NewCache(4 << 20)
	x, err := leader.Open(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	stale, err := peer.Open(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	// No dirty pages. The next cache access is after head publication.
	leader.Cache.mu.Lock()
	release := sync.OnceFunc(leader.Cache.mu.Unlock)
	var wg sync.WaitGroup
	var publishErr error
	wg.Go(func() { _, publishErr = x.Commit(ID(), "hash") })
	defer func() {
		release()
		wg.Wait()
		if publishErr != nil {
			t.Errorf("publish failed: %v", publishErr)
		}
	}()
	for {
		head, err := peer.readHead(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if head.tag != stale.tag {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(time.Millisecond)
	}
	run(stale, release)
}

func TestDiskCommitCacheWait(t *testing.T) {
	peer := Tree{DB: store.Disk(t.TempDir()), Root: "r"}
	_, err := peer.WriteContent(t.Context(), "/f", "0", "seed", false, strings.NewReader("value"))
	ok(t, err)
	holdCommitCache(t, peer, func(stale *Tx, _ func()) {
		// Exercise the OS lock separately from in-process coordination.
		u, err := peer.DB.(store.Disk).BeginHeadUpdate(stale.ctx, peer.Key("head"), stale.tag)
		if u != nil {
			_ = u.Close()
		}
		if !errors.Is(err, Conflict) {
			t.Fatalf("independent handle returned %v", err)
		}
		next, err := peer.Open(stale.ctx, "")
		ok(t, err)
		if next.Parent != stale.ID {
			t.Fatal("unexpected predecessor")
		}
		_, err = next.Commit("next", "hash")
		ok(t, err)
		canceled := *stale
		ctx, cancel := context.WithCancel(stale.ctx)
		cancel()
		canceled.ctx = ctx
		if _, err := canceled.commit("other", "hash", nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter returned %v", err)
		}
		// Even after the newer commit, the old writer must join the
		// original result. A new disk check would return plain Conflict.
		if _, err := stale.commit("other", "hash", nil); err != errOtherEdit {
			t.Fatalf("late writer did not reuse the result: %v", err)
		}
	})
}

func BenchmarkDiskCommitCacheWait(b *testing.B) {
	if runtime.GOOS == "windows" {
		b.Skip("Windows also locks head reads during publication")
	}
	peer := Tree{DB: store.Disk(b.TempDir()), Root: "r", Keep: 8}
	_, err := peer.WriteContent(b.Context(), "/f", "0", "seed", false, strings.NewReader("value"))
	if err != nil {
		b.Fatal(err)
	}
	b.StopTimer()
	b.ResetTimer()
	var released int
	for range b.N {
		holdCommitCache(b, peer, func(stale *Tx, release func()) {
			// Inject 10 ms of cache contention after the head becomes visible.
			b.StartTimer()
			timer := time.AfterFunc(10*time.Millisecond, release)
			_, err := stale.Commit("other", "hash")
			if !timer.Stop() {
				released++
			}
			b.StopTimer()
			if !errors.Is(err, Conflict) {
				b.Fatal(err)
			}
		})
	}
	b.ReportMetric(float64(released)/float64(b.N), "timeout/op")
}
