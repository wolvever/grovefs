package tree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// Let another node publish after this request checks for a joined blob.
type afterBlobMiss struct {
	store.Store
	key string
	win func()
}

func (s afterBlobMiss) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	r, tag, err := s.Store.Get(ctx, key, off, n)
	if key == s.key && errors.Is(err, Missing) {
		s.win()
	}
	return r, tag, err
}

func TestJoinedBlobRetry(t *testing.T) {
	ctx := t.Context()
	data := bytes.Repeat([]byte("x"), 5<<20+1)
	for _, mode := range []string{"stage", "sync"} {
		for _, cleanup := range []string{"removed", "left", "differentRequest"} {
			if cleanup == "differentRequest" && mode == "sync" {
				continue // The sync request is fixed in the upload plan.
			}
			t.Run(mode+"/"+cleanup, func(t *testing.T) {
				db := store.NewSimStore(44)
				if cleanup == "left" {
					db.FailDeleteRate = 1
				}
				a := Tree{DB: db, Root: "project", Keep: 3}
				u := uploadParts(data)
				kind := mode
				if mode == "stage" {
					kind = ""
					u = api.Upload{Operation: api.Operation{Path: "/large"}, Parts: u.Parts}
				}
				ticket, err := a.StartUpload(ctx, u, kind)
				ok(t, err)
				ok(t, a.Put(ctx, ticket.ID, 0, bytes.NewReader(data[:5<<20])))
				ok(t, a.Put(ctx, ticket.ID, 1, bytes.NewReader(data[5<<20:])))
				publish := func(node *Tree) (api.Revision, error) {
					if mode == "sync" {
						return node.Finish(ctx, ticket.ID)
					}
					op := api.RevisionOperation{Op: "write", Path: "/large", UploadID: ticket.ID}
					req := api.RevisionRequest{Operations: []api.RevisionOperation{op}}
					if node != &a && cleanup == "differentRequest" {
						req.Operations = append(req.Operations, api.RevisionOperation{Op: "create", Path: "/other"})
					}
					return node.Publish(ctx, "0", "stage", req)
				}
				b := a
				var winner api.Revision
				b.DB = afterBlobMiss{db, a.Key(blobKey(ticket.ID, 0)), func() {
					winner, err = publish(&a)
					ok(t, err)
				}}
				retry, err := publish(&b)
				if cleanup == "differentRequest" {
					_, serialErr := publish(&b)
					if !errors.Is(serialErr, Conflict) || !errors.Is(err, Conflict) || retry.ID != "" || winner.ID == "" {
						t.Fatalf("same token with different input: serial %v, concurrent %v", serialErr, err)
					}
					return
				}
				ok(t, err)
				x, err := a.Open(ctx, "")
				ok(t, err)
				if winner.ID == "" || winner != retry || x.ID != winner.ID || len(x.Head.History) != 1 {
					t.Fatal("lost or duplicated publication")
				}
				verifyDiskFile(t, x, "/large", data)
			})
		}
	}
}

func TestCorruptUploadPlan(t *testing.T) {
	for _, fault := range []string{"copiedIndex", "nilFile"} {
		t.Run(fault, func(t *testing.T) {
			ctx := t.Context()
			tr := Tree{DB: store.NewSimStore(27), Root: "project"}
			head, err := tr.WriteContent(ctx, "/original", "0", "first", false, bytes.NewReader([]byte("keep")))
			ok(t, err)
			plan := session{Kind: "sync", Expires: time.Now().Add(time.Hour)}
			plan.Path, plan.Base = "/", head.ID
			if fault == "copiedIndex" {
				plan.Copied = map[int]string{0: "tag"}
			} else {
				plan.Parts = []api.Part{{Kind: "blob", Size: 1, Digest: api.Hash([]byte("x"))}}
			}
			id := ID()
			ok(t, store.Save(ctx, tr.DB, tr.Key(ticketKey(id)), JSON(plan), ""))
			if _, err := tr.Finish(ctx, id); !errors.Is(err, errMetadata) {
				t.Fatal("failed to reject invalid plan", err)
			}
			x, err := tr.Open(ctx, "")
			ok(t, err)
			if x.ID != head.ID {
				t.Fatal("published invalid plan")
			}
			verifyDiskFile(t, x, "/original", []byte("keep"))
		})
	}
}
