package tree

import (
	"errors"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

func TestLegacyListingIntegrity(t *testing.T) {
	for name, raw := range map[string]string{
		"unbound source":  `[{"path":"/doc","size":9,"Data":[{"Key":"sources/` + strings.Repeat("a", 64) + `","Offset":1,"Length":9,"packBytes":10}]}]`,
		"missing segment": `[{"path":"/doc","size":9}]`,
		"short segment":   `[{"path":"/doc","size":9,"Data":[{"Key":"uploads/old/0","Length":8}]}]`,
		"empty with data": `[{"path":"/doc","size":0,"Data":[{"Key":"uploads/old/0","Length":5}]}]`,
		"last size null":  `[{"path":"/doc","size":0,"size":null}]`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			tr := Tree{DB: store.NewSimStore(44), Root: "legacy", Cache: NewCache(1 << 20)}
			p := &Page{Key: "pages/" + ID(), Max: "/doc"}
			ok(t, store.Save(ctx, tr.DB, tr.Key(p.Key), []byte(raw), ""))
			tx := &Tx{Tree: &tr, ctx: ctx}
			tx.Pages = []*Page{p}
			empty := &Tx{Tree: &tr, ctx: ctx}
			for range 2 {
				if files, err := tx.Files("/", "", 2); !errors.Is(err, errMetadata) {
					t.Errorf("list: %v, %v", files, err)
				}
				if added, err := tx.Diff(empty, "/"); !errors.Is(err, errMetadata) {
					t.Errorf("add: %v, %v", added, err)
				}
				if removed, err := empty.Diff(tx, "/"); !errors.Is(err, errMetadata) {
					t.Errorf("remove: %v, %v", removed, err)
				}
				if _, err := tx.Lookup("/doc"); !errors.Is(err, errMetadata) {
					t.Errorf("lookup: %v", err)
				}
			}
		})
	}
}

func TestLegacyListingGroupedPages(t *testing.T) {
	ctx := t.Context()
	db := &countPageReads{Store: store.NewSimStore(44)}
	tr := Tree{DB: db, Root: "legacy", Cache: NewCache(1 << 20)}
	// Old pages may omit digests and Min, and rows may be unordered.
	const first = `[{"path":"/b","size":9,"Data":[{"Key":"uploads/old/0","Length":9}]},{"path":"/a","size":0}]`
	const second = `[{"path":"/c","size":0}]`
	key := "pages/" + ID()
	ok(t, store.Save(ctx, db, tr.Key(key), []byte(first+second), ""))
	tx := &Tx{Tree: &tr, ctx: ctx}
	tx.Pages = []*Page{
		{Key: key, Max: "/b", Length: int64(len(first))},
		{Key: key, Max: "/c", Start: int64(len(first)), Length: int64(len(second))},
	}
	files, err := tx.Files("/", "", 3)
	ok(t, err)
	if len(files) != 3 || files[0].Path != "/a" || files[1].Path != "/b" || files[2].Path != "/c" {
		t.Fatal(files)
	}
	delta, err := tx.Diff(&Tx{Tree: &tr, ctx: ctx}, "/")
	ok(t, err)
	if len(delta.Files) != 3 || delta.Files[1] != files[1] {
		t.Fatal(delta)
	}
	v, err := tx.Lookup("/b")
	ok(t, err)
	if v.File != files[1] || len(v.Data) != 1 || db.gets.Load() != 1 {
		t.Fatal(v, db.gets.Load())
	}
}

// The same legacy leaf can be valid in one view and overlap its
// predecessor in another. Check the view's bounds even on cache hits.
func TestLegacyPageOverlap(t *testing.T) {
	ctx := t.Context()
	db := &countPageReads{Store: store.NewSimStore(44)}
	tr := Tree{DB: db, Root: "legacy", Cache: NewCache(1 << 20)}
	key := "pages/" + ID()
	ok(t, store.Save(ctx, db, tr.Key(key), []byte(`[{"path":"/z","size":0},{"path":"/b","size":0}]`), ""))
	view := func(prev string) *Tx {
		first := "pages/" + ID()
		ok(t, store.Save(ctx, db, tr.Key(first), []byte(`[{"path":"`+prev+`","size":0}]`), ""))
		tx := &Tx{Tree: &tr, ctx: ctx}
		tx.Pages = []*Page{{Key: first, Max: prev}, {Key: key, Max: "/z"}}
		tx.Counts = &Counts{Files: 3}
		return tx
	}
	valid := view("/a")
	files, err := valid.Files("/", "/a", 1)
	ok(t, err)
	if len(files) != 1 || files[0].Path != "/b" {
		t.Fatal(files)
	}
	_, err = valid.Lookup("/z")
	ok(t, err)
	for _, prev := range []string{"/b", "/c"} {
		tx := view(prev)
		if _, err := tx.Files("/", prev, 1); !IsMetadataError(err) {
			t.Errorf("list after %s: %v", prev, err)
		}
		if _, err := tx.Diff(&Tx{Tree: &tr, ctx: ctx}, "/z"); !IsMetadataError(err) {
			t.Errorf("diff after %s: %v", prev, err)
		}
		if _, err := tx.Diff(valid, "/z"); !IsMetadataError(err) {
			t.Errorf("shared leaf after %s: %v", prev, err)
		}
		if _, err := valid.Diff(tx, "/z"); !IsMetadataError(err) {
			t.Errorf("reverse shared leaf after %s: %v", prev, err)
		}
		if _, err := tx.Scan("/", prev, 1); !IsMetadataError(err) {
			t.Errorf("scan after %s: %v", prev, err)
		}
		if _, err := tx.Lookup("/z"); !IsMetadataError(err) {
			t.Errorf("lookup after %s: %v", prev, err)
		}
		if err := tx.Erase("/z"); !IsMetadataError(err) {
			t.Errorf("erase after %s: %v", prev, err)
		}
	}
	if db.gets.Load() != 1 {
		t.Fatalf("read %d pages, want only the last leaf", db.gets.Load())
	}
}
