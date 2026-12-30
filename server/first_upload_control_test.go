package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

// Keep SDK part PUTs on loopback. Apply one delay per storage request,
// including parallel part PUTs, without adding a bandwidth limit.
type controlStore struct {
	*store.SimStore
	url                                                             string
	rtt                                                             time.Duration
	gets, puts, walks, starts, copies, completes, parts, sent, read atomic.Int64
}

func (s *controlStore) Sign(context.Context, string, int64) (store.SignedURL, error) {
	return store.SignedURL{}, store.Invalid
}

func (s *controlStore) SignPart(_ context.Context, _, id string, num int, _ int64) (store.SignedURL, error) {
	return store.SignedURL{URL: s.url + "/" + id + "/" + strconv.Itoa(num)}, nil
}

func (s *controlStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.parts.Add(1)
	time.Sleep(s.rtt)
	id, n, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	num, err := strconv.Atoi(n)
	if r.Method != "PUT" || err != nil || r.ContentLength < 0 || r.ContentLength > 5<<20 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	b := make([]byte, r.ContentLength)
	if _, err := io.ReadFull(r.Body, b); err != nil || s.PutPart(id, num, b) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.sent.Add(int64(len(b)))
	w.Header().Set("ETag", strconv.Quote(n))
}

func (s *controlStore) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	s.gets.Add(1)
	time.Sleep(s.rtt)
	r, tag, err := s.SimStore.Get(ctx, key, off, n)
	if err == nil && strings.HasSuffix(key, ".blob") {
		r = measured{r, &s.read}
	}
	return r, tag, err
}

func (s *controlStore) Put(ctx context.Context, key string, body io.Reader, n int64, match string) error {
	s.puts.Add(1)
	time.Sleep(s.rtt)
	return s.SimStore.Put(ctx, key, body, n, match)
}

func (s *controlStore) Walk(ctx context.Context, prefix string, visit func(string, time.Time) error) error {
	s.walks.Add(1)
	time.Sleep(s.rtt)
	return s.SimStore.Walk(ctx, prefix, visit)
}

func (s *controlStore) Start(ctx context.Context, key string) (string, error) {
	s.starts.Add(1)
	time.Sleep(s.rtt)
	return s.SimStore.Start(ctx, key)
}

func (s *controlStore) CopyPart(ctx context.Context, key, id string, num int, p store.Part) (string, error) {
	s.copies.Add(1)
	time.Sleep(s.rtt)
	return s.SimStore.CopyPart(ctx, key, id, num, p)
}

func (s *controlStore) Complete(ctx context.Context, key, id string, parts []store.UploadPart) error {
	s.completes.Add(1)
	time.Sleep(s.rtt)
	return s.SimStore.Complete(ctx, key, id, parts)
}

// A scan can overlap remote work. Time it separately from the elapsed sync.
func BenchmarkFirstUploadScan(b *testing.B) {
	local := filepath.Join(b.TempDir(), "input")
	data := bytes.Repeat([]byte("01234567"), 1<<20)
	if err := os.WriteFile(local, data, 0600); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		inv, err := packfs.Prepare(b.Context(), local, "/file", packfs.Options{PartMiB: 5, Verify: true})
		if err != nil || inv.Files != 1 {
			b.Fatalf("unexpected scan result: %v", err)
		}
	}
}

func TestFirstUploadControl(t *testing.T) {
	db := &controlStore{SimStore: store.NewSimStore(1)}
	if v := os.Getenv("PACKFS_TEST_RTT_MS"); v != "" {
		ms, err := strconv.ParseUint(v, 10, 10)
		must(t, err)
		db.rtt = time.Duration(ms) * time.Millisecond
	}
	parts := httptest.NewServer(db)
	defer parts.Close()
	db.url = parts.URL
	s := Server{DB: db, Token: packfs.Token(), Prefix: "control", Cache: tree.NewCache(64 << 20)}
	var calls atomic.Int64
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		s.ServeHTTP(w, r)
	}))
	defer h.Close()
	c, err := packfs.New(h.URL, s.Token, "/profile")
	must(t, err)
	local := filepath.Join(t.TempDir(), "input")
	data := bytes.Repeat([]byte("01234567"), 1<<20)
	for i, op := range []string{"first", "tail"} {
		data[len(data)-1]++
		must(t, os.WriteFile(local, data, 0600))
		calls.Store(0)
		db.read.Store(0)
		db.gets.Store(0)
		db.walks.Store(0)
		start := time.Now()
		plan, err := c.Sync(t.Context(), local, "/file", packfs.Options{PartMiB: 5, Verify: true})
		elapsed := time.Since(start)
		must(t, err)
		row := map[string]any{
			"op": op, "rttMs": db.rtt.Milliseconds(), "uploadUs": elapsed.Microseconds(),
			"calls": calls.Load(), "gets": db.gets.Load(), "puts": db.puts.Swap(0), "walks": db.walks.Load(),
			"starts": db.starts.Swap(0), "completes": db.completes.Swap(0),
			"copies": db.copies.Swap(0), "parts": db.parts.Swap(0),
			"sent": db.sent.Swap(0), "verifiedBytes": db.read.Load(),
		}
		if plan.Sent != int64(8-5*i)<<20 || row["sent"] != plan.Sent || db.ActiveMultiparts() != 0 ||
			row["parts"] != int64(2-i) || row["copies"] != int64(i) || i == 1 && db.walks.Load() != 0 {
			t.Fatalf("unexpected multipart transfer: %v", row)
		}
		var out bytes.Buffer
		must(t, c.Download(t.Context(), "/file", plan.Revision, &out))
		if !bytes.Equal(out.Bytes(), data) {
			t.Fatalf("wrong bytes after %s", op)
		}
		line, err := json.Marshal(row)
		must(t, err)
		t.Logf("CONTROL_RESULT %s", line)
	}
}
