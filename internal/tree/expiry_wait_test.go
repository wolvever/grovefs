package tree

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

type slowTicketView struct {
	store.Store
	heads    int
	deadline time.Time
}

func (s *slowTicketView) Put(ctx context.Context, key string, body io.Reader, n int64, match string) error {
	if strings.Contains(key, "/views/") {
		time.Sleep(time.Until(s.deadline))
	}
	if strings.HasSuffix(key, "/head") {
		s.heads++
	}
	return s.Store.Put(ctx, key, body, n, match)
}

func TestTicketExpiresWhileSavingView(t *testing.T) {
	for name, mode := range map[string]string{"stage": "", "sync": "sync"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				tr := Tree{DB: store.NewSimStore(40), Root: "demo"}
				base, err := tr.WriteContent(ctx, "/file", "0", "first", false, strings.NewReader("old"))
				ok(t, err)
				file := api.File{Path: "/file", Size: 3, Digest: api.Hash([]byte("new"))}
				u := api.Upload{Operation: api.Operation{Path: file.Path}, Parts: []api.Part{
					{Kind: "blob", File: &file, Size: file.Size, Digest: file.Digest},
				}}
				if mode == "sync" {
					u.Path, u.Base = "/", base.ID
				}
				ticket, err := tr.StartUpload(ctx, u, mode)
				ok(t, err)
				ok(t, tr.Put(ctx, ticket.ID, 0, strings.NewReader("new")))
				db := &slowTicketView{Store: tr.DB, deadline: ticket.Expires}
				tr.DB = db
				if mode == "sync" {
					_, err = tr.Finish(ctx, ticket.ID)
				} else {
					// The second ticket stays valid when the first one expires.
					time.Sleep(time.Minute)
					file.Path, u.Path = "/other", "/other"
					other, e := tr.StartUpload(ctx, u, mode)
					ok(t, e)
					ok(t, tr.Put(ctx, other.ID, 0, strings.NewReader("new")))
					_, err = tr.Publish(ctx, base.ID, "commit", api.RevisionRequest{Operations: []api.RevisionOperation{
						{Op: "write", Path: "/file", UploadID: ticket.ID},
						{Op: "write", Path: "/other", UploadID: other.ID},
					}})
				}
				if !time.Now().Equal(ticket.Expires) || db.heads != 0 || !errors.Is(err, Bad) {
					t.Fatalf("at expiry %v, head writes %d, err %v", time.Now().Equal(ticket.Expires), db.heads, err)
				}
				head, err := tr.Open(ctx, "")
				ok(t, err)
				if head.ID != base.ID {
					t.Fatal("expired upload changed head")
				}
				verifyDiskFile(t, head, "/file", []byte("old"))
			})
		})
	}
}
