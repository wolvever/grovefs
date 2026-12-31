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
}

func (c *sourceCounter) Get(ctx context.Context, key string, start, n int64) (io.ReadCloser, string, error) {
	if n < 0 {
		c.full++
	} else {
		c.probe++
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
	if src.full != 2 || src.probe != 1 {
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
