package tree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

type pairedRecipes struct {
	store.Store
	count atomic.Int32
	ready chan struct{}
}

func (s *pairedRecipes) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if blocked(key) {
		// Hold the first recipe until the second read starts. Comparing
		// elapsed times cannot reliably detect serialization on CI.
		if s.count.Add(1) == 2 {
			close(s.ready)
		}
		select {
		case <-s.ready:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	return s.Store.Get(ctx, key, off, n)
}

func TestDeltaColdRecipes(t *testing.T) {
	tr := &Tree{DB: store.Disk(t.TempDir()), Root: "cold", Keep: 2}
	a := bytes.Repeat([]byte("A"), 3*maxChunk+79)
	b := bytes.Clone(a)
	b[len(b)-1] = 'B'
	source := putDiskFiles(t, tr, a)
	target := putDiskFiles(t, tr, b)
	meter := &pairedRecipes{Store: tr.DB, ready: make(chan struct{})}
	tr.DB = meter
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req := packfs.DeltaRequest{Path: "/a", Revision: target.ID, Base: source.ID, Digest: packfs.Hash(a)}
	stream, err := tr.PrepareDelta(ctx, req)
	ok(t, err)
	if stream == nil || meter.count.Load() != 2 {
		t.Fatalf("expected a delta with two cold recipes, got %d reads", meter.count.Load())
	}
	var data bytes.Buffer
	ok(t, stream(&data))
	if data.Len() == 0 || data.Len() >= maxChunk {
		t.Fatal("unexpected delta length", data.Len())
	}
	req.Digest = packfs.Hash(b)
	stream, err = tr.PrepareDelta(ctx, req)
	ok(t, err)
	if stream != nil {
		t.Fatal("reused the wrong base")
	}
}

func TestDeltaReusesFullPack(t *testing.T) {
	// Remove the backing object to catch accidental range requests.
	db := store.Disk(t.TempDir())
	tr := &Tree{DB: db, Root: "one", Cache: NewCache(1 << 20)}
	x := &Tx{Tree: tr, ctx: t.Context()}
	key := "uploads/" + ID() + "/" + ID()
	ok(t, store.Save(t.Context(), db, x.Key(key), []byte("0123456789"), ""))
	_, err := x.cached(key, 0, -1)
	ok(t, err)
	ok(t, db.Delete(t.Context(), x.Key(key)))
	got, err := x.cached(key, 3, 4)
	ok(t, err)
	if string(got) != "3456" || cap(got) != 4 {
		t.Fatal("wrong cached range", got)
	}
	if _, err := x.cached(key, 7, 4); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("accepted invalid range", err)
	}
	y := &Tx{Tree: &Tree{Root: "two", DB: db, Cache: tr.Cache}, ctx: t.Context()}
	if _, err := y.cached(key, 3, 4); !errors.Is(err, store.Missing) {
		t.Fatal("cross-root cache hit", err)
	}
}
