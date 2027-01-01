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

// Let a second node retry after publication but before staging cleanup.
type afterChunkHead struct {
	store.Store
	retry func()
}

func (s afterChunkHead) Put(ctx context.Context, key string, body io.Reader, n int64, match string) error {
	err := s.Store.Put(ctx, key, body, n, match)
	if err == nil && strings.HasSuffix(key, "/head") {
		s.retry()
	}
	return err
}

type beforeChunkRead struct {
	store.Store
	part   string
	finish func()
}

func (s beforeChunkRead) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if key == s.part {
		s.finish()
	}
	return s.Store.Get(ctx, key, off, n)
}

// Two nodes may disagree about chunking during a rolling configuration change.
// The same upload part can be the direct reader's only copy of the file.
func TestChunkCleanupAfterRetry(t *testing.T) {
	for _, scenario := range []string{"concurrent", "expiredReceipt", "unbasedRetry", "emptyPathsRetry", "fenced", "retainedPaths", "lateRead", "missing"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			db := store.NewSimStore(77)
			direct := Tree{DB: db, Root: "project", Keep: 1}
			chunks := direct
			chunks.ChunkCloud = true
			body := bytes.Repeat([]byte("A"), api.SmallFile+1)
			file := api.File{Path: "/big", Size: int64(len(body)), Digest: api.Hash(body)}
			upload := api.Upload{Operation: api.Operation{Path: "/", Base: "0", Token: "retry"}, Parts: []api.Part{{Kind: "blob", File: &file, Size: file.Size, Digest: file.Digest}}}
			switch scenario {
			case "expiredReceipt", "unbasedRetry":
				upload.Base = ""
			case "emptyPathsRetry":
				upload.Paths = true
			case "retainedPaths":
				direct.Keep, chunks.Keep = 3, 3
				base, err := direct.WriteContent(ctx, "/other", "0", "seed", false, strings.NewReader("seed"))
				ok(t, err)
				upload.Base, upload.Paths = base.ID, true
				_, err = direct.WriteContent(ctx, "/other", base.ID, "next", false, strings.NewReader("other"))
				ok(t, err)
			}
			ticket, err := direct.Begin(ctx, upload)
			ok(t, err)
			ok(t, direct.Put(ctx, ticket.ID, 0, bytes.NewReader(body)))
			var winner api.Revision
			if scenario == "lateRead" || scenario == "missing" {
				raw := direct.Key(partKey(ticket.ID, 0))
				direct.DB = beforeChunkRead{db, raw, func() {
					if scenario == "missing" {
						ok(t, db.Delete(ctx, raw))
						return
					}
					winner, err = chunks.Finish(ctx, ticket.ID)
					ok(t, err)
				}}
				got, err := direct.Finish(ctx, ticket.ID)
				if scenario == "missing" {
					if !errors.Is(err, Missing) {
						t.Fatal("lost missing part error", err)
					}
					return
				}
				ok(t, err)
				if winner.ID == "" || got.ID != winner.ID {
					t.Fatal("late reader did not resolve to the winner")
				}
				ok(t, chunks.CheckContent(ctx))
				return
			}
			finishDirect := func() {
				r, e := direct.Finish(ctx, ticket.ID)
				ok(t, e)
				winner = r
			}
			switch scenario {
			case "concurrent":
				chunks.DB = &beforeHead{db, finishDirect}
			case "unbasedRetry", "emptyPathsRetry":
				chunks.DB = afterChunkHead{db, func() {
					// Deleting the file expires the receipt and makes the path
					// match the synthetic empty base again.
					x, err := direct.Open(ctx, "")
					ok(t, err)
					ok(t, x.Remove(file.Path, false, false))
					_, err = x.Commit("remove", "remove")
					ok(t, err)
					finishDirect()
				}}
			case "expiredReceipt":
				finishDirect()
				_, err = direct.WriteContent(ctx, "/other", winner.ID, "next", false, strings.NewReader("other"))
				ok(t, err)
			}
			got, err := chunks.Finish(ctx, ticket.ID)
			ok(t, err)
			if scenario == "concurrent" && (winner.ID == "" || got.ID != winner.ID) {
				t.Fatal("retry did not resolve to the winner")
			}
			x, err := direct.Open(ctx, "")
			ok(t, err)
			if scenario == "unbasedRetry" || scenario == "emptyPathsRetry" {
				if x.ID != winner.ID || winner.ID == got.ID {
					t.Fatal("direct retry did not publish a new revision")
				}
				ok(t, direct.CheckContent(ctx))
			}
			key := verifyDiskFile(t, x, file.Path, body)
			raw := partKey(ticket.ID, 0)
			if scenario == "fenced" || scenario == "retainedPaths" {
				_, _, err = store.Read(ctx, db, direct.Key(raw))
				if !blocked(key) || !errors.Is(err, Missing) {
					t.Fatal("kept an unused staging part", err)
				}
			} else if key != raw {
				t.Fatal("expected a direct blob")
			}
		})
	}
}
