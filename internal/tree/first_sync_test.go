package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestDiskContentFailureDoesNotPublish(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	tr := Tree{Root: "root", DB: store.Disk(dir)}
	for _, fresh := range []bool{true, false} {
		x, err := tr.Open(ctx, "")
		ok(t, err)
		_, err = x.commitWith("failed", "hash", func(context.Context) error {
			return io.ErrShortWrite
		})
		if !errors.Is(err, io.ErrShortWrite) {
			t.Fatal(err)
		}
		ok(t, filepath.WalkDir(dir, func(p string, ent os.DirEntry, err error) error {
			if err == nil && !ent.IsDir() && (strings.HasPrefix(ent.Name(), ".write-") ||
				fresh && filepath.Base(filepath.Dir(p)) == "views") {
				t.Errorf("unexpected file after failure: %s", p)
			}
			return err
		}))
		current, err := tr.Open(ctx, "")
		ok(t, err)
		if current.ID != x.ID || fresh && (!revisionID(current.Head.Epoch) || len(current.Head.History) != 0) {
			t.Fatal("failed commit changed the revision")
		}
		if fresh {
			_, err = tr.WriteContent(ctx, "/a", "0", "retry", false, strings.NewReader("ok"))
			ok(t, err)
		}
	}
	ok(t, tr.Check(ctx))
}

type firstSyncStore struct {
	*store.SimStore
	store.Direct
	started  chan struct{}
	walks    int
	stall    bool
	hideOnce bool
}

func (d *firstSyncStore) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if strings.HasSuffix(key, "/head") {
		// Begin must establish a reservation before Finish reads the head.
		select {
		case <-d.started:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
		if d.hideOnce {
			d.hideOnce = false
			return nil, "", store.Missing
		}
	}
	return d.SimStore.Get(ctx, key, off, n)
}

func (d *firstSyncStore) Walk(ctx context.Context, prefix string, visit func(string, time.Time) error) error {
	d.walks++
	if d.walks == 1 {
		close(d.started)
	}
	if d.stall {
		<-ctx.Done()
		return ctx.Err()
	}
	return d.SimStore.Walk(ctx, prefix, visit)
}

func TestFirstSyncRootReservation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := &firstSyncStore{SimStore: store.NewSimStore(45), started: make(chan struct{})}
	tr := &Tree{DB: db, Root: "app", Keep: 4}
	begin := func(path, base string) string {
		ticket, err := tr.Begin(ctx, api.Upload{Operation: api.Operation{Path: path, Base: base}, Dirs: []string{path}})
		ok(t, err)
		return ticket.ID
	}
	id := begin("/a", "0")
	first, err := tr.Finish(ctx, id)
	ok(t, err)
	db.stall = true
	replay, err := tr.Finish(ctx, id)
	ok(t, err)
	if replay.ID != first.ID || db.walks != 1 {
		t.Fatal("a retry repeated the initial LIST")
	}
	db.stall = false
	_, err = tr.Finish(ctx, begin("/b", first.ID))
	ok(t, err)
	if db.walks != 1 {
		t.Fatal("an ordinary edit listed the root")
	}

	// A writer publishing during the first GET must cause a conflict.
	db.hideOnce = true
	if _, err = tr.Finish(ctx, id); !errors.Is(err, Conflict) {
		t.Fatalf("concurrent writer: %v", err)
	}
	ok(t, db.Delete(ctx, tr.Key("head")))
	if _, err = tr.Finish(ctx, id); !errors.Is(err, errMissingHead) {
		t.Fatalf("lost head: %v", err)
	}
}

type firstZIPStore struct {
	*mockMultipart
	read chan struct{}
	once sync.Once
}

func (d *firstZIPStore) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if strings.HasSuffix(key, "/head") {
		select {
		case <-d.read:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	if strings.HasSuffix(key, "/0") {
		d.once.Do(func() { close(d.read) })
	}
	return d.Disk.Get(ctx, key, off, n)
}

func TestFirstZIPRead(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	d := &firstZIPStore{mockMultipart: &mockMultipart{Disk: store.Disk(t.TempDir())}, read: make(chan struct{})}
	tr := Tree{Root: "root", DB: d}
	var data bytes.Buffer
	w := zip.NewWriter(&data)
	file, err := w.Create("a")
	ok(t, err)
	_, err = io.WriteString(file, "contents")
	ok(t, err)
	ok(t, w.Close())
	req := api.Upload{Operation: api.Operation{Path: "/", Base: "0"}, FileCount: 1,
		Parts: []api.Part{{Kind: "zip", Size: int64(data.Len()), Digest: api.Hash(data.Bytes())}}}
	plan, err := tr.Begin(ctx, req)
	ok(t, err)
	if _, err = tr.Finish(ctx, plan.ID); !errors.Is(err, store.Missing) {
		t.Fatalf("missing pack: %v", err)
	}
	key := tr.Key(partKey(plan.ID, 0))
	ok(t, store.Save(ctx, d.Disk, key, data.Bytes(), ""))
	first, err := tr.Finish(ctx, plan.ID)
	ok(t, err)
	// Simulate a storage failure on the speculative read of a duplicate.
	ok(t, d.Disk.Delete(ctx, key))
	replay, err := tr.Finish(ctx, plan.ID)
	ok(t, err)
	if first.ID != replay.ID {
		t.Fatal("retry published a second revision")
	}
}

// Both paths use the same client and connection pool. This read-only probe
// isolates the commit check from the much larger part PUT and payload GET.
func TestCloudFirstHead(t *testing.T) {
	if os.Getenv("PACKFS_TEST_FIRST_HEAD") != "1" {
		t.Skip("opt in to read-only cloud timing")
	}
	get := os.Getenv
	bucket, key, secret := get("PACKFS_BUCKET"), get("PACKFS_ACCESS_KEY"), get("PACKFS_SECRET_KEY")
	var db store.Store
	switch get("PACKFS_TEST_STORE") {
	case "s3":
		db = store.NewS3(bucket, get("PACKFS_REGION"), "", key, secret)
	case "bos":
		b, err := store.NewBOS(bucket, get("PACKFS_ENDPOINT"), key, secret)
		if err != nil {
			t.Fatal("BOS configuration")
		}
		db = b
	default:
		t.Fatal("specify s3 or bos")
	}
	group := get("PACKFS_TEST_GROUP")
	if !api.ValidID(group) {
		t.Fatal("expected a 32-digit hex test group")
	}
	tr := &Tree{DB: db, Root: "packfs-tests/" + group + "/" + ID()}
	measure := func(parallel bool) int64 {
		base := ""
		if parallel {
			base = "0"
		}
		start := time.Now()
		tx, err := tr.loadHead(t.Context(), base, "")
		if err != nil || tx.tag != "" || len(tx.Head.History) != 0 {
			t.Fatalf("empty root check failed (%T)", err)
		}
		return time.Since(start).Microseconds()
	}
	for i := 0; i <= 12; i++ {
		first, second := measure(i%2 == 1), measure(i%2 == 0)
		if i%2 == 1 {
			first, second = second, first
		}
		t.Logf("HEAD_RESULT pair=%d serialUs=%d parallelUs=%d", i, first, second)
	}
}

type editViewStore struct {
	*mockMultipart
	started chan struct{}
	once    sync.Once
}

func (d *editViewStore) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if strings.Contains(key, "/views/") {
		d.once.Do(func() { close(d.started) })
	}
	if strings.HasSuffix(key, "/head") {
		select {
		case <-d.started:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	return d.Disk.Get(ctx, key, off, n)
}

func TestCloudEditReadsHeadWithBaseView(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	d := store.Disk(t.TempDir())
	tr := Tree{Root: "root", DB: d}
	first, err := tr.WriteContent(ctx, "/a", "0", "first", false, strings.NewReader("original"))
	ok(t, err)
	tr.DB = &editViewStore{mockMultipart: &mockMultipart{Disk: d}, started: make(chan struct{})}
	edit, err := tr.WriteContent(ctx, "/a", first.ID, "edit", false, strings.NewReader("edited"))
	ok(t, err)
	if edit.Parent != first.ID {
		t.Fatal("wrong parent")
	}
	ok(t, d.Delete(ctx, tr.Key("views/"+first.ID)))
	// A missing speculative view cannot hide an existing receipt or
	// make a stale edit replace the current head.
	replay, err := tr.WriteContent(ctx, "/a", first.ID, "edit", false, strings.NewReader("edited"))
	ok(t, err)
	if replay.ID != edit.ID {
		t.Fatal("duplicate publication")
	}
	if _, err = tr.WriteContent(ctx, "/a", ID(), "stale", false, strings.NewReader("stale")); !errors.Is(err, Conflict) {
		t.Fatalf("stale write: %v", err)
	}
	x, err := tr.Open(ctx, "")
	ok(t, err)
	if x.ID != edit.ID {
		t.Fatal("stale write changed the head")
	}
}

// A second transaction can reach commit after a different process has won.
// It must resolve the old generation before writing immutable dependencies.
func TestStaleDiskCommitSkipsDependencies(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	tr := Tree{Root: "root", DB: store.Disk(dir)}
	first, err := tr.WriteContent(ctx, "/a", "0", "seed", false, strings.NewReader("a"))
	ok(t, err)
	stale, err := tr.Open(ctx, "")
	ok(t, err)
	ok(t, stale.Erase("/a"))
	winner, err := tr.WriteContent(ctx, "/b", first.ID, "winner", false, strings.NewReader("b"))
	ok(t, err)
	wrote := false
	_, err = stale.commitWith("stale", "hash", func(context.Context) error { wrote = true; return nil })
	if !errors.Is(err, Conflict) || wrote {
		t.Fatalf("stale commit wrote content=%t: %v", wrote, err)
	}
	views, err := os.ReadDir(filepath.Join(dir, "root/views"))
	ok(t, err)
	if len(views) != 2 {
		t.Fatalf("unexpected views: %d", len(views))
	}
	x, err := tr.Open(ctx, "")
	ok(t, err)
	if x.ID != winner.ID {
		t.Fatal("winner changed")
	}
	ok(t, tr.CheckContent(ctx))
}

func TestDiskEditIsolation(t *testing.T) {
	d := store.Disk(t.TempDir())
	x := &Tx{Tree: &Tree{Root: "a", DB: d}, ctx: t.Context(), tag: "base"}
	edit, release, err := x.waitEdit()
	ok(t, err)
	// A different store, root or head condition never waits on this owner.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	for _, other := range []editKey{{store.Disk(t.TempDir()), "a", "base"}, {d, "b", "base"}, {d, "a", "next"}} {
		y := &Tx{Tree: &Tree{Root: other.root, DB: other.db}, ctx: ctx, tag: other.tag}
		_, done, err := y.waitEdit()
		ok(t, err)
		done()
	}
	edit.publish()
	release()
	if _, ok := activeEdits.Load(editKey{d, "a", "base"}); ok {
		t.Fatal("leaked completed writer")
	}
}
