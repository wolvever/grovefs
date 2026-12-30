package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func packedRow(name string, off, length int64) Entry {
	return Entry{File: packfs.File{Path: name, Size: length}, Data: []Segment{{Key: "uploads/pack", Offset: off, Length: length}}}
}

func TestSelectionWindows(t *testing.T) {
	db := store.NewSimStore(10)
	x := &Tx{Tree: &Tree{DB: db, Root: "scope", Cache: NewCache(1 << 20)}, ctx: t.Context()}
	data := make([]byte, 40<<10)
	copy(data[10:], "abc")
	copy(data[50:], "df")
	copy(data[39000:], "Z")
	ok(t, store.Save(x.ctx, db, x.Key("uploads/pack"), data, ""))
	rows := []Entry{packedRow("/z", 39000, 1), packedRow("/a", 10, 3), packedRow("/b", 10, 3), packedRow("/d", 50, 2), packedRow("/empty", 100, 0)}
	rows[3].Data[0].Method = zip.Deflate
	var want bytes.Buffer
	for _, i := range []int{1, 2, 3, 4, 0} {
		s := rows[i].Data[0]
		ok(t, binary.Write(&want, binary.LittleEndian, uint32(i)))
		ok(t, binary.Write(&want, binary.LittleEndian, uint32(s.Length)))
		ok(t, binary.Write(&want, binary.LittleEndian, s.Method))
		want.Write(data[s.Offset : s.Offset+s.Length])
	}
	check := func(gets int64) {
		t.Helper()
		fn := x.PrepareSelection(append([]Entry(nil), rows...))
		var got bytes.Buffer
		ok(t, fn(&got))
		if !bytes.Equal(got.Bytes(), want.Bytes()) || db.Gets != gets {
			t.Fatalf("expected records %x, got %x in %d reads", want.Bytes(), got.Bytes(), db.Gets)
		}
	}
	check(2)
	check(2)
	ok(t, x.WriteZIP(io.Discard, "/", append([]Entry(nil), rows...)))
	if db.Gets != 2 {
		t.Fatal("ZIP could not reuse the streamed ranges")
	}
	x.Cache = NewCache(1 << 20)
	_, err := x.cached("uploads/pack", 0, -1)
	ok(t, err)
	check(3)
}

type selectionStore struct {
	store.Store
	read io.ReadCloser
}

func (s selectionStore) Get(context.Context, string, int64, int64) (io.ReadCloser, string, error) {
	return s.read, "", nil
}

type selectionSink struct {
	sent chan struct{}
}

func (s selectionSink) Write(p []byte) (int, error) {
	select {
	case s.sent <- struct{}{}:
	default:
	}
	return len(p), nil
}

func TestSelectionStartsBeforeRangeEnds(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	defer r.Close()
	x := &Tx{Tree: &Tree{DB: selectionStore{read: r}, Cache: NewCache(1 << 20)}, ctx: t.Context()}
	rows := []Entry{packedRow("/a", 1, 32768), packedRow("/b", 32769, 1)}
	stream := x.PrepareSelection(rows)
	dst := selectionSink{sent: make(chan struct{}, 1)}
	done := make(chan error, 1)
	go func() { done <- stream(dst) }()
	if _, err := w.Write(make([]byte, 32768)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-dst.sent:
	case <-time.After(4 * time.Second):
		t.Fatal("first frame waited for the final byte")
	}
	ok(t, w.Close())
	if err := <-done; !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("expected truncated range", err)
	}
	if x.Cache.used != 0 {
		t.Fatal("cached a partial response")
	}
}

func TestSelectionSlowWriterDoesNotBlockWaiter(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	r, w := io.Pipe()
	defer w.Close()
	defer r.Close()
	x := &Tx{Tree: &Tree{DB: selectionStore{read: r}, Cache: NewCache(1 << 20)}, ctx: ctx}
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- x.streamSelection("uploads/pack", 1, 65536, func(data []byte) error {
			close(started)
			<-ctx.Done()
			return io.ErrClosedPipe
		})
	}()
	go func() { _, _ = w.Write(make([]byte, 32768)) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("no partial write")
	}

	// Wait for a second consumer to join the same in-flight range.
	wait := waitingContext{ctx, make(chan struct{}, 1)}
	other := *x
	other.ctx = wait
	result := make(chan error, 1)
	go func() {
		b, err := other.cached("uploads/pack", 1, 65536)
		if err == nil && len(b) != 65536 {
			err = io.ErrUnexpectedEOF
		}
		result <- err
	}()
	select {
	case <-wait.waiting:
	case <-ctx.Done():
		t.Fatal("no waiter")
	}
	go func() {
		_, _ = w.Write(make([]byte, 32768))
		_ = w.Close()
	}()
	select {
	case err := <-result:
		ok(t, err)
	case <-ctx.Done():
		t.Fatal("the slow response blocked another reader")
	}
	cancel()
	if err := <-done; !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}
