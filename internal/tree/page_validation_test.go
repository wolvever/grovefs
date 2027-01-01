package tree

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func TestCollectCorruptPage(t *testing.T) {
	for name, payload := range map[string]string{
		"null":                 "null",
		"empty":                "[]",
		"no size":              `[{"path":"/doc"}]`,
		"null size":            `[{"path":"/doc","size":null}]`,
		"negative size":        `[{"path":"/doc","size":-1}]`,
		"missing data":         `[{"path":"/doc","size":9}]`,
		"missing key":          `[{"path":"/doc","size":9,"Data":[{"Length":9}]}]`,
		"short data":           `[{"path":"/doc","size":9,"Data":[{"Key":"uploads/old/0","Length":2}]}]`,
		"parent key":           `[{"path":"/doc","size":9,"Data":[{"Key":"uploads/../head","Length":9}]}]`,
		"duplicate":            `[{"path":"/doc","size":0},{"path":"/doc","size":0}]`,
		"invalid path":         `[{"path":"/b/../a","size":0},{"path":"/doc","size":0}]`,
		"directory with bytes": `[{"path":"/doc","size":9,"directory":true,"Data":[{"Key":"uploads/old/0","Length":9}]}]`,
		"wrong count":          `[{"path":"/doc","size":0,"directory":true}]`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			tr := Tree{DB: store.Disk(t.TempDir()), Root: "data"}
			save := func(key string, data []byte) { ok(t, store.Save(ctx, tr.DB, tr.Key(key), data, "")) }
			id, key, candidate := ID(), "pages/"+ID(), "gc/"+ID()
			v := View{Revision: packfs.Revision{ID: id}, Pages: []*Page{{Key: key, Max: "/doc"}}, Counts: &Counts{Files: 1}}
			head := encodeHead(Head{History: []Receipt{{Revision: v.Revision}}, Candidates: candidate})
			save("head", head)
			save("views/"+id, encodeView(v))
			save(key, []byte(payload))
			// The old candidate would be deleted immediately if GC accepted the page.
			save("uploads/old/0", []byte("important"))
			save(candidate, JSON(map[string]time.Time{"uploads/old/0": time.Now()}))
			if n, e := tr.Collect(ctx, time.Now().Add(48*time.Hour)); n != 0 || !errors.Is(e, errMetadata) {
				t.Fatalf("deleted %d, got %v", n, e)
			}
			got, _, e := store.Read(ctx, tr.DB, tr.Key("head"))
			ok(t, e)
			if !bytes.Equal(head, got) {
				t.Fatal("published collector state")
			}
			_, _, e = store.Read(ctx, tr.DB, tr.Key("uploads/old/0"))
			ok(t, e)
		})
	}
}

func TestSharedPageBounds(t *testing.T) {
	ctx := t.Context()
	tr := Tree{DB: store.Disk(t.TempDir()), Root: "data", Cache: NewCache(1 << 20)}
	save := func(key string, data []byte) { ok(t, store.Save(ctx, tr.DB, tr.Key(key), data, "")) }
	key := "pages/" + ID()
	// A legacy page can be unsorted and omit the lower bound.
	save(key, []byte(`[{"path":"/z","size":0},{"path":"/a","size":0}]`))
	var h Head
	id := ID()
	for _, p := range []*Page{{Key: key, Max: "/z"}, {Key: key, Min: "/b", Max: "/z"}, {Key: key, Min: "/a", Max: "/y"}} {
		r := packfs.Revision{ID: id, Parent: ID()}
		id = r.Parent
		h.History = append(h.History, Receipt{Revision: r})
		save("views/"+r.ID, encodeView(View{Revision: r, Pages: []*Page{p}}))
	}
	save("head", encodeHead(h))
	tx, err := tr.Open(ctx, "")
	ok(t, err)
	_, err = tx.Files("/", "", 2)
	ok(t, err)
	_, err = tx.Lookup("/a")
	ok(t, err)
	ok(t, tx.Erase("/z"))
	if rows, e := tx.Scan("/", "", 0); e != nil || len(rows) != 1 {
		t.Fatal(rows, e)
	}
	for _, r := range h.History[1:] {
		bad, e := tx.At(r.ID)
		ok(t, e)
		if _, e = bad.Files("/", "", 2); !errors.Is(e, errMetadata) {
			t.Fatal("cached listing ignored descriptor", e)
		}
		for range 2 {
			if _, e = bad.Lookup("/a"); !errors.Is(e, errMetadata) {
				t.Fatal("cached page ignored descriptor", e)
			}
		}
	}
	if _, e := tr.Collect(ctx, time.Now()); !errors.Is(e, errMetadata) {
		t.Fatal("collector skipped contradictory reference", e)
	}
}
