package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestReleaseRetry(t *testing.T) {
	ctx := t.Context()
	tr, db, src := mappedTree(t, false)
	rev, err := tr.WriteContent(ctx, "/file", "0", "one", false, strings.NewReader("test"))
	ok(t, err)
	publish := func() (SnapshotResult, error) { return tr.ExportSnapshot(ctx, rev.ID, "once") }
	first, err := publish()
	ok(t, err)
	claims, writes := db.Puts, src.Puts
	again, err := publish()
	ok(t, err)
	if again != first || src.Puts != writes || db.Puts != claims {
		t.Fatal("retry changed the receipt or sent a redundant PUT")
	}
	tr.SourceDB = releaseRead{src, nil}
	if _, err := publish(); !errors.Is(err, store.ErrSimInjected) || src.Puts != writes {
		t.Fatal("retry ignored close failure or attempted a rewrite", err)
	}
	tr.SourceDB = src
	raw, tag, err := store.Read(ctx, src, first.Key)
	ok(t, err)
	raw[len(raw)/2] ^= 1
	ok(t, store.Save(ctx, src, first.Key, raw, tag))
	if _, err := publish(); !errors.Is(err, Conflict) || src.Puts != writes+1 {
		t.Fatal("retry accepted or replaced a damaged ZIP", err)
	}
	ok(t, src.Delete(ctx, first.Key))
	again, err = publish()
	ok(t, err)
	if again != first || src.Puts != writes+2 || db.Puts != claims {
		t.Fatal("could not recreate exactly one missing ZIP")
	}
}

type pendingRelease struct{ *pendingPages }

func (p pendingRelease) Get(ctx context.Context, k string, off, n int64) (io.ReadCloser, string, error) {
	if strings.Contains(k, "/uploads/") && !blocked(k) {
		return p.pendingPages.Get(ctx, k, off, n)
	}
	return p.Store.Get(ctx, k, off, n)
}

func TestReleaseParallel(t *testing.T) {
	tr := Tree{DB: store.NewSimStore(48), Root: "app"}
	base := "0"
	for i := range 14 {
		name := fmt.Sprintf("f%03d", i)
		raw := bytes.ReplaceAll(storedSource(t, name), []byte("main"), []byte(name))
		req := api.Upload{Operation: api.Operation{Path: "/", Base: base, Token: name},
			Parts: []api.Part{{Kind: "zip", Size: int64(len(raw)), Digest: api.Hash(raw)}}}
		ticket, err := tr.Begin(t.Context(), req)
		ok(t, err)
		ok(t, tr.Put(t.Context(), ticket.ID, 0, bytes.NewReader(raw)))
		rev, err := tr.Finish(t.Context(), ticket.ID)
		ok(t, err)
		base = rev.ID
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	x, err := tr.Open(ctx, base)
	ok(t, err)
	// Earlier writers emit the members in physical key order. Check
	// this independently of the batch planner and ZIP writer.
	keys := make([]string, 14)
	names := map[string]string{}
	for i := range keys {
		name := fmt.Sprintf("f%03d", i)
		v, err := x.Lookup("/" + name)
		ok(t, err)
		keys[i] = v.Data[0].Key
		names[keys[i]] = name
	}
	sort.Strings(keys)
	var output bytes.Buffer
	p := pendingRelease{&pendingPages{Store: tr.DB, ready: make(chan struct{})}}
	tr.DB = p
	ok(t, x.WriteSnapshot(&output))
	z, err := zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len()))
	ok(t, err)
	if int(p.calls.Load()) != len(keys) || len(z.File) != len(keys) {
		t.Fatal("range count or member count changed", p.calls.Load(), len(z.File))
	}
	for i, member := range z.File {
		f, err := member.Open()
		ok(t, err)
		raw, err := io.ReadAll(f)
		ok(t, finishRead(f, err))
		if want := names[keys[i]]; member.Name != want || string(raw) != want {
			t.Fatal("member order or content changed", i, member.Name, want)
		}
	}
}
