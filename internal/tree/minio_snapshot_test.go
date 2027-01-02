package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// Hold the successful external PUT response until both writers have
// materialized their ZIP. Neither can publish the head before release.
type heldSnapshot struct {
	store.Store
	ready   chan<- string
	release <-chan struct{}
}

func (s heldSnapshot) Put(ctx context.Context, key string, r io.Reader, n int64, match string) error {
	if err := s.Store.Put(ctx, key, r, n, match); err != nil {
		return err
	}
	s.ready <- key
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestMinIOSnapshot(t *testing.T) {
	db := localMinIO(t)
	peer := otherMinIOClient(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	const prefix = "source_code/projects/"
	target, err := NewSnapshotTarget(prefix+"{version_id}.zip", "packfs/v1", "local", "https://example.invalid", true)
	ok(t, err)
	node := func(s store.Store) Tree {
		return Tree{Root: "packfs/v1/app", DB: s, SourceDB: s, Snapshot: target, Cache: NewCache(1 << 20), Keep: 8}
	}
	readZIP := func(key, want string) []byte {
		t.Helper()
		raw, _, err := store.Read(ctx, peer, key)
		ok(t, err)
		z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		ok(t, err)
		if len(z.File) != 1 || z.File[0].Name != "main" {
			t.Fatal("wrong ZIP members", key)
		}
		f, err := z.File[0].Open()
		ok(t, err)
		body, err := io.ReadAll(f)
		ok(t, f.Close())
		ok(t, err)
		if string(body) != want {
			t.Fatal("wrong ZIP data", key)
		}
		return raw
	}
	a, b := node(db), node(peer)
	first, err := a.WriteContent(ctx, "/main", "0", "seed", false, strings.NewReader("base"))
	ok(t, err)
	key := prefix + first.ID + ".zip"
	before := readZIP(key, "base")

	var wg sync.WaitGroup
	var rev [2]api.Revision
	var errs [2]error
	var keys [2]string
	ready := [2]chan string{make(chan string, 1), make(chan string, 1)}
	release := make(chan struct{})
	finish := sync.OnceFunc(func() { close(release); wg.Wait() })
	defer finish()
	values := [2]string{"left", "right"}
	for i, writer := range [2]Tree{a, b} {
		wg.Go(func() {
			defer close(ready[i])
			writer.SourceDB = heldSnapshot{writer.SourceDB, ready[i], release}
			rev[i], errs[i] = writer.WriteContent(ctx, "/main", first.ID, values[i], false, strings.NewReader(values[i]))
		})
	}
	for i := range ready {
		keys[i] = <-ready[i]
		if keys[i] == "" {
			t.Fatalf("writer %d returned before ZIP upload: %v", i, errs[i])
		}
		readZIP(keys[i], values[i])
	}
	x, err := b.Open(ctx, "")
	ok(t, err)
	if x.ID != first.ID {
		t.Fatal("head advanced before snapshot confirmation")
	}
	verifyDiskFile(t, x, "/main", []byte("base"))
	finish()

	winner := 0
	if errs[0] != nil {
		winner = 1
	}
	loser := 1 - winner
	ok(t, errs[winner])
	if !errors.Is(errs[loser], Conflict) || rev[winner].Parent != first.ID || keys[winner] != prefix+rev[winner].ID+".zip" {
		t.Fatal("wrong publication outcome", rev, errs)
	}
	// The loser may already have external readers. Keep its object, but
	// never treat it as a receipt or expose it in the retained history.
	readZIP(keys[loser], values[loser])
	orphan := strings.TrimSuffix(strings.TrimPrefix(keys[loser], prefix), ".zip")
	if _, err := a.Open(ctx, orphan); !errors.Is(err, Missing) {
		t.Fatal("unpublished revision", err)
	}
	retry, err := b.WriteContent(ctx, "/main", first.ID, values[winner], false, strings.NewReader(values[winner]))
	ok(t, err)
	if retry.ID != rev[winner].ID {
		t.Fatal("duplicate publication")
	}

	ok(t, db.Delete(ctx, key))
	restored, err := b.ExportSnapshot(ctx, first.ID, "")
	ok(t, err)
	if restored != (SnapshotResult{Revision: first.ID, Key: key, SourceURL: "https://example.invalid/" + key, SHA256: api.Hash(before)}) {
		t.Fatal("wrong historical export", restored)
	}
	again, err := a.ExportSnapshot(ctx, first.ID, first.ID)
	ok(t, err)
	if again != restored {
		t.Fatal("different result on retry")
	}
	if _, err := b.ExportSnapshot(ctx, retry.ID, first.ID); !errors.Is(err, Conflict) {
		t.Fatal("allowed replacement of a release", err)
	}
	if !bytes.Equal(before, readZIP(key, "base")) {
		t.Fatal("changed historical ZIP")
	}
	h, err := b.History(ctx)
	ok(t, err)
	if len(h) != 2 || h[0].ID != retry.ID || h[1].ID != first.ID {
		t.Fatal("wrong retained history", h)
	}
	ok(t, a.CheckContent(ctx))
}

// Business version IDs in a flat shared directory must be globally unique.
// Independent releases can race, but cannot replace each other's bytes.
func TestMinIOSharedReleaseKey(t *testing.T) {
	db := localMinIO(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	target, err := NewSnapshotTarget(projectZIP, "packfs/v1", "local", "", false)
	ok(t, err)
	var wg sync.WaitGroup
	var ids [2]string
	var results [2]SnapshotResult
	var errs [2]error
	var roots [2]Tree
	ready := make(chan struct{})
	for i, client := range []store.Store{db, otherMinIOClient(t, db)} {
		name := []string{"left", "right"}[i]
		roots[i] = Tree{Root: "packfs/v1/" + name, DB: client, SourceDB: client, Snapshot: target}
		r, err := roots[i].WriteContent(ctx, "/main", "0", "same-token", false, strings.NewReader(name))
		ok(t, err)
		ids[i] = r.ID
	}
	for i := range roots {
		wg.Go(func() {
			<-ready
			results[i], errs[i] = roots[i].ExportSnapshot(ctx, ids[i], "v7")
		})
	}
	close(ready)
	wg.Wait()
	winner := 0
	if errs[0] != nil {
		winner = 1
	}
	loser := 1 - winner
	ok(t, errs[winner])
	if !errors.Is(errs[loser], Conflict) {
		t.Fatal("expected a release conflict", errs)
	}
	if _, err := roots[loser].ExportSnapshot(ctx, ids[winner], "v8"); !errors.Is(err, Missing) {
		t.Fatal("cross-root revision", err)
	}
	raw, _, err := store.Read(ctx, db, "source_code/projects/v7.zip")
	ok(t, err)
	if api.Hash(raw) != results[winner].SHA256 {
		t.Fatal("wrong winning ZIP")
	}
	for i, tr := range roots {
		x, err := tr.Open(ctx, "")
		ok(t, err)
		var buf bytes.Buffer
		ok(t, x.WriteSnapshot(&buf))
		if x.ID != ids[i] || bytes.Equal(buf.Bytes(), raw) != (i == winner) {
			t.Fatal("changed root or wrong content", i)
		}
	}
}
