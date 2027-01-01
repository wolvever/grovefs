package tree

import (
	"strings"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// The historical view has the same file names as the working tree.
// Warm server caches must not hide missing objects from an explicit restore.
func TestRestoreDamagedRoot(t *testing.T) {
	for _, fault := range []string{"page", "payload", "view"} {
		t.Run(fault, func(t *testing.T) {
			ctx := t.Context()
			db := store.NewSimStore(317)
			tr := Tree{DB: db, Root: "project", Keep: 2, Cache: NewCache(2 << 20)}
			first, err := tr.WriteContent(ctx, "/f", "0", "first", false, strings.NewReader("old"))
			ok(t, err)
			tip, err := tr.WriteContent(ctx, "/f", first.ID, "next", false, strings.NewReader("new"))
			ok(t, err)
			old, err := tr.Open(ctx, first.ID)
			ok(t, err)
			pack := verifyDiskFile(t, old, "/f", []byte("old"))
			key := tr.Key(map[string]string{"page": old.Pages[0].Key, "payload": pack, "view": "views/" + first.ID}[fault])
			raw, _, err := store.Read(ctx, db, key)
			ok(t, err)
			db.DeleteKeyRaw(key)
			puts := db.Puts
			restore := func() (api.Revision, error) {
				return tr.Publish(ctx, tip.ID, "recover", api.RevisionRequest{Operations: []api.RevisionOperation{
					{Op: "copy", Path: "/", From: &api.RevisionSource{Path: "/", Revision: first.ID}, Overwrite: true},
				}})
			}
			if _, err = restore(); !IsMetadataError(err) || db.Puts != puts {
				t.Fatalf("accepted an incomplete root: %v, writes %d", err, db.Puts-puts)
			}
			tr.Cache = nil
			current, err := tr.Open(ctx, "")
			ok(t, err)
			if current.ID != tip.ID {
				t.Fatal("lost current revision")
			}
			verifyDiskFile(t, current, "/f", []byte("new"))
			ok(t, store.Save(ctx, db, key, raw, ""))
			recovered, err := restore()
			ok(t, err)
			retry, err := restore()
			ok(t, err)
			if retry != recovered || recovered.Parent != tip.ID {
				t.Fatal("wrong restore parent or duplicate publication")
			}
			current, err = tr.Open(ctx, "")
			ok(t, err)
			verifyDiskFile(t, current, "/f", []byte("old"))
		})
	}
}
