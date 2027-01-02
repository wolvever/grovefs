package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

// A contender can verify a lost race alongside other readers, but must
// acquire the exclusive lock before reserving an unchanged head.
func TestSharedHeadConflict(t *testing.T) {
	d := Disk(t.TempDir())
	const key = "root/head"
	tag, err := CreateHead(t.Context(), d, key, []byte("head"))
	if err != nil {
		t.Fatal(err)
	}
	read := flock.New(d.name(key) + ".lock")
	if err := read.RLock(); err != nil {
		t.Fatal(err)
	}
	defer read.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := d.BeginHeadUpdate(ctx, key, "old"); !errors.Is(err, Conflict) {
		t.Fatal("stale", err)
	}
	wait, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	if _, err := d.BeginHeadUpdate(wait, key, tag); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("unchanged", err)
	}
	if err := read.Unlock(); err != nil {
		t.Fatal(err)
	}
	u, err := d.BeginHeadUpdate(ctx, key, tag)
	if err != nil {
		t.Fatal(err)
	}
	if err = u.Close(); err != nil {
		t.Fatal(err)
	}
}

// Use independent file handles, as distinct processes would. The head has
// already advanced. Each caller must detect the stale condition on disk.
func BenchmarkHeadConflict(b *testing.B) {
	d := Disk(b.TempDir())
	const key = "root/head"
	if _, err := CreateHead(b.Context(), d, key, []byte("new")); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		var group sync.WaitGroup
		start := make(chan struct{})
		for range 8 {
			group.Go(func() {
				<-start
				if _, err := d.BeginHeadUpdate(b.Context(), key, "old"); !errors.Is(err, Conflict) {
					b.Error(err)
				}
			})
		}
		close(start)
		group.Wait()
	}
}
