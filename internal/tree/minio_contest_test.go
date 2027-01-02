package tree

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/wolvever/packfs/internal/store"
)

type contestClient struct {
	*http.Client
	gets, puts, heads atomic.Int64
}

func (c *contestClient) Do(r *http.Request) (*http.Response, error) {
	switch r.Method {
	case http.MethodGet:
		c.gets.Add(1)
	case http.MethodPut:
		c.puts.Add(1)
		if strings.HasSuffix(r.URL.Path, "/head") {
			c.heads.Add(1)
		}
	}
	return c.Client.Do(r)
}

func contestTree(t *testing.T) (*Tree, *contestClient) {
	db := localMinIO(t)
	opts := db.Client.Options()
	calls := &contestClient{Client: opts.HTTPClient.(*http.Client)}
	opts.HTTPClient = calls
	db.Client = s3.New(opts)
	tr := &Tree{Root: "project", DB: db, Cache: NewCache(4 << 20)}
	_, err := tr.WriteContent(t.Context(), "/a", "0", "seed", false, strings.NewReader("value"))
	ok(t, err)
	return tr, calls
}

// Eight proposals start from one checked head. Include the cost of
// resolving all conflicts, including attempts that reach the provider.
func TestMinIOContest(t *testing.T) {
	tr, calls := contestTree(t)
	for wave := range 4 {
		var tx [8]*Tx
		for i := range tx {
			var err error
			tx[i], err = tr.Open(t.Context(), "")
			ok(t, err)
		}
		calls.gets.Store(0)
		calls.puts.Store(0)
		calls.heads.Store(0)
		start := make(chan struct{})
		var ready, done sync.WaitGroup
		ready.Add(len(tx))
		var errs [8]error
		var ids [8]string
		for i, x := range tx {
			done.Go(func() {
				key := ID()
				ready.Done()
				<-start
				rev, err := x.Commit(key, "edit")
				ids[i], errs[i] = rev.ID, err
			})
		}
		ready.Wait()
		now := time.Now()
		close(start)
		done.Wait()
		elapsed := time.Since(now)
		var winner string
		for i, e := range errs {
			if errors.Is(e, Conflict) {
				continue
			}
			ok(t, e)
			if winner != "" || ids[i] == "" {
				t.Fatal("wrong winner count")
			}
			winner = ids[i]
		}
		if winner == "" || calls.heads.Load() == 0 {
			t.Fatal("no successful publication")
		}
		t.Logf("wave=%d ns=%d get=%d put=%d head=%d", wave, elapsed.Nanoseconds(), calls.gets.Load(), calls.puts.Load(), calls.heads.Load())
		cold := *tr
		cold.Cache = nil
		h, err := cold.History(t.Context())
		ok(t, err)
		if len(h) != wave+2 || h[0].ID != winner || h[0].Parent != tx[0].ID {
			t.Fatal("unexpected history")
		}
	}
	ok(t, tr.CheckContent(t.Context()))
}

// Hold the leader until each contender is waiting. A duplicate still
// has to read the winning receipt and view. Other tokens cannot win.
func TestMinIOSinglePublisher(t *testing.T) {
	tr, calls := contestTree(t)
	calls.puts.Store(0)
	calls.heads.Store(0)
	win, errs := diskWaiters(t, tr, "win", "one", "two", "win")
	if calls.heads.Load() != 1 || calls.puts.Load() != 2 {
		t.Fatalf("unexpected publication attempts: heads=%d puts=%d", calls.heads.Load(), calls.puts.Load())
	}
	x := Tx{Tree: tr, ctx: t.Context()}
	calls.gets.Store(0)
	for i, k := range []string{"one", "two", "win"} {
		r, err := x.resolveCommitError(k, "hash", errs[i])
		if k == "win" {
			ok(t, err)
			if r != win {
				t.Fatal("lost successful retry")
			}
		} else if !errors.Is(err, store.Conflict) {
			t.Fatal("lost conflict")
		}
	}
	if calls.gets.Load() != 2 {
		t.Fatalf("expected head and winning view, got %d", calls.gets.Load())
	}
}
