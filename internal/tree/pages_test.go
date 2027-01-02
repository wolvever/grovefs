package tree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

type countPageReads struct {
	store.Store
	gets atomic.Int32
}

func (c *countPageReads) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if strings.Contains(key, "/pages/") {
		c.gets.Add(1)
	}
	return c.Store.Get(ctx, key, off, n)
}

func TestStandalonePageAfterListing(t *testing.T) {
	for _, grouped := range []bool{true, false} {
		ctx := t.Context()
		db := &countPageReads{Store: store.Disk(t.TempDir())}
		tr := Tree{DB: db, Root: "listing", GroupPages: grouped, Keep: 4}
		x, err := tr.Open(ctx, "")
		ok(t, err)
		ok(t, x.Set(Entry{File: packfs.File{Path: "/only", Digest: packfs.Hash(nil)}}))
		rev, err := x.Commit("", "")
		ok(t, err)
		tr.Cache = NewCache(2 << 20)
		x, err = tr.Open(ctx, rev.ID)
		ok(t, err)
		if len(x.Pages) != 1 || x.Pages[0].Length != 0 {
			t.Fatal("expected a single page")
		}
		_, err = x.Files("/", "", 100)
		ok(t, err)
		y, err := tr.Open(ctx, rev.ID)
		ok(t, err)
		row, err := y.Lookup("/only")
		ok(t, err)
		if row.Path != "/only" || db.gets.Load() != 1 {
			t.Fatalf("group=%t reads=%d", grouped, db.gets.Load())
		}
	}
}

// Two independent objects must both start before either can finish.
type pendingPages struct {
	store.Store
	ready chan struct{}
	calls atomic.Int32
}

func (s *pendingPages) Get(ctx context.Context, k string, off, n int64) (io.ReadCloser, string, error) {
	if s.calls.Add(1) == 2 {
		close(s.ready)
	}
	select {
	case <-s.ready:
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	return s.Store.Get(ctx, k, off, n)
}
func TestDiffIndependentReads(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := &pendingPages{Store: store.Disk(t.TempDir()), ready: make(chan struct{})}
	tr := &Tree{DB: db, Root: "diff", Cache: NewCache(1 << 20)}
	old := &Tx{Tree: tr, ctx: ctx}
	current := &Tx{Tree: tr, ctx: ctx}
	current.ID = ID()
	for _, name := range []string{"/a", "/b"} {
		p := &Page{Min: name, Max: name, Key: "pages/" + ID()}
		row := packfs.File{Path: name, Digest: packfs.Hash(nil)}
		ok(t, store.Save(ctx, db, tr.Key(p.Key), JSON([]packfs.File{row}), ""))
		current.Pages = append(current.Pages, p)
	}
	out, err := current.Diff(old, "/")
	ok(t, err)
	if len(out.Files) != 2 || out.Files[0].Path != "/a" || out.Files[1].Path != "/b" || db.calls.Load() != 2 {
		t.Fatal(out, db.calls.Load())
	}
}

type failPageRead struct {
	store.Store
	calls atomic.Int32
}

func (s *failPageRead) Get(ctx context.Context, _ string, _, _ int64) (io.ReadCloser, string, error) {
	if s.calls.Add(1) == 1 {
		return nil, "", io.ErrUnexpectedEOF
	}
	<-ctx.Done()
	return nil, "", ctx.Err()
}

func TestDiffStopsAtFailedRead(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := &failPageRead{}
	tr := &Tree{DB: db, Root: "failure"}
	old := &Tx{Tree: tr, ctx: ctx}
	current := &Tx{Tree: tr, ctx: ctx}
	current.ID = ID()
	for i := range 20 {
		name := fmt.Sprintf("/%03d", i)
		current.Pages = append(current.Pages, &Page{Min: name, Max: name, Key: "pages/" + ID()})
	}
	_, err := current.Diff(old, "/")
	if !errors.Is(err, io.ErrUnexpectedEOF) || db.calls.Load() > 4 || ctx.Err() != nil {
		t.Fatal(err, db.calls.Load(), ctx.Err())
	}
}

func TestPinnedChangeView(t *testing.T) {
	tr := &Tree{DB: store.Disk(t.TempDir()), Root: "views", Keep: 2}
	first := putDiskFiles(t, tr, []byte("one"))
	second := putDiskFiles(t, tr, []byte("two"))
	db := tr.DB
	tr.Cache = NewCache(1 << 20)
	// The first two reads (pinned view and head) must overlap.
	blocked := &pendingPages{Store: db, ready: make(chan struct{})}
	tr.DB = blocked
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out, err := tr.Changes(ctx, "/", first.ID, second.ID)
	ok(t, err)
	if len(out.Files) != 1 || out.Files[0].Digest != packfs.Hash([]byte("two")) {
		t.Fatal(out)
	}
	tr.DB = db
	third := putDiskFiles(t, tr, []byte("three"))
	// The cached view still exists. Its revision is no longer retained.
	probe := &countPageReads{Store: db}
	tr.DB = probe
	if _, err := tr.Changes(ctx, "/", third.ID, first.ID); !errors.Is(err, Missing) || probe.gets.Load() != 0 {
		t.Fatal(err, probe.gets.Load())
	}
}

type waitingContext struct {
	context.Context
	waiting chan struct{}
}

func (c waitingContext) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func TestCacheWaiterSurvivesOwnerCancellation(t *testing.T) {
	cache := NewCache(1 << 20)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	owner, stop := context.WithCancel(ctx)
	defer stop()
	started := make(chan struct{})
	go func() {
		_, _ = cache.get(owner, "key", func() ([]byte, error) {
			close(started)
			<-owner.Done()
			return nil, owner.Err()
		})
	}()
	<-started
	// The waiter signals from the select on the in-flight entry.
	waiter := waitingContext{ctx, make(chan struct{}, 1)}
	go func() {
		select {
		case <-waiter.waiting:
			stop()
		case <-ctx.Done():
		}
	}()
	data, err := cache.get(waiter, "key", func() ([]byte, error) { return []byte("ok"), nil })
	ok(t, err)
	if string(data) != "ok" {
		t.Fatal("lost retry")
	}
}

func TestPageGroupLimits(t *testing.T) {
	for _, tc := range []struct {
		count, bytes int
		full         bool
	}{
		{7, 1 << 20, false},
		{7, 1<<20 + 1, true},
		{8, 512 << 10, false},
		{8, 512<<10 + 1, true},
		{15, 512 << 10, false},
		{16, 4096, true},
	} {
		if fullPageGroup(tc.count, tc.bytes) != tc.full {
			t.Errorf("pages=%d proposed bytes=%d want split=%t", tc.count, tc.bytes, tc.full)
		}
	}
}

func TestProjectedListing(t *testing.T) {
	ctx := t.Context()
	db := &countPageReads{Store: store.Disk(t.TempDir())}
	tr := Tree{DB: db, Root: "listing", GroupPages: true, Keep: 4}
	x, e := tr.Open(ctx, "")
	ok(t, e)
	// The ninth page crosses prefixes. It must not need a second GET.
	const count = 8*pageSize + 17
	digest := packfs.Hash([]byte("hello"))
	for i := range count {
		f := packfs.File{Path: fmt.Sprintf("/src/%04d", i), Size: 5, Digest: digest, Executable: i%2 == 1}
		ok(t, x.Set(Entry{File: f, Data: []Segment{{Key: "uploads/example", Length: 5}}}))
	}
	ok(t, x.Set(Entry{File: packfs.File{Path: "/src2/extra"}}))
	rev, e := x.Commit("", "")
	ok(t, e)
	tr.Cache = NewCache(2 << 20)
	x, e = tr.Open(ctx, rev.ID)
	ok(t, e)
	if len(x.Pages) != 9 || x.Pages[8].Max != "/src2/extra" {
		t.Fatal("missing partial page")
	}
	var offset int64
	for i, p := range x.Pages {
		if p.Key != x.Pages[0].Key || p.Start != offset || p.Length <= 0 {
			t.Fatalf("noncontiguous page %d at offset %d", i, p.Start)
		}
		offset += p.Length
	}
	all, e := x.Files("/src", "", 5000)
	ok(t, e)
	if len(all) != count || db.gets.Load() != 1 {
		t.Fatal(len(all), db.gets.Load())
	}
	all[0].Path = "changed"
	var after string
	for i := 0; i < count; {
		part, e := x.Files("/src", after, 137)
		ok(t, e)
		if len(part) == 0 || len(part) > 137 {
			t.Fatal("missing page")
		}
		for _, v := range part {
			if v.Path != fmt.Sprintf("/src/%04d", i) || v.Executable != (i%2 == 1) || v.Size != 5 || v.Digest != digest {
				t.Fatal(i, v)
			}
			after = v.Path
			i++
		}
	}
	if db.gets.Load() != 1 {
		t.Fatal("reloaded cached listing")
	}
	first, e := x.Lookup("/src/0000")
	ok(t, e)
	if db.gets.Load() != 1 {
		t.Fatal("lookup reloaded the cached group")
	}
	if len(first.Data) != 1 || first.Data[0].Key != "uploads/example" {
		t.Fatal("lost segment")
	}
}

func TestPageFrame(t *testing.T) {
	plain := bytes.Repeat([]byte("abc"), 4096)
	frame := encodePage(plain)
	if len(frame) >= len(plain) {
		t.Fatal("frame did not shrink")
	}
	for _, v := range [][]byte{plain, frame} {
		decoded, e := decodePage(v)
		ok(t, e)
		if !bytes.Equal(decoded, plain) {
			t.Fatal("damaged payload")
		}
	}
	for _, bad := range [][]byte{frame[:len(frame)-1], append(bytes.Clone(frame), 0), []byte(pageMagic)} {
		if _, e := decodePage(bad); e == nil {
			t.Fatal("accepted invalid frame")
		}
	}
}

func TestSharedPageRanges(t *testing.T) {
	ctx := t.Context()
	db := &Tree{DB: store.Disk(t.TempDir()), Root: "data", GroupPages: true, Keep: 8, Cache: NewCache(8 << 20)}
	seed, e := db.Open(ctx, "")
	ok(t, e)
	for i := range 3 * pageSize {
		v := Entry{File: packfs.File{Path: fmt.Sprintf("/%04d", i), Digest: packfs.Hash(nil)}}
		if i%pageSize == 0 {
			key := fmt.Sprintf("uploads/part%d", i)
			data := []byte("test")
			ok(t, store.Save(ctx, db.DB, db.Key(key), data, ""))
			v.Size, v.Digest, v.CRC = int64(len(data)), packfs.Hash(data), crc32.ChecksumIEEE(data)
			v.Data = []Segment{{Key: key, Length: v.Size}}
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
	for _, hours := range []int{4, 30} {
		_, e = db.Collect(ctx, time.Now().Add(time.Duration(hours)*time.Hour))
		ok(t, e)
	}
	db.Cache = nil
	ok(t, db.CheckContent(ctx))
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
	} else if !strings.HasSuffix(key, "/head") || match != "" {
		// An empty create-only reservation publishes no revision.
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
		ok(t, tx.Set(Entry{File: packfs.File{Path: fmt.Sprintf("/%04d", i)}}))
	}
	if _, e = tx.Commit("", ""); !errors.Is(e, io.ErrShortWrite) || db.peak.Load() != 2 || db.active.Load() != 0 || db.published.Load() != 0 {
		t.Fatalf("err=%v active=%d peak=%d published=%d", e, db.active.Load(), db.peak.Load(), db.published.Load())
	}
	empty, err := tr.Open(t.Context(), "")
	ok(t, err)
	if empty.ID != "0" || len(empty.Head.History) != 0 {
		t.Fatal("failed write exposed a revision")
	}
}

func TestAdaptivePagesAcrossWriters(t *testing.T) {
	ctx := t.Context()
	tr := Tree{Root: "adaptive", DB: store.Disk(t.TempDir()), Keep: 10, GroupPages: true}
	open := func(rev string) *Tx {
		// Each server starts with a cold cache. All decisions use the stored view.
		tr.Cache = NewCache(2 << 20)
		x, err := tr.Open(ctx, rev)
		ok(t, err)
		return x
	}
	x := open("")
	update := func(i int, mode bool) {
		ok(t, x.Set(Entry{File: packfs.File{Path: fmt.Sprintf("/%04d", i), Digest: packfs.Hash(nil), Executable: mode}}))
	}
	commit := func(want int) string {
		rev, err := x.Commit("", "")
		ok(t, err)
		x = open(rev.ID)
		if len(x.Pages) != want {
			t.Fatalf("got %d pages, want %d", len(x.Pages), want)
		}
		return rev.ID
	}
	for i := range 2 * pageSize {
		update(i, false)
	}
	base := commit(2)
	update(0, true)
	commit(2)
	update(pageSize, true)
	before := commit(2)
	update(pageSize+1, true)
	after := commit(1 + pageSize/editPageSize)
	if x.LastEdit != 0 {
		t.Fatal("stale hint after split")
	}
	rows, e := x.Files("/", "", 2*pageSize)
	ok(t, e)
	if len(rows) != 2*pageSize || !rows[pageSize+1].Executable {
		t.Fatal("incomplete listing")
	}
	delta, e := tr.Changes(ctx, "/", before, after)
	ok(t, e)
	if len(delta.Files) != 1 || delta.Files[0].Path != rows[pageSize+1].Path {
		t.Fatal("incorrect split diff")
	}
	update(0, false)
	commit(9)
	update(1, true)
	update(2, true)
	commit(9)
	if x.LastEdit != 0 {
		t.Fatal("batch must clear hint")
	}
	tr.GroupPages = false
	old, e := open(base).Lookup("/0000")
	ok(t, e)
	if old.Executable {
		t.Fatal("published entry changed")
	}
	if _, err := decodePage([]byte("PFZ2")); !errors.Is(err, errMetadata) {
		t.Fatal("accepted unknown page codec")
	}
}

func TestRepeatedBatchUsesImmutablePages(t *testing.T) {
	ctx := t.Context()
	db := &countPageReads{Store: store.NewSimStore(1)}
	tr := Tree{DB: db, Root: "batch", GroupPages: true, Keep: 6, Cache: NewCache(8 << 20)}
	open := func(id string) *Tx {
		x, err := tr.Open(ctx, id)
		ok(t, err)
		return x
	}
	file := func(i int, on bool) Entry {
		return Entry{File: packfs.File{Path: fmt.Sprintf("/%04d", i), Executable: on, Digest: packfs.Hash(nil)}}
	}
	x := open("")
	for i := range 3 * pageSize {
		ok(t, x.Set(file(i, false)))
	}
	rev, err := x.Commit("", "")
	ok(t, err)
	base := rev.ID
	for turn := range 2 {
		x = open("")
		if len(x.Pages) != 3 {
			t.Fatal("split on first edit")
		}
		for _, i := range []int{0, 2 * pageSize} {
			ok(t, x.Set(file(i+turn, true)))
		}
		rev, err = x.Commit("", "")
		ok(t, err)
		// A different server handles the next edit from the persisted hints.
		if turn == 0 {
			tr.Cache = NewCache(8 << 20)
		}
	}
	x = open("")
	if len(x.Pages) != 1+2*(pageSize/editPageSize) || len(x.RecentEdits) != 0 {
		t.Fatal("incorrect split", len(x.Pages), x.RecentEdits)
	}
	before := db.gets.Load()
	for _, i := range []int{0, 1, 2 * pageSize, 2*pageSize + 1} {
		v, e := x.Lookup(file(i, false).Path)
		ok(t, e)
		if !v.Executable {
			t.Fatal(i)
		}
	}
	if db.gets.Load() != before {
		t.Fatal("reloaded just-written pages")
	}
	tr.Cache = nil
	prev := open(base)
	current := open(rev.ID)
	rows, e := current.Files("/", "", 3*pageSize)
	ok(t, e)
	if len(rows) != 3*pageSize {
		t.Fatal(len(rows))
	}
	for i, v := range rows {
		want := i < 2 || i >= 2*pageSize && i < 2*pageSize+2
		if v != file(i, want).File {
			t.Fatal(i, v)
		}
		if want {
			old, e := prev.Lookup(v.Path)
			ok(t, e)
			if old.Executable {
				t.Fatal("base changed", i)
			}
		}
	}
}

func TestCachedEditsOwnTheirBytes(t *testing.T) {
	ctx := t.Context()
	tr := Tree{DB: store.NewSimStore(12), Root: "links", Keep: 3, GroupPages: true, Cache: NewCache(8 << 10)}
	x, e := tr.Open(ctx, "")
	ok(t, e)
	link := func(target string) Entry {
		return Entry{File: packfs.File{Path: "/link", Symlink: target, Digest: packfs.Hash([]byte(target))}}
	}
	ok(t, x.Set(link("a")))
	rev, e := x.Commit("", "")
	ok(t, e)
	x, e = tr.Open(ctx, rev.ID)
	ok(t, e)
	ok(t, x.Set(link("b")))
	row := Entry{File: packfs.File{Path: "/b", Size: 1, Digest: packfs.Hash([]byte("b"))}, Data: []Segment{{Key: "uploads/test", Length: 1}}}
	ok(t, x.Set(row))
	updated, e := x.Commit("", "")
	ok(t, e)
	// Neither an input segment nor later edits to the writer may leak into
	// another transaction that reads from the page cache.
	row.Data[0].Key = "uploads/replaced"
	ok(t, x.Erase("/link"))
	y, e := tr.Open(ctx, updated.ID)
	ok(t, e)
	got, e := y.Lookup("/b")
	ok(t, e)
	if len(got.Data) != 1 || got.Data[0].Key != "uploads/test" {
		t.Fatal(got)
	}
	got, e = y.Lookup("/link")
	ok(t, e)
	if got.Symlink != "b" {
		t.Fatal(got)
	}
	ok(t, y.Erase("/link"))
	_, e = y.Commit("", "")
	ok(t, e)
	z, e := tr.Open(ctx, "")
	ok(t, e)
	if _, e = z.Lookup("/link"); !errors.Is(e, Missing) {
		t.Fatal(e)
	}
	if tr.Cache.used > tr.Cache.limit {
		t.Fatal("cache exceeds byte limit")
	}
}

func TestPublishedSmallPage(t *testing.T) {
	ctx := t.Context()
	db := &countPageReads{Store: store.NewSimStore(7)}
	tr := Tree{DB: db, Root: "published", GroupPages: true, Keep: 4, Cache: NewCache(8 << 20)}
	x, err := tr.Open(ctx, "")
	ok(t, err)
	for i := range 32 {
		ok(t, x.Set(Entry{File: packfs.File{Path: fmt.Sprintf("/file-%02d", i), Digest: packfs.Hash(nil)}}))
	}
	_, err = x.Commit("", "")
	ok(t, err)
	rev, err := tr.WriteContent(ctx, "/file-11", "", "", false, strings.NewReader("changed"))
	ok(t, err)
	x, err = tr.Open(ctx, rev.ID)
	ok(t, err)
	p := x.Pages[0]
	key := tr.Key(p.Key)
	raw, _, err := store.Read(ctx, db, key)
	ok(t, err)
	cached := tr.Cache.residentBytes("single:" + key)
	plain, err := decodePage(raw)
	ok(t, err)
	if len(plain) <= len(raw) || !bytes.Equal(plain, cached) {
		t.Fatal("expected a compressed object and a plain cached page")
	}
	db.gets.Store(0)
	for _, listing := range []bool{false, true} {
		data, err := x.pageBytes(p, listing)
		ok(t, err)
		if !bytes.Equal(data, plain) || db.gets.Load() != 0 {
			t.Fatal("expected a local read")
		}
	}
	// Ranges refer to encoded bytes. Never slice the plain representation.
	part := *p
	part.Length = int64(len(raw))
	data, err := x.pageBytes(&part, false)
	ok(t, err)
	if !bytes.Equal(data, plain) || db.gets.Load() != 1 {
		t.Fatal("range used the standalone cache")
	}
	// The same edit on a small cache must keep the compact representation.
	tr.Cache = NewCache(64 << 10)
	rev, err = tr.WriteContent(ctx, "/file-12", rev.ID, "", false, strings.NewReader("next"))
	ok(t, err)
	x, err = tr.Open(ctx, rev.ID)
	ok(t, err)
	key = tr.Key(x.Pages[0].Key)
	raw, _, err = store.Read(ctx, db, key)
	ok(t, err)
	if !bytes.HasPrefix(raw, []byte(pageMagic)) || !bytes.Equal(raw, tr.Cache.residentBytes("single:"+key)) {
		t.Fatal("small cache should keep the encoded page")
	}
	tr.Cache = NewCache(8 << 20)
	ok(t, tr.CheckContent(ctx))
}
