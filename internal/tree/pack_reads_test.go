package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

type pairedMetadata struct {
	store.Store
	views, pages *pendingPages
	heads        atomic.Int32
}

func (m *pairedMetadata) Get(ctx context.Context, k string, off, n int64) (io.ReadCloser, string, error) {
	switch {
	case strings.Contains(k, "/views/"):
		return m.views.Get(ctx, k, off, n)
	case strings.Contains(k, "/pages/"):
		return m.pages.Get(ctx, k, off, n)
	}
	m.heads.Add(1)
	return m.Store.Get(ctx, k, off, n)
}

func TestPinnedCloudView(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tr := &Tree{DB: store.NewSimStore(5), Root: "pinned", Keep: 1}
	old := putDiskFiles(t, tr, []byte("old"))
	current := putDiskFiles(t, tr, []byte("new"))
	probe := &pendingPages{Store: tr.DB, ready: make(chan struct{})}
	tr.DB = struct {
		*pendingPages
		store.Direct
	}{probe, nil}
	tr.Cache = NewCache(1 << 20)
	// Each read blocks until both the head and view GET have started.
	x, err := tr.Open(ctx, current.ID)
	ok(t, err)
	if x.ID != current.ID || probe.calls.Load() != 2 {
		t.Fatal("unexpected pinned read", x.ID, probe.calls.Load())
	}
	// This exact view is now warm. A different writer can expire it.
	x, err = tr.Open(ctx, current.ID)
	ok(t, err)
	if probe.calls.Load() != 3 || x.ID != current.ID {
		t.Fatal("warm read must check the head only")
	}
	writer := *tr
	writer.DB, writer.Cache = probe.Store, nil
	next := putDiskFiles(t, &writer, []byte("after"))
	if _, err := tr.Open(ctx, current.ID); !errors.Is(err, Missing) {
		t.Fatal("warm view outlived retention", err)
	}
	latest, err := tr.open(ctx, "", current.ID)
	ok(t, err)
	if latest.ID != next.ID {
		t.Fatal("stale edit hint bypassed the new head")
	}
	if _, err := tr.Open(ctx, old.ID); !errors.Is(err, Missing) {
		t.Fatal("an expired view must remain inaccessible", err)
	}
}

func TestPairedDiffReads(t *testing.T) {
	db := store.NewSimStore(4)
	tr := &Tree{DB: db, Root: "app", Keep: 2}
	first := putDiskFiles(t, tr, []byte("one"))
	second := putDiskFiles(t, tr, []byte("two"))
	probe := &pairedMetadata{
		Store: db,
		views: &pendingPages{Store: db, ready: make(chan struct{})},
		pages: &pendingPages{Store: db, ready: make(chan struct{})},
	}
	tr.DB, tr.Cache = probe, NewCache(1<<20)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	delta, err := tr.ChangesPage(ctx, "/", first.ID, second.ID, "", 1)
	ok(t, err)
	if len(delta.Files) != 1 || delta.Files[0].Digest != store.Hash([]byte("two")) ||
		probe.views.calls.Load() != 2 || probe.pages.calls.Load() != 2 || probe.heads.Load() != 1 {
		t.Fatal(delta, probe.views.calls.Load(), probe.pages.calls.Load(), probe.heads.Load())
	}
}

func TestDiffCanceledPeer(t *testing.T) {
	tr := &Tree{DB: store.Disk(t.TempDir()), Root: "app", Keep: 2}
	first := putDiskFiles(t, tr, []byte("one"))
	second := putDiskFiles(t, tr, []byte("two"))
	old, err := tr.Open(t.Context(), first.ID)
	ok(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	current, err := tr.Open(ctx, second.ID)
	ok(t, err)
	cancel()
	if _, err := current.Diff(old, "/"); !errors.Is(err, context.Canceled) {
		t.Fatalf("ignored canceled peer on disk: %v", err)
	}
}

func smallPacks(t testing.TB, db store.Store, count int, mixed bool) []Entry {
	t.Helper()
	var rows []Entry
	for i := range count {
		key := fmt.Sprintf("uploads/%04d", i)
		data := []byte{0, byte(i), 0, byte(i + 1)}
		if mixed && i%3 == 0 {
			data = []byte{byte(i)}
		}
		if err := store.Save(t.Context(), db, "app/"+key, data, ""); err != nil {
			t.Fatal(err)
		}
		for _, offset := range []int64{1, 3} {
			row := packedRow(fmt.Sprintf("/%04d-%d", i, offset), offset, 1)
			if len(data) == 1 {
				offset = 0 // Two copies of the same standalone object.
				row.Data[0].Offset = offset
			}
			row.Data[0].Key = key
			row.CRC = crc32.ChecksumIEEE(data[offset : offset+1])
			rows = append(rows, row)
		}
	}
	return rows
}

func TestZIPNameEncoding(t *testing.T) {
	rows := []Entry{
		{File: api.File{Path: "/根/plain"}},
		{File: api.File{Path: "/根/😀.txt"}},
		{File: api.File{Path: "/根/空", Directory: true}},
		{File: api.File{Path: "/根/链接", Symlink: "plain"}},
	}
	var out bytes.Buffer
	ok(t, new(Tx).WriteZIP(&out, "/根", rows))
	z, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
	ok(t, err)
	if len(z.File) != len(rows) {
		t.Fatal("missing ZIP entries")
	}
	for _, f := range z.File {
		if f.NonUTF8 || f.Name == "plain" && f.Flags&0x800 != 0 {
			t.Errorf("wrong UTF-8 flag for %q", f.Name)
		}
	}
}

func TestSmallPackReads(t *testing.T) {
	for _, selection := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		db := &pendingPages{Store: store.NewSimStore(8), ready: make(chan struct{})}
		const packs = 19
		rows := smallPacks(t, db, packs, true)
		want := func(i int) byte {
			if i/2%3 == 0 {
				return byte(i / 2)
			}
			return byte(i/2 + i%2)
		}
		slices.Reverse(rows)
		x := &Tx{Tree: &Tree{Root: "app", DB: db}, ctx: ctx}
		var out bytes.Buffer
		if selection {
			ok(t, x.PrepareSelection(rows)(&out))
			for i := range rows {
				var frame [11]byte
				_, err := io.ReadFull(&out, frame[:])
				ok(t, err)
				if int(binary.LittleEndian.Uint32(frame[:])) != len(rows)-1-i || binary.LittleEndian.Uint32(frame[4:]) != 1 || frame[10] != want(i) {
					t.Fatalf("bad frame %d: %x", i, frame)
				}
			}
			if out.Len() != 0 {
				t.Fatal("extra frames")
			}
		} else {
			ok(t, x.WriteZIP(&out, "/", rows))
			z, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
			ok(t, err)
			if len(z.File) != len(rows) {
				t.Fatal("missing files")
			}
			for i, file := range z.File {
				r, err := file.Open()
				ok(t, err)
				data, err := io.ReadAll(r)
				ok(t, err)
				ok(t, r.Close())
				if "/"+file.Name != rows[i].Path || len(data) != 1 || data[0] != want(i) {
					t.Fatalf("bad ZIP member %d: %s %x", i, file.Name, data)
				}
			}
		}
		if db.calls.Load() != packs {
			t.Fatalf("expected one GET per pack, got %d", db.calls.Load())
		}
	}
}

func TestSmallPackReadFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	rows := smallPacks(t, store.NewSimStore(8), 20, false)
	db := &failPageRead{}
	x := &Tx{Tree: &Tree{Root: "app", DB: db}, ctx: ctx}
	err := x.WriteZIP(io.Discard, "/", rows)
	if !errors.Is(err, io.ErrUnexpectedEOF) || db.calls.Load() > 6 || ctx.Err() != nil {
		t.Fatal(err, db.calls.Load(), ctx.Err())
	}

	// The generic range reader may cache a short response from a damaged pack.
	storage := store.NewSimStore(18)
	rows = smallPacks(t, storage, 2, false)
	x.DB, x.Cache = storage, NewCache(1<<20)
	first := rows[0].Data[0]
	_, err = x.cachedRange(first.Key, first.Offset, 3, func() ([]byte, error) { return []byte("x"), nil })
	ok(t, err)
	if err := x.PrepareSelection(rows)(io.Discard); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("accepted a short cached batch", err)
	}
}

type delayedPacks struct{ store.Store }

func (d delayedPacks) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	time.Sleep(10 * time.Millisecond)
	return d.Store.Get(ctx, key, off, n)
}

func BenchmarkSmallPackReads(b *testing.B) {
	db := delayedPacks{store.NewSimStore(8)}
	rows := smallPacks(b, db, 24, false)
	x := &Tx{Tree: &Tree{Root: "app", DB: db}, ctx: b.Context()}
	for b.Loop() {
		if err := x.WriteZIP(io.Discard, "/", rows); err != nil {
			b.Fatal(err)
		}
	}
}
