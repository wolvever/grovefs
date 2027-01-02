package tree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

type closeFaultStore struct {
	store.Store
	suffix string
}

func (s closeFaultStore) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	r, tag, err := s.Store.Get(ctx, key, off, n)
	if err == nil && strings.Contains(key, s.suffix) {
		r = failedViewBody{r}
	}
	return r, tag, err
}

func TestRestoreReadClose(t *testing.T) {
	ctx := t.Context()
	for _, suffix := range []string{"/views/", "/pages/", "/head"} {
		db := store.NewSimStore(88)
		tr := Tree{DB: db, Root: "root"}
		rev, err := tr.WriteContent(ctx, "/f", "0", "first", false, strings.NewReader("x"))
		ok(t, err)
		puts := db.Puts
		tr.DB = closeFaultStore{db, suffix}
		if _, err := tr.Publish(ctx, rev.ID, "restore", api.RevisionRequest{Operations: []api.RevisionOperation{
			{Op: "copy", Path: "/", From: &api.RevisionSource{Path: "/", Revision: rev.ID}, Overwrite: true},
		}}); !errors.Is(err, store.ErrSimInjected) || db.Puts != puts {
			t.Errorf("%s: err=%v writes=%d", suffix, err, db.Puts-puts)
		}
	}
}

func TestCheckExtendedPack(t *testing.T) {
	ctx := t.Context()
	tr := Tree{DB: store.Disk(t.TempDir()), Root: "app"}
	raw := storedSource(t, "a")
	first, err := tr.MergeZIP(ctx, "/", "0", "seed", bytes.NewReader(raw), api.Hash(raw))
	ok(t, err)
	x, err := tr.Open(ctx, first.ID)
	ok(t, err)
	key := tr.Key(verifyDiskFile(t, x, "/main", []byte("a")))
	ok(t, tr.DB.Delete(ctx, key))
	ok(t, store.Save(ctx, tr.DB, key, append(raw, '!'), ""))
	if !IsMetadataError(tr.Check(ctx)) {
		t.Fatal("accepted a longer ZIP")
	}
}

// Complete bytes followed by a late provider error must not enter a
// revision or count as a successful integrity check.
func TestPayloadCloseFailure(t *testing.T) {
	for _, kind := range []string{"blob", "zip"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			db := store.NewSimStore(76)
			tr := Tree{DB: db, Root: "root"}
			raw := storedSource(t, "abc")
			p := api.Part{Kind: kind, Digest: api.Hash(raw), Size: int64(len(raw))}
			if kind == "blob" {
				p.File = &api.File{Path: "/main", Size: p.Size, Digest: p.Digest}
			}
			plan, err := tr.Begin(ctx, api.Upload{Operation: api.Operation{Path: "/", Base: "0"}, FileCount: 1, Parts: []api.Part{p}})
			ok(t, err)
			ok(t, tr.Put(ctx, plan.ID, 0, bytes.NewReader(raw)))
			fail := closeFaultStore{db, partKey(plan.ID, 0)}
			tr.DB = fail
			if _, err := tr.Finish(ctx, plan.ID); !errors.Is(err, store.ErrSimInjected) {
				t.Errorf("finish: %v", err)
			}
			tr.DB = db
			head, err := tr.Open(ctx, "")
			ok(t, err)
			if head.ID != "0" {
				t.Error("failed upload advanced the head")
			}
			_, err = tr.Finish(ctx, plan.ID)
			ok(t, err)
			tr.DB = fail
			if err := tr.CheckContent(ctx); !errors.Is(err, store.ErrSimInjected) {
				t.Errorf("check: %v", err)
			}
			tr.DB = db
			ok(t, tr.CheckContent(ctx))
		})
	}
}

func TestLinkedCloseFailure(t *testing.T) {
	ctx := t.Context()
	db, source := store.NewSimStore(5), store.NewSimStore(6)
	raw := storedSource(t, "old")
	sum := api.Hash(raw)
	const key = "release.zip"
	ok(t, store.Save(ctx, source, key, raw, ""))
	tr := Tree{Root: "root", DB: db, Recoverable: true, SourceDB: closeFaultStore{source, key}, SourceZIPs: map[string]string{sum: key}}
	if _, err := tr.LinkZIP(ctx, "0", sum); !errors.Is(err, store.ErrSimInjected) {
		t.Errorf("link: %v", err)
	}
	tr.SourceDB = source
	first, err := tr.LinkZIP(ctx, "0", sum)
	ok(t, err)
	tr.DB = closeFaultStore{db, partKey(first.ID, 0)}
	if err := tr.CheckContent(ctx); !errors.Is(err, store.ErrSimInjected) {
		t.Fatalf("replay check: %v", err)
	}
}
