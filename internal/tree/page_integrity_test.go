package tree

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// Replace one complete page object with a valid older tree. Matching
// names and file sizes must not hide changed contents from the collector.
func TestPageIntegrity(t *testing.T) {
	for _, grouped := range []bool{false, true} {
		t.Run(fmt.Sprint(grouped), func(t *testing.T) {
			ctx := t.Context()
			db := store.NewSimStore(239)
			tr := Tree{DB: db, Root: "project", GroupPages: grouped}
			var pages []string
			for _, text := range []string{"old", "new"} {
				tx, err := tr.Open(ctx, "")
				ok(t, err)
				if grouped && tx.ID == "0" {
					for i := range 2 * pageSize {
						ok(t, tx.Set(Entry{File: api.File{Path: fmt.Sprintf("/x%04d", i), Digest: api.Hash(nil)}}))
					}
					_, err = tx.Commit("seed", "seed")
					ok(t, err)
				}
				_, err = tr.WriteContent(ctx, "/a", "", text, false, strings.NewReader(text))
				ok(t, err)
				tx, err = tr.Open(ctx, "")
				ok(t, err)
				pages = append(pages, tr.Key(tx.Pages[0].Key))
			}
			ok(t, tr.Check(ctx))
			old, _, err := store.Read(ctx, db, pages[0])
			ok(t, err)
			_, tag, err := store.Read(ctx, db, pages[1])
			ok(t, err)
			ok(t, store.Save(ctx, db, pages[1], old, tag))
			puts, deletes := db.Puts, db.Deletes
			tr.Cache = NewCache(8 << 20)
			x, err := tr.Open(ctx, "")
			ok(t, err)
			if _, err = x.Lookup("/a"); !IsMetadataError(err) {
				t.Error("lookup trusted a substituted page", err)
			}
			if _, err = x.Files("/", "", 1); !IsMetadataError(err) {
				t.Error("list trusted a substituted page", err)
			}
			for _, age := range []time.Duration{3 * time.Hour, 25 * time.Hour} {
				if _, err = tr.Collect(ctx, db.Advance(age)); !IsMetadataError(err) {
					t.Error("collection accepted page substitution", err)
				}
			}
			if db.Puts != puts || db.Deletes != deletes {
				t.Fatal("changed store after corruption")
			}
		})
	}
}
