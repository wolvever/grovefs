package tree

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gofrs/flock"
	"github.com/wolvever/packfs/internal/store"
)

// A separate handle can hold the cross-process lock even when this
// process has no active edit. Both stages of lock acquisition must stop.
func TestDiskTicketLockExpiry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		shared bool
		wait   time.Duration
		want   error
	}{
		{"writer", false, 5 * time.Millisecond, Bad},
		{"reader", true, 5 * time.Millisecond, Bad},
		{"deadline", false, 2 * time.Millisecond, context.DeadlineExceeded},
		{"cancel", false, 2 * time.Millisecond, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := store.Disk(t.TempDir())
				tr := Tree{DB: d, Root: "app"}
				base, err := tr.WriteContent(t.Context(), "/file", "0", "seed", false, strings.NewReader("initial"))
				ok(t, err)
				x, err := tr.Open(t.Context(), "")
				ok(t, err)
				holder := flock.New(filepath.Join(string(d), tr.Key("head.lock")))
				if tc.shared {
					ok(t, holder.RLock())
				} else {
					ok(t, holder.Lock())
				}
				defer holder.Unlock()
				limit := 20 * time.Millisecond
				if tc.want == context.DeadlineExceeded {
					limit = tc.wait
				}
				ctx, cancel := context.WithTimeout(t.Context(), limit)
				defer cancel()
				if tc.want == context.Canceled {
					time.AfterFunc(tc.wait, cancel)
				}
				x.ctx = ctx
				start := time.Now()
				x.expires = start.Add(5 * time.Millisecond)
				_, err = x.Commit("blocked", "hash")
				if !errors.Is(err, tc.want) || time.Since(start) != tc.wait {
					t.Fatalf("waited %v, got %v, want %v after %v", time.Since(start), err, tc.want, tc.wait)
				}
				ok(t, holder.Unlock())
				// Neither a stale lock nor a receipt from the blocked edit
				// may prevent a fresh writer from using the same base.
				r, err := tr.WriteContent(t.Context(), "/file", base.ID, "next", false, strings.NewReader("next"))
				ok(t, err)
				if r.Parent != base.ID {
					t.Fatal("expired edit changed the head")
				}
				ok(t, tr.CheckContent(t.Context()))
			})
		})
	}
}

func BenchmarkDiskTicketWait(b *testing.B) {
	d := store.Disk(b.TempDir())
	tr := Tree{DB: d, Root: "app"}
	if _, err := tr.WriteContent(b.Context(), "/file", "0", "seed", false, strings.NewReader("initial")); err != nil {
		b.Fatal(err)
	}
	x, err := tr.Open(b.Context(), "")
	if err != nil {
		b.Fatal(err)
	}
	owner, err := d.BeginHeadUpdate(b.Context(), tr.Key("head"), x.tag)
	if err != nil {
		b.Fatal(err)
	}
	defer owner.Close()
	expired := 0
	for b.Loop() {
		w := *x
		ctx, cancel := context.WithTimeout(b.Context(), 25*time.Millisecond)
		w.ctx = ctx
		w.expires = time.Now().Add(3 * time.Millisecond)
		_, err := w.Commit("blocked", "hash")
		cancel()
		if errors.Is(err, Bad) {
			expired++
		} else if !errors.Is(err, context.DeadlineExceeded) {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(expired)/float64(b.N), "expired/op")
}
