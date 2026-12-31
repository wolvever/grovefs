package tree

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

// Restore a real publication history from a separate metadata backup. Every
// incident has its own object store and starts without a reader cache.
func TestRecoverPublishedProject(t *testing.T) {
	ctx := t.Context()
	src := Tree{DB: store.NewSimStore(91), Root: "app", GroupPages: true}
	const name = "/settings"
	base := "0"
	var contents [][]byte
	for i := range historyEntries + 3 {
		data := []byte(fmt.Sprintf("value=%d", i))
		r, err := src.WriteContent(ctx, name, base, fmt.Sprint(i), false, bytes.NewReader(data))
		ok(t, err)
		contents = append(contents, data)
		base = r.ID
	}
	x, err := src.Open(ctx, "")
	ok(t, err)
	if len(x.Head.Blocks) != 1 || len(x.Pages) != 1 {
		t.Fatal("fixture must include one rotated block and one current leaf")
	}
	want, err := x.History()
	ok(t, err)
	payload := verifyDiskFile(t, x, name, contents[len(contents)-1])
	var backup bytes.Buffer
	ok(t, src.BackupMetadata(ctx, &backup))

	copyStore := func(t *testing.T, from store.Store, payloadsOnly bool) *store.SimStore {
		t.Helper()
		db := store.NewSimStore(92)
		prefix := src.Key("")
		if payloadsOnly {
			prefix = src.Key("uploads/")
		}
		ok(t, from.Walk(ctx, prefix, func(key string, _ time.Time) error {
			b, _, err := store.Read(ctx, from, key)
			if err != nil {
				return err
			}
			return store.Save(ctx, db, key, b, "")
		}))
		return db
	}
	restore := func(tr Tree) error {
		return tr.RestoreMetadata(ctx, bytes.NewReader(backup.Bytes()), int64(backup.Len()))
	}
	verify := func(t *testing.T, tr Tree) {
		t.Helper()
		ok(t, restore(tr))
		ok(t, tr.Check(ctx))
		got, err := tr.History(ctx)
		ok(t, err)
		if !slices.Equal(got, want) || len(got) != len(contents) {
			t.Fatal("restored revision history or retry receipts changed")
		}
		for i, r := range got {
			v, err := tr.Open(ctx, r.ID)
			ok(t, err)
			verifyDiskFile(t, v, name, contents[len(contents)-1-i])
		}
	}

	for _, fault := range []struct{ kind, key string }{
		{"head", "head"},
		{"view", "views/" + x.ID},
		{"page", x.Pages[0].Key},
		{"history", x.Head.Blocks[0].Key},
	} {
		for _, mode := range []string{"missing", "damaged"} {
			t.Run(fault.kind+"/"+mode, func(t *testing.T) {
				db := copyStore(t, src.DB, false)
				tr := Tree{DB: db, Root: src.Root}
				key := tr.Key(fault.key)
				if mode == "missing" {
					db.DeleteKeyRaw(key)
				} else {
					raw, tag, err := store.Read(ctx, db, key)
					ok(t, err)
					raw[0] ^= 0xff // Preserve the object length.
					ok(t, store.Save(ctx, db, key, raw, tag))
				}
				puts := db.Puts
				if err := tr.Check(ctx); !IsMetadataError(err) {
					t.Fatalf("check returned %v", err)
				}
				if n, err := tr.Collect(ctx, db.Advance(48*time.Hour)); n != 0 || !IsMetadataError(err) {
					t.Fatalf("collection removed %d objects, error %v", n, err)
				}
				// Exercise the rotated block with an old read and an exact
				// retry. Reading the latest revision can skip that block.
				id, expected, token, data := "", base, "edit", []byte("edit")
				switch fault.kind {
				case "head":
					expected = "0"
				case "history":
					id, expected, token, data = want[len(want)-1].ID, "0", "0", contents[0]
				}
				v, err := tr.Open(ctx, id)
				if err == nil {
					_, err = v.Lookup(name)
				}
				if !IsMetadataError(err) {
					t.Fatalf("read returned %v", err)
				}
				if _, err := tr.WriteContent(ctx, name, expected, token, false, bytes.NewReader(data)); !IsMetadataError(err) {
					t.Fatalf("write returned %v", err)
				}
				if mode == "damaged" {
					if err := restore(tr); !IsMetadataError(err) {
						t.Fatalf("existing damaged object was not rejected: %v", err)
					}
					// Preserve the original store and rebuild in isolation.
					tr.DB = copyStore(t, db, true)
				}
				if db.Puts != puts || db.Deletes != 0 {
					t.Fatal("failed operation modified the incident store")
				}
				verify(t, tr)
			})
		}
	}
	t.Run("payloads-only", func(t *testing.T) {
		db := copyStore(t, src.DB, true)
		tr := Tree{DB: db, Root: src.Root}
		key := tr.Key(payload)
		db.DeleteKeyRaw(key)
		puts := db.Puts
		if err := restore(tr); !errors.Is(err, Missing) || db.Puts != puts {
			t.Fatalf("incomplete payload set, writes %d, error %v", db.Puts-puts, err)
		}
		data, _, err := store.Read(ctx, src.DB, key)
		ok(t, err)
		ok(t, store.Save(ctx, db, key, data, ""))
		verify(t, tr)
	})
}
