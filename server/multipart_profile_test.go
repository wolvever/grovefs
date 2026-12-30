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
	"net/http/httptrace"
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
	store.TaggedWriter
	complete, head, first, last, reads, commit                   atomic.Int64
	walks, rootGets, lists, plans, parts, open, connects, reused atomic.Int64
	planEnd, commitStart, checks, headTime, walkTime             atomic.Int64
}

func (m *multipartMeter) Walk(ctx context.Context, k string, visit func(string, time.Time) error) error {
	m.walks.Add(1)
	if m.commitStart.Load() != 0 {
		start := time.Now()
		defer func() { m.walkTime.Add(time.Since(start).Nanoseconds()) }()
	}
	return m.Store.Walk(ctx, k, visit)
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
	m.checks.Store(start.UnixNano() - m.commitStart.Load())
	err := m.Multipart.Complete(ctx, key, id, parts)
	m.complete.Add(time.Since(start).Nanoseconds())
	if err == nil {
		m.pending.Delete(key)
	}
	return err
}

func (m *multipartMeter) CompleteCRC32(ctx context.Context, key, id string, parts []store.UploadPart, n int64, sum uint32) (bool, error) {
	start := time.Now()
	m.checks.Store(start.UnixNano() - m.commitStart.Load())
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
	if strings.HasSuffix(k, "/head") {
		m.rootGets.Add(1)
		if m.commitStart.Load() != 0 {
			start := time.Now()
			defer func() { m.headTime.Add(time.Since(start).Nanoseconds()) }()
		}
	}
	if !strings.HasSuffix(k, ".blob") {
		return m.cloudStore.Get(ctx, k, off, n)
	}
	m.reads.Add(1)
	m.first.CompareAndSwap(0, time.Now().UnixNano())
	r, tag, err := m.cloudStore.Get(ctx, k, off, n)
	m.open.Store(time.Now().UnixNano())
	if err != nil {
		return nil, tag, err
	}
	return profileReader{r, m}, tag, nil
}

func cloudMultipartProfile(t *testing.T, s Server, db *cloudStore) {
	m := &multipartMeter{cloudStore: db, TaggedWriter: db.Store.(store.TaggedWriter)}
	s.DB = m
	s.Cache = tree.NewCache(64 << 20)
	s.TrustClientSHA256 = os.Getenv("PACKFS_PROFILE_TRUSTED") == "1"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		if strings.HasSuffix(r.URL.Path, "/revisions") || strings.HasSuffix(r.URL.Path, "/uploads") || strings.HasSuffix(r.URL.Path, "/files") {
			rec := httptest.NewRecorder()
			if strings.HasSuffix(r.URL.Path, "/revisions") {
				m.commitStart.Store(start.UnixNano())
			}
			s.ServeHTTP(rec, r)
			elapsed := time.Since(start).Nanoseconds()
			switch {
			case strings.HasSuffix(r.URL.Path, "/files"):
				m.lists.Add(elapsed)
			case strings.HasSuffix(r.URL.Path, "/uploads"):
				m.plans.Add(elapsed)
				m.planEnd.Store(time.Now().UnixNano())
			default:
				// Only the first commit attempt ends the part transfer.
				m.parts.CompareAndSwap(0, start.UnixNano()-m.planEnd.Load())
				m.commit.Add(elapsed)
			}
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
		m.open.Store(0)
		m.planEnd.Store(0)
		m.commitStart.Store(0)
		m.checks.Store(0)
		m.headTime.Store(0)
		m.walkTime.Store(0)
		m.lists.Store(0)
		m.plans.Store(0)
		m.parts.Store(0)
		m.connects.Store(0)
		m.reused.Store(0)
		m.walks.Store(0)
		m.rootGets.Store(0)
		// Only the SDK's direct part requests leave the loopback server.
		// Neither request URLs nor signed headers belong in benchmark data.
		trace := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
			if info.Conn.RemoteAddr().String() != ts.Listener.Addr().String() {
				m.connects.Add(1)
				if info.Reused {
					m.reused.Add(1)
				}
			}
		}})
		start := time.Now()
		plan, err := c.Sync(trace, local, "/file", packfs.Options{PartMiB: 5, Verify: true})
		total := time.Since(start)
		if err != nil {
			t.Fatalf("sync %s failed (%T)", op, err)
		}
		if m.complete.Load() == 0 || m.commit.Load() == 0 {
			t.Fatal("expected a multipart commit")
		}
		got := db.blobRead.Load()
		end := m.last.Load()
		// Two concurrent PUTs share a wall-clock interval. This also covers
		// the local response and request on either side of that interval.
		if m.planEnd.Load() == 0 || m.parts.Load() <= 0 {
			t.Fatal("missing part transfer interval")
		}
		row := map[string]any{
			"op": op, "trusted": s.TrustClientSHA256,
			"uploadUs": total.Microseconds(), "commitUs": m.commit.Load() / 1000,
			"completeUs": m.complete.Load() / 1000, "headUs": m.head.Load() / 1000,
			"verifyUs": (end - m.first.Load()) / 1000, "gets": m.reads.Load(),
			"verifiedBytes": got, "sent": plan.Sent, "copied": db.copied.Load(),
			"listUs": m.lists.Load() / 1000, "planUs": m.plans.Load() / 1000,
			"partsUs": m.parts.Load() / 1000, "openUs": (m.open.Load() - m.first.Load()) / 1000,
			"partConns": m.connects.Load(), "reused": m.reused.Load(),
			"rootGets": m.rootGets.Load(), "walks": m.walks.Load(),
			"checksUs": m.checks.Load() / 1000, "headGetUs": m.headTime.Load() / 1000, "viewsListUs": m.walkTime.Load() / 1000,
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
