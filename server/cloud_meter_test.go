package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func TestCloudReservationCounts(t *testing.T) {
	var gets atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"receipt"`)
		if r.Method == http.MethodGet {
			gets.Add(1)
			io.WriteString(w, "first")
		}
	}))
	defer s.Close()
	m := &cloudStore{Store: store.NewS3("test-bucket", "us-west-2", s.URL, "test", "test")}
	history := &revisionMeter{Store: m, calls: make(map[string]int64)}
	for i, db := range []store.Store{m, history} {
		tag, err := store.CreateHead(t.Context(), db, fmt.Sprintf("root/%d/head", i), []byte("first"))
		if err != nil || tag != `"receipt"` || gets.Load() != 0 || m.puts.Load() != int64(i+1) {
			t.Fatalf("reservation %d got tag=%q GET=%d PUT=%d err=%v", i, tag, gets.Load(), m.puts.Load(), err)
		}
	}
	if history.calls["put.head"] != 1 || history.calls["bytes.head"] != 5 {
		t.Fatal(history.calls)
	}
}

type sweepStore struct {
	store.Disk
	partial, foreign, left, blocked bool
	batches, singles, walks         int
}

func (s *sweepStore) Walk(ctx context.Context, p string, visit func(string, time.Time) error) error {
	s.walks++
	if err := s.Disk.Walk(ctx, p, visit); err != nil {
		return err
	}
	if s.foreign {
		return visit("outside", time.Time{})
	}
	return nil
}
func (s *sweepStore) Delete(ctx context.Context, k string) error {
	s.singles++
	if s.blocked && strings.HasSuffix(k, "/a") {
		return io.ErrClosedPipe
	}
	return s.Disk.Delete(ctx, k)
}
func (s *sweepStore) DeleteBatch(ctx context.Context, keys []string) (int, error) {
	s.batches++
	if s.blocked {
		return 0, io.ErrClosedPipe
	}
	if !s.left {
		for i, k := range keys {
			if err := s.Disk.Delete(ctx, k); err != nil {
				return i, err
			}
			if s.partial {
				return i + 1, io.ErrUnexpectedEOF
			}
		}
	}
	return len(keys), nil
}
func TestCloudCleanupContinues(t *testing.T) {
	ctx := t.Context()
	db := &sweepStore{Disk: store.Disk(t.TempDir()), blocked: true}
	prefix := "packfs-tests/0123456789abcdef0123456789abcdef/"
	for _, k := range []string{"a", "b"} {
		must(t, store.Save(ctx, db, prefix+k, []byte("ok"), ""))
	}
	if err := cleanCloudPrefix(ctx, db, prefix, t.Logf); err == nil || db.walks != 2 || db.singles != 4 {
		t.Fatalf("expected a final inventory after all retries, got %d walks and %d deletes, err=%v", db.walks, db.singles, err)
	}
	if _, _, e := store.Read(ctx, db, prefix+"b"); !errors.Is(e, store.Missing) {
		t.Fatal("left an unrelated key")
	}
}

func TestCloudCleanup(t *testing.T) {
	ctx := t.Context()
	prefix := "packfs-tests/0123456789abcdef0123456789abcdef/"
	for _, mode := range []string{"batch", "partial", "foreign", "left"} {
		db := &sweepStore{Disk: store.Disk(t.TempDir()), partial: mode == "partial", foreign: mode == "foreign", left: mode == "left"}
		for _, k := range []string{prefix + "a", prefix + "b", "outside"} {
			must(t, store.Save(ctx, db, k, []byte("ok"), ""))
		}
		for _, bad := range []string{"", "/", "packfs-tests/", "other/", prefix + "oops/"} {
			if err := cleanCloudPrefix(ctx, db, bad, t.Logf); err != store.Invalid {
				t.Fatal("invalid scope", bad)
			}
		}
		err := cleanCloudPrefix(ctx, db, prefix, t.Logf)
		if (err != nil) != (db.foreign || db.left) || (db.batches == 0) != db.foreign || (db.singles != 0) != db.partial {
			t.Fatalf("%s: err=%v batches=%d deletes=%d", mode, err, db.batches, db.singles)
		}
		if b, _, e := store.Read(ctx, db, "outside"); e != nil || string(b) != "ok" {
			t.Fatal("outside key changed")
		}
	}
}

// Keep both server caches disabled. Each edit must load its base view.
func cloudColdEdits(t *testing.T, meter *cloudStore, writer, reader *packfs.Client) {
	ctx := t.Context()
	base := "0"
	var first string
	for i := 0; i <= 4; i++ {
		op := "edit"
		if i == 0 {
			op = "initial"
		}
		start := time.Now()
		rev, err := writer.WriteContent(ctx, "/a", base, packfs.Token(), false, strings.NewReader(fmt.Sprint(i)), 1)
		must(t, err)
		meter.report(t, op, start)
		if i == 0 {
			first = rev.ID
		} else if rev.Parent != base {
			t.Fatal("wrong parent")
		}
		base = rev.ID
	}
	for rev, want := range map[string]string{first: "0", base: "4"} {
		var out bytes.Buffer
		must(t, reader.Download(ctx, "/a", rev, &out))
		if out.String() != want {
			t.Fatal("revision mismatch")
		}
	}
}
