package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

// The SDK talks to a loopback server. Only the provider sees the signed PUTs.
// Count blob reads before the separate download that checks the result.
type multipartMeter struct {
	*cloudStore
	complete, head, first, last, reads, commit atomic.Int64
}

func (m *multipartMeter) Start(ctx context.Context, key string) (string, error) {
	id, err := m.Multipart.Start(ctx, key)
	if err == nil {
		m.pending.Store(key, id)
	}
	return id, err
}

func (m *multipartMeter) Complete(ctx context.Context, key, id string, parts []store.UploadPart) error {
	start := time.Now()
	err := m.Multipart.Complete(ctx, key, id, parts)
	m.complete.Add(time.Since(start).Nanoseconds())
	if err == nil {
		m.pending.Delete(key)
	}
	return err
}

func (m *multipartMeter) CompleteCRC32(ctx context.Context, key, id string, parts []store.UploadPart, n int64, sum uint32) (bool, error) {
	start := time.Now()
	verified, err := m.cloudStore.CompleteCRC32(ctx, key, id, parts, n, sum)
	m.complete.Add(time.Since(start).Nanoseconds())
	return verified, err
}

func (m *multipartMeter) CheckCRC32(ctx context.Context, key string, n int64, sum uint32) (bool, error) {
	start := time.Now()
	ok, err := m.CheckedMultipart.CheckCRC32(ctx, key, n, sum)
	m.head.Add(time.Since(start).Nanoseconds())
	return ok, err
}

type profileReader struct {
	io.ReadCloser
	meter *multipartMeter
}

func (r profileReader) Close() error {
	err := r.ReadCloser.Close()
	r.meter.last.Store(time.Now().UnixNano())
	return err
}
func (m *multipartMeter) Get(ctx context.Context, k string, off, n int64) (io.ReadCloser, string, error) {
	if !strings.HasSuffix(k, ".blob") {
		return m.cloudStore.Get(ctx, k, off, n)
	}
	m.reads.Add(1)
	m.first.CompareAndSwap(0, time.Now().UnixNano())
	r, tag, err := m.cloudStore.Get(ctx, k, off, n)
	if err != nil {
		return nil, tag, err
	}
	return profileReader{r, m}, tag, nil
}

func cloudMultipartProfile(t *testing.T, s Server, db *cloudStore) {
	m := &multipartMeter{cloudStore: db}
	s.DB = m
	s.Cache = tree.NewCache(64 << 20)
	s.TrustClientSHA256 = os.Getenv("PACKFS_PROFILE_TRUSTED") == "1"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/revisions") {
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, r)
			m.commit.Store(time.Since(start).Nanoseconds())
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		s.ServeHTTP(w, r)
	}))
	defer ts.Close()
	c, err := packfs.New(ts.URL, s.Token, "/profile")
	must(t, err)
	ctx := t.Context()
	data := make([]byte, 8<<20)
	for i := 0; i < len(data); i += 32 {
		sum := sha256.Sum256([]byte(fmt.Sprint(i)))
		copy(data[i:], sum[:])
	}
	dir := t.TempDir()
	local := filepath.Join(dir, "input")
	for _, op := range []string{"first", "tail"} {
		data[len(data)-1]++
		must(t, os.WriteFile(local, data, 0600))
		db.blobRead.Store(0)
		db.copied.Store(0)
		m.complete.Store(0)
		m.head.Store(0)
		m.first.Store(0)
		m.last.Store(0)
		m.reads.Store(0)
		m.commit.Store(0)
		start := time.Now()
		plan, err := c.Sync(ctx, local, "/file", packfs.Options{PartMiB: 5, Verify: true})
		total := time.Since(start)
		if err != nil {
			t.Fatalf("sync %s failed (%T)", op, err)
		}
		if m.complete.Load() == 0 || m.commit.Load() == 0 {
			t.Fatal("expected a multipart commit")
		}
		got := db.blobRead.Load()
		end := m.last.Load()
		row := map[string]any{
			"op": op, "trusted": s.TrustClientSHA256,
			"uploadUs": total.Microseconds(), "commitUs": m.commit.Load() / 1000,
			"completeUs": m.complete.Load() / 1000, "headUs": m.head.Load() / 1000,
			"verifyUs": (end - m.first.Load()) / 1000, "gets": m.reads.Load(),
			"verifiedBytes": got, "sent": plan.Sent, "copied": db.copied.Load(),
		}
		var out bytes.Buffer
		if err := c.Download(ctx, "/file", plan.Revision, &out); err != nil || !bytes.Equal(data, out.Bytes()) {
			t.Fatalf("download mismatch (%T)", err)
		}
		info, err := c.Stat(ctx, "/file", plan.Revision)
		if err != nil || info.Digest != packfs.Hash(data) {
			t.Fatalf("digest mismatch (%T)", err)
		}
		if (info.Verification == "crc32") != (got == 0) || !s.TrustClientSHA256 && got == 0 {
			t.Fatal("verification metadata and payload reads disagree")
		}
		row["verification"] = info.Verification
		line, _ := json.Marshal(row)
		t.Logf("MP_RESULT %s", line)
	}
}
