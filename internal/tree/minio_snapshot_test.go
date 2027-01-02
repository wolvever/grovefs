package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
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
	orphan := strings.TrimSuffix(strings.TrimPrefix(keys[loser], prefix), ".zip")
	if _, err := a.Open(ctx, orphan); !errors.Is(err, Missing) {
		t.Fatal("unpublished revision", err)
	}
	if _, err := b.VerifySnapshot(ctx, orphan, ""); !errors.Is(err, Missing) {
		t.Fatal("accepted uncommitted ZIP", err)
	}
	readZIP(keys[loser], values[loser])
	checked, err := a.VerifySnapshot(ctx, rev[winner].ID, "")
	ok(t, err)
	if checked.Key != keys[winner] || checked.SHA256 != api.Hash(readZIP(checked.Key, values[winner])) {
		t.Fatal("wrong winning receipt")
	}
	retry, err := b.WriteContent(ctx, "/main", first.ID, values[winner], false, strings.NewReader(values[winner]))
	ok(t, err)
	if retry.ID != rev[winner].ID {
		t.Fatal("duplicate publication")
	}

	// An external writer replaces the historical ZIP with the same length.
	damaged := bytes.Clone(before)
	damaged[len(damaged)-1] ^= 1
	_, tag, err := store.Read(ctx, db, key)
	ok(t, err)
	ok(t, store.Save(ctx, db, key, damaged, tag))
	if _, err := b.VerifySnapshot(ctx, first.ID, ""); !errors.Is(err, errMetadata) {
		t.Fatal("missed same-size damage", err)
	}
	if _, err := b.ExportSnapshot(ctx, first.ID, ""); !errors.Is(err, Conflict) {
		t.Fatal("accepted damaged release", err)
	}
	got, _, err := store.Read(ctx, db, key)
	ok(t, err)
	if !bytes.Equal(got, damaged) {
		t.Fatal("overwrote damaged release")
	}
	ok(t, db.Delete(ctx, key))
	if _, err := b.VerifySnapshot(ctx, first.ID, ""); !errors.Is(err, Missing) {
		t.Fatal("missed external deletion", err)
	}
	restored, err := b.ExportSnapshot(ctx, first.ID, "")
	ok(t, err)
	if restored != (SnapshotResult{Revision: first.ID, Key: key, SourceURL: "https://example.invalid/" + key, SHA256: api.Hash(before)}) {
		t.Fatal("wrong historical export", restored)
	}
	checked, err = a.VerifySnapshot(ctx, first.ID, "")
	ok(t, err)
	if checked != restored {
		t.Fatal("wrong historical receipt")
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
	// Age objects past both GC scans with the public ZIP absent.
	ok(t, db.Delete(ctx, results[winner].Key))
	now := time.Now().Add(48 * time.Hour)
	for _, tr := range roots {
		for _, at := range []time.Time{now, now.Add(25 * time.Hour)} {
			_, err := tr.Collect(ctx, at)
			ok(t, err)
		}
	}
	if _, err := roots[loser].ExportSnapshot(ctx, ids[loser], "v7"); !errors.Is(err, Conflict) {
		t.Fatal("reassigned missing release after GC", err)
	}
	if _, _, err := store.Read(ctx, db, results[winner].Key); !errors.Is(err, Missing) {
		t.Fatal("conflicting writer recreated the ZIP", err)
	}
	restored, err := roots[winner].ExportSnapshot(ctx, ids[winner], "v7")
	ok(t, err)
	checked, err := roots[winner].VerifySnapshot(ctx, ids[winner], "v7")
	ok(t, err)
	if restored != results[winner] || checked != restored {
		t.Fatal("changed shared release")
	}
}

func TestMinIOSnapshotLarge(t *testing.T) {
	if os.Getenv("PACKFS_BENCH") != "1" {
		t.Skip("set PACKFS_BENCH=1 for a ZIP larger than the input pack limit")
	}
	db := localMinIO(t)
	large := os.Getenv("PACKFS_TEST_LARGE_ZIP") == "1"
	if large {
		// One local request streams up to 1 GiB from the verified spool.
		db.Client.Options().HTTPClient.(*http.Client).Timeout = 5 * time.Minute
	}
	peer := otherMinIOClient(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 9*time.Minute)
	defer cancel()
	target, err := NewSnapshotTarget(projectZIP, "packfs/v1", "local", "", false)
	ok(t, err)
	tr := Tree{Root: "packfs/v1/large", DB: db, SourceDB: db, Snapshot: target}
	payload := strings.Repeat("12345678", 1<<17)
	seed, err := tr.WriteContent(ctx, "/", "0", "seed", true, bytes.NewReader(storedSource(t, payload)))
	ok(t, err)
	names := map[string]bool{"main": true}
	var req api.RevisionRequest
	copies := api.PackLimit / len(payload)
	if large {
		copies = snapshotLimit/len(payload) - 2 // Leave room for ZIP headers.
	}
	for i := range copies {
		name := fmt.Sprintf("copy%d", i)
		names[name] = true
		req.Operations = append(req.Operations, api.RevisionOperation{Op: "copy", Path: "/" + name, From: &api.RevisionSource{Path: "/main"}})
	}
	rev, err := tr.Publish(ctx, seed.ID, "copies", req)
	ok(t, err)
	release, err := tr.ExportSnapshot(ctx, rev.ID, "large")
	ok(t, err)

	tr.DB, tr.SourceDB = peer, peer
	again, err := tr.ExportSnapshot(ctx, rev.ID, "large")
	ok(t, err)
	if again != release {
		t.Fatal("changed receipt on large retry")
	}

	// Read through a separate S3 client. Keep both sides bounded in memory.
	r, _, err := peer.Get(ctx, release.Key, 0, -1)
	ok(t, err)
	f, err := os.CreateTemp(t.TempDir(), "download-*")
	ok(t, err)
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), r)
	ok(t, finishRead(r, err))
	if n <= api.PackLimit || n > snapshotLimit || large && n <= snapshotLimit-(1<<20) || hex.EncodeToString(h.Sum(nil)) != release.SHA256 {
		t.Fatal("wrong streamed ZIP size or digest", n)
	}
	z, err := zip.NewReader(f, n)
	ok(t, err)
	for _, member := range z.File {
		if !names[member.Name] || member.UncompressedSize64 != uint64(len(payload)) {
			t.Fatal("unexpected member", member.Name)
		}
		delete(names, member.Name)
		stream, err := member.Open()
		ok(t, err)
		raw, err := io.ReadAll(io.LimitReader(stream, int64(len(payload))+1))
		ok(t, finishRead(stream, err))
		if string(raw) != payload {
			t.Fatal("damaged member", member.Name)
		}
	}
	if len(names) != 0 {
		t.Fatal("missing members", names)
	}
	t.Logf("verified %d members and %d streamed ZIP bytes", len(z.File), n)
}
