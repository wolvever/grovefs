package tree

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	g "github.com/wolvever/packfs/sdk"
)

func TestSharedPageRanges(t *testing.T) {
	ctx := t.Context()
	db := &Tree{DB: store.Disk(t.TempDir()), Root: "data", GroupPages: true, Keep: 8, Cache: NewCache(8 << 20)}
	seed, e := db.Open(ctx, "")
	ok(t, e)
	for i := range 3 * pageSize {
		v := Entry{File: g.File{Path: fmt.Sprintf("/%04d", i), Digest: g.Hash(nil)}}
		if i%pageSize == 0 {
			key := fmt.Sprintf("uploads/part%d", i)
			ok(t, store.Save(ctx, db.DB, db.Key(key), []byte("test"), ""))
			v.Data = []Segment{{Key: key}, {Key: fmt.Sprintf("archives/rev%d/file", i)}}
		}
		ok(t, seed.Set(v))
	}
	first, e := seed.Commit("", "")
	ok(t, e)
	tx, e := db.Open(ctx, "")
	ok(t, e)
	if len(tx.Pages) != 3 || tx.Pages[0].Key != tx.Pages[2].Key || tx.Pages[2].Start == 0 {
		t.Fatal("expected shared object")
	}
	// The first and third ranges survive an edit in the middle range.
	ok(t, tx.Erase("/0513"))
	second, e := tx.Commit("", "")
	ok(t, e)
	db.GroupPages = false
	delta, e := db.Changes(ctx, "/", first.ID, second.ID)
	ok(t, e)
	if !slices.Equal(delta.Removed, []string{"/0513"}) || len(delta.Files) != 0 {
		t.Fatalf("bad range diff: %d / %d", len(delta.Files), len(delta.Removed))
	}
	refs, e := db.ArchiveDependencies(ctx)
	ok(t, e)
	if !slices.Equal(refs, []string{"rev0", "rev1024", "rev512"}) {
		t.Fatal(refs)
	}
	for _, hours := range []int{4, 30} {
		_, e = db.Collect(ctx, time.Now().Add(time.Duration(hours)*time.Hour))
		ok(t, e)
	}
	db.Cache = nil
	for _, id := range []string{first.ID, second.ID} {
		tx, e = db.Open(ctx, id)
		ok(t, e)
		list, e := tx.Scan("/", "", 0)
		ok(t, e)
		want := 3 * pageSize
		if id == second.ID {
			want--
		}
		if len(list) != want {
			t.Fatal(id, len(list))
		}
		for i := range 3 {
			_, _, e = store.Read(ctx, db.DB, db.Key(fmt.Sprintf("uploads/part%d", i*pageSize)))
			ok(t, e)
		}
	}
}

type pageFailure struct {
	store.Store
	active, peak, published atomic.Int32
	ready                   chan struct{}
}

func (s *pageFailure) Put(ctx context.Context, key string, r io.Reader, n int64, match string) error {
	if strings.Contains(key, "/pages/") {
		count := s.active.Add(1)
		defer s.active.Add(-1)
		for old := s.peak.Load(); count > old; old = s.peak.Load() {
			if s.peak.CompareAndSwap(old, count) {
				break
			}
		}
		if count == 2 {
			select {
			case s.ready <- struct{}{}:
			default:
			}
			return io.ErrShortWrite
		}
		select {
		case <-s.ready:
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
			return errors.New("page writes did not overlap")
		}
	} else {
		s.published.Add(1)
	}
	return s.Store.Put(ctx, key, r, n, match)
}

func TestFailedPageWriteDoesNotPublish(t *testing.T) {
	db := &pageFailure{Store: store.Disk(t.TempDir()), ready: make(chan struct{}, 1)}
	tr := Tree{DB: db, Root: "data"}
	tx, e := tr.Open(t.Context(), "")
	ok(t, e)
	for i := range pageSize + 1 {
		ok(t, tx.Set(Entry{File: g.File{Path: fmt.Sprintf("/%04d", i)}}))
	}
	if _, e = tx.Commit("", ""); !errors.Is(e, io.ErrShortWrite) || db.peak.Load() != 2 || db.active.Load() != 0 || db.published.Load() != 0 {
		t.Fatalf("err=%v active=%d peak=%d published=%d", e, db.active.Load(), db.peak.Load(), db.published.Load())
	}
}
