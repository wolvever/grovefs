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

// Start all writers from the same authoritative head. The first writer
// fails after taking the file lock. Duplicate retries must return one ID.
func TestDiskEditHandoff(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tr := Tree{Root: "project", DB: store.Disk(t.TempDir())}
	base, err := tr.WriteContent(ctx, "/file", "0", "seed", false, strings.NewReader("initial"))
	ok(t, err)
	var writers [10]*Tx
	for i := range writers {
		writers[i], err = tr.Open(ctx, "")
		ok(t, err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	failure := make(chan error, 1)
	go func() {
		_, err := writers[0].commitWith("broken", "hash", func(ctx context.Context) error {
			close(started)
			select {
			case <-release:
				return io.ErrShortWrite
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		failure <- err
	}()
	select {
	case <-started:
	case err := <-failure:
		t.Fatal("first edit did not acquire the lock", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	wait, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	writers[1].ctx = wait
	var group sync.WaitGroup
	var got [8]api.Revision
	for i := range got {
		group.Go(func() {
			r, err := writers[i+2].Commit("retry", "same")
			if err != nil {
				t.Error(err)
			}
			got[i] = r
		})
	}
	_, err = writers[1].Commit("cancel", "hash")
	close(release)
	group.Wait()
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(<-failure, io.ErrShortWrite) {
		t.Fatal("wrong failure or canceled writer succeeded", err)
	}
	current, err := tr.Open(ctx, "")
	ok(t, err)
	if current.Parent != base.ID || len(current.Head.History) != 2 {
		t.Fatal("lost or duplicate publication")
	}
	for _, r := range got {
		if r != current.Revision {
			t.Fatal("retry did not return the only winner")
		}
	}
	ok(t, tr.CheckContent(ctx))
}

func BenchmarkDiskContest(b *testing.B) {
	ctx := b.Context()
	tr := Tree{Root: "project", DB: store.Disk(b.TempDir()), Cache: NewCache(4 << 20), Keep: 16}
	_, err := tr.WriteContent(ctx, "/a", "0", "seed", false, strings.NewReader("value"))
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		var writers [8]*Tx
		for i := range writers {
			writers[i], err = tr.Open(ctx, "")
			if err != nil {
				b.Fatal(err)
			}
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		var errs [8]error
		for i, x := range writers {
			wg.Go(func() {
				<-start
				_, errs[i] = x.Commit(ID(), "edit")
			})
		}
		close(start)
		wg.Wait()
		winners := 0
		for _, err := range errs {
			if err == nil {
				winners++
			} else if !errors.Is(err, Conflict) {
				b.Fatal(err)
			}
		}
		if winners != 1 {
			b.Fatal(winners)
		}
	}
}
