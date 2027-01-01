package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestSourceZIP(t *testing.T) {
	ctx := t.Context()
	db, src := store.Disk(t.TempDir()), store.Disk(t.TempDir())
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, name := range []string{"a.txt", "b.txt"} {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(w, name)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	key := "legacy/release.zip"
	raw := buf.Bytes()
	sum := api.Hash(raw)
	if err := store.Save(ctx, src, key, raw, ""); err != nil {
		t.Fatal(err)
	}
	tr := Tree{Root: "test/root", DB: db, Keep: 5, Cache: NewCache(1 << 20), SourceDB: src}
	if _, err := tr.LinkZIP(ctx, "0", sum); err == nil {
		t.Fatal("linked on disabled root")
	}
	wrong := api.Hash([]byte("wrong"))
	tr.SourceZIPs = map[string]string{sum: key, wrong: key}
	if _, err := tr.LinkZIP(ctx, "0", wrong); err == nil {
		t.Fatal("accepted wrong digest")
	}
	rev, err := tr.LinkZIP(ctx, "0", sum)
	if err != nil {
		t.Fatal(err)
	}
	disabled := tr
	disabled.SourceZIPs = nil
	if _, err := disabled.Open(ctx, ""); !IsMetadataError(err) {
		t.Fatal("unconfigured server accepted linked root", err)
	}
	if _, err := disabled.WriteContent(ctx, "/bad", rev.ID, "replace", false, bytes.NewReader(raw)); !IsMetadataError(err) {
		t.Fatal("unconfigured server edited linked root", err)
	}
	retry, err := tr.LinkZIP(ctx, "0", sum)
	if err != nil || retry.ID != rev.ID {
		t.Fatal("retry", err)
	}
	if err = db.Walk(ctx, tr.Key("uploads/"), func(string, time.Time) error { t.Fatal("source payload copied"); return nil }); err != nil {
		t.Fatal(err)
	}
	x, err := tr.Open(ctx, rev.ID)
	if err != nil {
		t.Fatal(err)
	}
	v, err := x.Lookup("/a.txt")
	var b bytes.Buffer
	if err != nil || x.File(&b, v) != nil || b.String() != "a.txt" {
		t.Fatal("read", err)
	}
	if _, err = tr.WriteContent(ctx, "/b.txt", rev.ID, "edit", false, bytes.NewBufferString("new")); err != nil {
		t.Fatal(err)
	}
	if err = tr.CheckContent(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = tr.Collect(ctx, time.Now().Add(7*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err = tr.Collect(ctx, time.Now().Add(9*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err = tr.CheckContent(ctx); err != nil {
		t.Fatal(err)
	}
	if err = src.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if err = tr.Check(ctx); err == nil {
		t.Fatal("missing source ignored")
	}
	if err = store.Save(ctx, src, key, bytes.Repeat([]byte{42}, len(raw)), ""); err != nil {
		t.Fatal(err)
	}
	if err = tr.CheckContent(ctx); err == nil {
		t.Fatal("accepted changed source")
	}
	tr.Cache = nil
	x, err = tr.Open(ctx, rev.ID)
	if err != nil {
		t.Fatal(err)
	}
	b.Reset()
	if x.File(&b, v) == nil || b.Len() != 0 {
		t.Fatal("served unverified content")
	}
}

type sourceCounter struct {
	store.Store
	full, probe int
	offset      int64
}

func (c *sourceCounter) Get(ctx context.Context, key string, start, n int64) (io.ReadCloser, string, error) {
	if n < 0 && start == 0 {
		c.full++
	} else {
		c.probe++
		c.offset = start
	}
	return c.Store.Get(ctx, key, start, n)
}

func TestSourceZIPWindows(t *testing.T) {
	ctx := t.Context()
	src := &sourceCounter{Store: store.Disk(t.TempDir())}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	chunk := make([]byte, 1<<20)
	for i := 0; i < 17; i++ {
		w, err := z.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("%02d", i), Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	sum := api.Hash(buf.Bytes())
	if err := store.Save(ctx, src, "archive.zip", buf.Bytes(), ""); err != nil {
		t.Fatal(err)
	}
	tr := Tree{Root: "test/root", DB: store.Disk(t.TempDir()), Keep: 2, Cache: NewCache(1 << 20), SourceDB: src, SourceZIPs: map[string]string{sum: "archive.zip"}}
	rev, err := tr.LinkZIP(ctx, "0", sum)
	if err != nil {
		t.Fatal(err)
	}
	if err = tr.CheckContent(ctx); err != nil {
		t.Fatal(err)
	}
	if src.full != 2 || src.probe != 1 || src.offset != int64(buf.Len()-1) {
		t.Fatal("link and check GETs", src.full, src.probe)
	}
	x, err := tr.Open(ctx, rev.ID)
	if err != nil {
		t.Fatal(err)
	}
	write, _, err := x.PrepareDirectory("/", false)
	if err != nil {
		t.Fatal(err)
	}
	if err = write(io.Discard); err != nil {
		t.Fatal(err)
	}
	if src.full != 3 {
		t.Fatal("repeated ZIP download", src.full)
	}
}

func storedSource(t *testing.T, text string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, err := z.CreateHeader(&zip.FileHeader{Name: "main", Method: zip.Store})
	ok(t, err)
	_, err = io.WriteString(w, text)
	ok(t, err)
	ok(t, z.Close())
	return buf.Bytes()
}

func TestSourceZIPSharedCache(t *testing.T) {
	ctx := t.Context()
	db, src := store.NewSimStore(1), store.NewSimStore(2)
	raw := storedSource(t, "original")
	sum := api.Hash(raw)
	cache := NewCache(1 << 20)
	link := func(root string) Tree {
		t.Helper()
		key := root + ".zip"
		ok(t, store.Save(ctx, src, key, raw, ""))
		tr := Tree{Root: root, DB: db, Cache: cache, Keep: 2, SourceDB: src, SourceZIPs: map[string]string{sum: key}}
		_, err := tr.LinkZIP(ctx, "0", sum)
		ok(t, err)
		return tr
	}
	a, b := link("a"), link("b")
	x, err := a.Open(ctx, "")
	ok(t, err)
	verifyDiskFile(t, x, "/main", []byte("original"))
	ok(t, src.Delete(ctx, "a.zip"))
	// A warm reader can still serve the verified bytes. An independent
	// check must observe the loss even when a second root has the same ZIP.
	verifyDiskFile(t, x, "/main", []byte("original"))
	if a.CheckContent(ctx) == nil {
		t.Fatal("warm cache masked missing source")
	}
	// A different, well-formed archive with the same length and member
	// names must fail before any content is served on the other root.
	ok(t, src.Delete(ctx, "b.zip"))
	ok(t, store.Save(ctx, src, "b.zip", storedSource(t, "replaced"), ""))
	y, err := b.Open(ctx, "")
	ok(t, err)
	v, err := y.Lookup("/main")
	ok(t, err)
	if _, err = y.SmallReader(v); err == nil {
		t.Fatal("range used another root's cached archive")
	}
	for _, frames := range []bool{false, true} {
		write, media, err := y.PrepareDirectory("/", frames)
		ok(t, err)
		if frames != (media == api.SelectionMediaType) {
			t.Fatal("unexpected encoding", media)
		}
		var buf bytes.Buffer
		if write(&buf) == nil || buf.Len() != 0 {
			t.Fatal("served unverified bytes", media)
		}
	}
	ok(t, src.Delete(ctx, "b.zip"))
	ok(t, store.Save(ctx, src, "b.zip", raw, ""))
	verifyDiskFile(t, y, "/main", []byte("original"))
	ok(t, b.CheckContent(ctx))
}

func TestSourceZIPRetainedLoss(t *testing.T) {
	ctx := t.Context()
	db, src := store.NewSimStore(3), store.NewSimStore(4)
	first, second := storedSource(t, "first"), storedSource(t, "second")
	a, b := api.Hash(first), api.Hash(second)
	ok(t, store.Save(ctx, src, "a.zip", first, ""))
	ok(t, store.Save(ctx, src, "b.zip", second, ""))
	tr := Tree{Root: "demo", DB: db, Keep: 2, SourceDB: src, SourceZIPs: map[string]string{a: "a.zip", b: "b.zip"}}
	old, err := tr.LinkZIP(ctx, "0", a)
	ok(t, err)
	latest, err := tr.LinkZIP(ctx, old.ID, b)
	ok(t, err)
	var backup bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &backup))
	orphan := tr.Key("uploads/" + ID() + "/0")
	ok(t, store.Save(ctx, db, orphan, []byte("orphan"), ""))
	_, err = tr.Collect(ctx, db.Advance(3*time.Hour))
	ok(t, err)
	ok(t, src.Delete(ctx, "a.zip"))
	puts, deletes := db.Puts, db.Deletes
	if n, err := tr.Collect(ctx, db.Advance(25*time.Hour)); err == nil || n != 0 || db.Puts != puts || db.Deletes != deletes {
		t.Fatal("GC ignored missing historical source", n, err)
	}
	if tr.BackupMetadata(ctx, io.Discard) == nil {
		t.Fatal("backed up incomplete history")
	}
	target := store.NewSimStore(5)
	recovered := tr
	recovered.DB = target
	restore := func() error {
		return recovered.RestoreMetadata(ctx, bytes.NewReader(backup.Bytes()), int64(backup.Len()))
	}
	if restore() == nil || target.Puts != 0 {
		t.Fatal("wrote metadata without a retained source")
	}
	ok(t, store.Save(ctx, src, "a.zip", first, ""))
	ok(t, restore())
	ok(t, recovered.CheckContent(ctx))
	if n, err := tr.Collect(ctx, db.Now()); err != nil || n != 1 {
		t.Fatal("failed to resume GC", n, err)
	}
	for id, want := range map[string]string{old.ID: "first", latest.ID: "second"} {
		x, err := recovered.Open(ctx, id)
		ok(t, err)
		verifyDiskFile(t, x, "/main", []byte(want))
	}
}
