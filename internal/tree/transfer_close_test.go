package tree

import (
	"bytes"
	"errors"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// The last part can fail on Close after all expected bytes arrived.
// Keep the original parts for retry and publish no joined blob or recipe.
func TestStagedPartCloseFailure(t *testing.T) {
	for _, kind := range []string{"join", "chunkpack"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			db := store.NewSimStore(40)
			tr := Tree{DB: db, Root: "project"}
			var data []byte
			var upload api.Upload
			if kind == "join" {
				data = bytes.Repeat([]byte("x"), 5<<20+1)
				upload = uploadParts(data)
			} else {
				data = []byte("chunk")
				file := api.File{Path: "/large", Size: int64(len(data)), Digest: api.Hash(data)}
				upload = api.Upload{
					Operation: api.Operation{Path: "/", Base: "0"},
					Parts:     []api.Part{{Kind: kind, Size: file.Size, Digest: file.Digest}},
					Chunked: []api.ChunkFile{{
						File:   file,
						Blocks: []api.ChunkBlock{{Hash: file.Digest, Size: len(data), Length: len(data)}},
					}},
				}
			}
			ticket, err := tr.Begin(ctx, upload)
			ok(t, err)
			var off int64
			for i, p := range upload.Parts {
				ok(t, tr.Put(ctx, ticket.ID, i, bytes.NewReader(data[off:off+p.Size])))
				off += p.Size
			}
			puts, deletes := db.Puts, db.Deletes
			tr.DB = closeFaultStore{db, partKey(ticket.ID, len(upload.Parts)-1)}
			if _, err := tr.Finish(ctx, ticket.ID); !errors.Is(err, store.ErrSimInjected) {
				t.Errorf("finish: %v", err)
			}
			if db.Puts != puts || db.Deletes != deletes {
				t.Fatal("changed storage after a failed part read")
			}
			tr.DB = db
			rev, err := tr.Finish(ctx, ticket.ID)
			ok(t, err)
			again, err := tr.Finish(ctx, ticket.ID)
			ok(t, err)
			if rev != again || rev.Parent != "0" {
				t.Fatal("unexpected revision after retry")
			}
			x, err := tr.Open(ctx, rev.ID)
			ok(t, err)
			verifyDiskFile(t, x, "/large", data)
		})
	}
}
