package tree

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// Every fourth group retains two contiguous frames, a gap and another frame.
func fragmentedSnapshot(t testing.TB, db store.Store, n int) (*Tx, string) {
	t.Helper()
	ctx := t.Context()
	tr := &Tree{DB: db, Root: "restore"}
	rev := api.Revision{ID: ID()}
	view := View{Revision: rev, Counts: &Counts{}}
	save := func(key string, raw []byte) {
		if err := store.Save(ctx, db, tr.Key(key), raw, ""); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < n; i++ {
		key := "pages/" + ID()
		var b []byte
		add := func() {
			name := fmt.Sprintf("/f%05d", len(view.Pages))
			raw := []byte(fmt.Sprintf(`[{"path":"%s","size":0}]`, name))
			view.Pages = append(view.Pages, &Page{Min: name, Max: name, Key: key, SHA256: api.Hash(raw), Start: int64(len(b)), Length: int64(len(raw))})
			b = append(b, raw...)
			view.Counts.Files++
		}
		add()
		if i%4 == 0 {
			add()
			b = append(b, "unused"...)
			add()
		}
		save(key, b)
	}
	save("views/"+rev.ID, encodeViewBytes(view, true))
	save("head", storedHead(Head{History: []Receipt{{Revision: rev}}}))
	x, err := tr.Open(ctx, rev.ID)
	if err != nil {
		t.Fatal(err)
	}
	return x, rev.ID
}

type slowPageStore struct {
	store.Store
	active, peak, reads atomic.Int32
	fail                bool
}

func (s *slowPageStore) Get(ctx context.Context, k string, off, n int64) (io.ReadCloser, string, error) {
	if !strings.Contains(k, "/pages/") {
		return s.Store.Get(ctx, k, off, n)
	}
	count := s.reads.Add(1)
	now := s.active.Add(1)
	defer s.active.Add(-1)
	for old := s.peak.Load(); old < now && !s.peak.CompareAndSwap(old, now); old = s.peak.Load() {
	}
	if s.fail {
		if count == 2 {
			return nil, "", store.ErrSimInjected
		}
		<-ctx.Done()
		return nil, "", ctx.Err()
	}
	select {
	case <-ctx.Done():
		return nil, "", ctx.Err()
	case <-time.After(2 * time.Millisecond):
	}
	return s.Store.Get(ctx, k, off, n)
}

func TestParallelRestoreFailure(t *testing.T) {
	db := store.NewSimStore(48)
	x, id := fragmentedSnapshot(t, db, 32)
	s := &slowPageStore{Store: db, fail: true}
	x.DB = s
	original := x.ctx
	ctx, cancel := context.WithTimeout(original, 2*time.Second)
	defer cancel()
	x.ctx = ctx
	puts := db.Puts
	if _, err := x.restoreSource(id); !errors.Is(err, store.ErrSimInjected) || s.active.Load() != 0 || db.Puts != puts {
		t.Fatalf("failure did not cancel peers: %v, pending %d, writes %d", err, s.active.Load(), db.Puts-puts)
	}
	x.ctx = original
	s.fail = false
	s.reads.Store(0)
	s.peak.Store(0)
	_, err := x.restoreSource(id)
	ok(t, err)
	if s.reads.Load() != 40 || s.peak.Load() < 2 || s.peak.Load() > 6 || s.active.Load() != 0 {
		t.Fatalf("reads=%d peak=%d pending=%d", s.reads.Load(), s.peak.Load(), s.active.Load())
	}
}

func BenchmarkRestoreFragmented(b *testing.B) {
	db := store.NewSimStore(37)
	x, id := fragmentedSnapshot(b, db, 32)
	s := &slowPageStore{Store: db}
	x.DB = s
	for b.Loop() {
		if _, err := x.restoreSource(id); err != nil {
			b.Fatal(err)
		}
	}
	if int(s.reads.Load()) != 40*b.N || s.active.Load() != 0 {
		b.Fatal("incorrect page read count")
	}
	b.ReportMetric(float64(s.reads.Load())/float64(b.N), "range/op")
	b.ReportMetric(float64(s.peak.Load()), "peak/op")
}

func TestLargeStandaloneScan(t *testing.T) {
	db := store.NewSimStore(19)
	tr := Tree{DB: db, Root: "root"}
	x := &Tx{ctx: t.Context(), Tree: &tr}
	var pages []*Page
	for i := range 4 {
		name := fmt.Sprintf("/f%d", i)
		raw := []byte(fmt.Sprintf(`[{"path":"%s","size":0}]`, name))
		if i == 1 {
			raw = append(raw, strings.Repeat(" ", maxPageGroup)...)
		}
		p := &Page{Key: "pages/" + ID(), SHA256: api.Hash(raw), Min: name, Max: name}
		pages = append(pages, p)
		ok(t, store.Save(x.ctx, db, tr.Key(p.Key), raw, ""))
	}
	var scan pageScan
	for i, p := range pages {
		rows, err := scan.next(x, pages[i:])
		ok(t, err)
		if len(rows) != 1 || rows[0].Path != p.Min {
			t.Fatal("lost page", i)
		}
	}
	if db.Gets != 5 {
		t.Fatal("only the large page needs a serial retry", db.Gets)
	}
	pages[1].SHA256 = api.Hash(nil)
	_, err := scan.next(x, pages)
	ok(t, err)
	if _, err = scan.next(x, pages[1:]); !IsMetadataError(err) {
		t.Fatal("accepted incorrect digest on retry", err)
	}
}
