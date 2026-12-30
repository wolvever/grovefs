package server

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func TestExportExcludesDeletedRecords(t *testing.T) {
	ctx := context.Background()
	db := store.Disk(t.TempDir())
	s := Server{DB: db, Prefix: "hybrid", Token: packfs.Token()}
	h := httptest.NewServer(s)
	defer h.Close()
	c, e := packfs.New(h.URL, s.Token, "/app")
	must(t, e)
	dir := t.TempDir()
	payload := []byte("removed-from-archive")
	must(t, os.WriteFile(filepath.Join(dir, "gone"), payload, 0600))
	must(t, os.WriteFile(filepath.Join(dir, "big"), bytes.Repeat([]byte("a"), packfs.SmallFile+1), 0600))
	_, e = c.Sync(ctx, dir, "/", packfs.Options{})
	must(t, e)
	before, e := s.Tree("/app").Open(ctx, "")
	must(t, e)
	_, e = s.Tree("/app").Collect(ctx, time.Now())
	must(t, e)
	if _, e = before.Commit("test", "hash"); e != store.Conflict {
		t.Fatal("stale publication", e)
	}
	v, e := c.Apply(ctx, "delete", packfs.Operation{Path: "/gone"})
	must(t, e)
	var b bytes.Buffer
	must(t, c.Download(ctx, "/", v.ID, &b))
	z, e := zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	must(t, e)
	if len(z.File) != 1 || bytes.Contains(b.Bytes(), payload) {
		t.Fatal("wrong ZIP contents")
	}
	_, e = c.Sync(ctx, t.TempDir(), "/", packfs.Options{Pull: true, Revision: v.ID})
	must(t, e)
}
func TestBoundaries(t *testing.T) {
	s, a, _ := nodes(t, 4)
	h := httptest.NewServer(s)
	defer h.Close()
	b, e := packfs.New(h.URL, s.Token, "/apps/other")
	must(t, e)
	bad, e := packfs.New(h.URL, "wrong", "/apps/other")
	must(t, e)
	ctx := context.Background()
	_, e = bad.History(ctx)
	status(t, e, 401)
	data := []byte("payload")
	req := packfs.Upload{Operation: packfs.Operation{Path: "/d", Base: "0"}, Parts: []packfs.Part{{Kind: "zip", Digest: packfs.Hash(data), Size: int64(len(data))}}}
	ticket, e := a.Begin(ctx, req)
	must(t, e)
	e = b.Put(ctx, ticket, 0, bytes.NewReader(data), int64(len(data)))
	status(t, e, 404)
	_, e = b.Commit(ctx, ticket.ID)
	status(t, e, 404)
	req.Parts = nil
	req.Dirs = []string{"/outside"}
	ticket, e = a.Begin(ctx, req)
	must(t, e)
	_, e = a.Commit(ctx, ticket.ID)
	status(t, e, 400)
	req.Dirs = []string{"/d"}
	ticket, e = a.Begin(ctx, req)
	must(t, e)
	first, e := a.Commit(ctx, ticket.ID)
	must(t, e)
	replay, e := a.Commit(ctx, ticket.ID)
	must(t, e)
	if first != replay {
		t.Fatal(first, replay)
	}
	_, e = b.Stat(ctx, "/d", "")
	status(t, e, 404)
}
