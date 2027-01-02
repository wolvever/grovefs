package tree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func seedReleaseClaims(t *testing.T, db store.Store, count int) (Tree, releaseManifest) {
	t.Helper()
	root := api.Hash([]byte("/app"))
	m := releaseManifest{1, "private", root, "", make(map[string]releaseRecord)}
	for i := range count {
		name := strconv.Itoa(i)
		id := api.Hash([]byte("projects/" + name + ".zip"))
		key := m.Prefix + "/releases/" + id
		claim := releaseRecord{1, root, api.Hash([]byte(name))[:32], api.Hash([]byte("zip" + name))}
		ok(t, store.Save(t.Context(), db, key, checkedRecord(key, JSON(claim)), ""))
		m.Claims[id] = claim
	}
	return Tree{Root: m.Prefix + "/" + root, DB: db}, m
}

type delayedClaimStore struct {
	store.Store
	store.Direct
	active, peak, reads atomic.Int32
	ready               chan struct{}
}

func (s *delayedClaimStore) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	now := s.active.Add(1)
	defer s.active.Add(-1)
	for old := s.peak.Load(); old < now && !s.peak.CompareAndSwap(old, now); old = s.peak.Load() {
	}
	// After 24 successes, stall one request and fail another only when a
	// third has succeeded. The first one must be canceled before return.
	switch s.reads.Add(1) {
	case 25:
		<-ctx.Done()
		return nil, "", ctx.Err()
	case 26:
		select {
		case <-s.ready:
			return nil, "", store.ErrSimInjected
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	case 27:
		defer close(s.ready)
	}
	return s.Store.Get(ctx, key, off, n)
}

func TestParallelReleaseBackupFailure(t *testing.T) {
	db := store.NewSimStore(53)
	tr, m := seedReleaseClaims(t, db, 37)
	s := &delayedClaimStore{Store: db, ready: make(chan struct{})}
	tr.DB = s
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var buf bytes.Buffer
	puts := db.Puts
	err := tr.BackupReleases(ctx, &buf, nil)
	if !errors.Is(err, store.ErrSimInjected) || s.active.Load() != 0 || s.peak.Load() < 2 || s.peak.Load() > 6 ||
		buf.Len() != 0 || db.Puts != puts {
		t.Fatal("incomplete backup or pending reads", err, s.active.Load(), s.peak.Load(), buf.Len())
	}
	// Retry with a partial final batch.
	before := db.Gets
	ok(t, tr.BackupReleases(t.Context(), &buf, nil))
	got, _, err := m.read(t.Context(), bytes.NewReader(buf.Bytes()), int64(buf.Len()), "")
	ok(t, err)
	if !maps.Equal(m.Claims, got) || db.Gets-before != int64(len(got)) {
		t.Fatal("retry omitted or reread claims")
	}
}

type claimMeter struct {
	*releaseMeter
	active, peak atomic.Int32
}

func (m *claimMeter) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	now := m.active.Add(1)
	defer m.active.Add(-1)
	for old := m.peak.Load(); old < now && !m.peak.CompareAndSwap(old, now); old = m.peak.Load() {
	}
	return m.releaseMeter.Get(ctx, key, off, n)
}

func TestMinIOReleaseBackupCost(t *testing.T) {
	db := localMinIO(t)
	tr, want := seedReleaseClaims(t, db, 120)
	m := &claimMeter{releaseMeter: &releaseMeter{S3: db}}
	tr.DB = m
	var buf bytes.Buffer
	hash := api.Hash(want.encode())
	start := time.Now()
	ok(t, tr.BackupReleases(t.Context(), &buf, nil))
	if m.get.Load() != int64(len(want.Claims)) || m.list.Load() != 1 || m.put.Load() != 0 {
		t.Fatal("unexpected inventory reads or writes")
	}
	m.report(t, "release-backup", 0, len(want.Claims), hash, start)
	t.Logf("PEAK %d", m.peak.Load())
	got, _, err := want.read(t.Context(), bytes.NewReader(buf.Bytes()), int64(buf.Len()), "")
	ok(t, err)
	if !maps.Equal(want.Claims, got) {
		t.Fatal("backup changed the claims")
	}
}
