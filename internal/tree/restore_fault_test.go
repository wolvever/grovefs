package tree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

type failedRestoreProbe struct{ store.Store }

func (s failedRestoreProbe) Get(context.Context, string, int64, int64) (io.ReadCloser, string, error) {
	// Headers arrived but the body failed before its first byte.
	return io.NopCloser(iotest.ErrReader(store.ErrSimInjected)), "", nil
}

type failedRestoreList struct {
	store.Store
	cancel context.CancelFunc
}

func (s failedRestoreList) Walk(ctx context.Context, prefix string, fn func(string, time.Time) error) error {
	return s.Store.Walk(ctx, prefix, func(key string, modified time.Time) error {
		if err := fn(key, modified); err != nil {
			return err
		}
		if s.cancel == nil {
			return store.ErrSimInjected
		}
		s.cancel()
		return ctx.Err()
	})
}

func TestRestoreReadFailures(t *testing.T) {
	for _, fault := range []string{"page-read", "list", "cancel", "source-empty", "source-short", "source-read"} {
		t.Run(fault, func(t *testing.T) {
			ctx := t.Context()
			db, src := store.NewSimStore(356), store.Disk(t.TempDir())
			raw := storedSource(t, "old")
			sum := api.Hash(raw)
			const key = "project.zip"
			ok(t, store.Save(ctx, src, key, raw, ""))
			tr := Tree{DB: db, Root: "project", Keep: 3, Cache: NewCache(2 << 20),
				SourceDB: src, SourceZIPs: map[string]string{sum: key}}
			first, err := tr.LinkZIP(ctx, "0", sum)
			ok(t, err)
			tip, err := tr.WriteContent(ctx, "/main", first.ID, "edit", false, strings.NewReader("new"))
			ok(t, err)
			// Warm the page and source caches before damaging the old snapshot.
			old, err := tr.Open(ctx, first.ID)
			ok(t, err)
			verifyDiskFile(t, old, "/main", []byte("old"))
			restore := func(c context.Context) (api.Revision, error) {
				return tr.Publish(c, tip.ID, "restore", api.RevisionRequest{Operations: []api.RevisionOperation{
					{Op: "copy", Path: "/", From: &api.RevisionSource{Path: "/", Revision: first.ID}, Overwrite: true},
				}})
			}
			child, cancel := context.WithCancel(ctx)
			defer cancel()
			want := store.ErrSimInjected
			switch fault {
			case "page-read":
				tr.DB = interruptedSalvage{db, tr.Key(old.Pages[0].Key)}
				want = io.ErrUnexpectedEOF
			case "list":
				tr.DB = failedRestoreList{db, nil}
			case "cancel":
				tr.DB = failedRestoreList{db, cancel}
				want = context.Canceled
			case "source-empty":
				ok(t, os.Truncate(filepath.Join(string(src), key), 0))
				want = io.ErrUnexpectedEOF
			case "source-short":
				ok(t, os.Truncate(filepath.Join(string(src), key), int64(len(raw)-1)))
				want = io.ErrUnexpectedEOF
			case "source-read":
				tr.SourceDB = failedRestoreProbe{src}
			}
			puts, deletes := db.Puts, db.Deletes
			_, err = restore(child)
			if err == nil || db.Puts != puts || db.Deletes != deletes {
				t.Fatalf("restore published despite read fault: %v, writes %d, deletes %d", err, db.Puts-puts, db.Deletes-deletes)
			}
			if !errors.Is(err, want) {
				t.Fatalf("got %v, want %v", err, want)
			}
			tr.DB, tr.SourceDB, tr.Cache = db, src, nil
			current, err := tr.Open(ctx, "")
			ok(t, err)
			if current.ID != tip.ID {
				t.Fatal("failed restore changed head")
			}
			verifyDiskFile(t, current, "/main", []byte("new"))
			if fault == "source-empty" || fault == "source-short" {
				ok(t, os.WriteFile(filepath.Join(string(src), key), raw, 0600))
			}
			restored, err := restore(ctx)
			ok(t, err)
			puts = db.Puts
			retry, err := restore(ctx)
			ok(t, err)
			if retry != restored || restored.Parent != tip.ID || db.Puts != puts {
				t.Fatal("incorrect restore receipt or duplicate write")
			}
			ok(t, tr.CheckContent(ctx))
			for id, want := range map[string]string{"": "old", first.ID: "old", tip.ID: "new"} {
				x, err := tr.Open(ctx, id)
				ok(t, err)
				verifyDiskFile(t, x, "/main", []byte(want))
			}
		})
	}
}

func TestRestoreShortPack(t *testing.T) {
	ctx := t.Context()
	tr := Tree{DB: store.Disk(t.TempDir()), Root: "demo"}
	raw := storedSource(t, "old")
	first, err := tr.MergeZIP(ctx, "/", "0", "seed", bytes.NewReader(raw), api.Hash(raw))
	ok(t, err)
	tx, err := tr.Open(ctx, first.ID)
	ok(t, err)
	pack := tr.Key(verifyDiskFile(t, tx, "/main", []byte("old")))
	var out bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &out))
	head, _, err := store.Read(ctx, tr.DB, tr.Key("head"))
	ok(t, err)
	ok(t, tr.DB.Delete(ctx, pack))
	ok(t, store.Save(ctx, tr.DB, pack, raw[:len(raw)-1], ""))
	if tr.BackupMetadata(ctx, io.Discard) == nil {
		t.Error("backed up a short pack")
	}
	if _, err = tr.Collect(ctx, time.Now()); err == nil {
		t.Error("collected despite a short pack")
	}
	ok(t, tr.DB.Delete(ctx, tr.Key("head")))
	if tr.RestoreHead(ctx, head) == nil {
		t.Error("restored a head over a short pack")
	}
	page := tr.Key(tx.Pages[0].Key)
	ok(t, tr.DB.Delete(ctx, page))
	if tr.RestoreMetadata(ctx, bytes.NewReader(out.Bytes()), int64(out.Len())) == nil {
		t.Error("restored a backup over a short pack")
	}
	for _, k := range []string{tr.Key("head"), page} {
		if _, _, err := store.Read(ctx, tr.DB, k); !errors.Is(err, Missing) {
			t.Fatal("unexpected metadata write", err)
		}
	}
	ok(t, tr.DB.Delete(ctx, pack))
	ok(t, store.Save(ctx, tr.DB, pack, raw, ""))
	ok(t, tr.RestoreMetadata(ctx, bytes.NewReader(out.Bytes()), int64(out.Len())))
	ok(t, tr.CheckContent(ctx))
}

// An inline ZIP holds both replay data and file bytes. A newer revision
// can visit its file ranges before inventory reaches its own receipt.
func TestRestoreShortInlinePack(t *testing.T) {
	ctx := t.Context()
	tr, base := replayFixture(t, store.Disk(t.TempDir()))
	raw := storedSource(t, "patched")
	tip, err := tr.MergeZIP(ctx, "/", base, "patch", bytes.NewReader(raw), api.Hash(raw))
	ok(t, err)
	x, err := tr.Open(ctx, tip.ID)
	ok(t, err)
	part := verifyDiskFile(t, x, "/main", []byte("patched"))
	if part != partKey(tip.ID, 0) {
		t.Fatal("expected inline pack")
	}
	next, err := tr.WriteContent(ctx, "/main", tip.ID, "extra", false, strings.NewReader("patched"))
	ok(t, err)
	updated, err := tr.Open(ctx, next.ID)
	ok(t, err)
	if len(updated.Pages) != 1 || updated.Pages[0].identity() != x.Pages[0].identity() {
		t.Fatal("expected shared page")
	}
	ok(t, tr.Check(ctx))
	key := tr.Key(part)
	pack, _, err := store.Read(ctx, tr.DB, key)
	ok(t, err)
	ok(t, tr.DB.Delete(ctx, key))
	ok(t, store.Save(ctx, tr.DB, key, pack[:len(pack)-1], ""))
	if !errors.Is(tr.Check(ctx), io.ErrUnexpectedEOF) {
		t.Fatal("missed short inline pack")
	}
	if !errors.Is(tr.BackupMetadata(ctx, io.Discard), io.ErrUnexpectedEOF) {
		t.Fatal("backed up a short inline pack")
	}
}
