package tree

import (
	"bytes"
	"strings"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func retryChain(t testing.TB, extra int) (*Tree, *store.SimStore, func() (api.Revision, error), api.Revision) {
	t.Helper()
	db := store.NewSimStore(43)
	tr := &Tree{DB: db, Root: "app", Cache: NewCache(4 << 20)}
	write := func() (api.Revision, error) {
		return tr.WriteContent(t.Context(), "/data", "0", "first", false, strings.NewReader("data"))
	}
	first, err := write()
	if err != nil {
		t.Fatal(err)
	}
	for range extra {
		x, err := tr.Open(t.Context(), "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = x.Commit(ID(), "next"); err != nil {
			t.Fatal(err)
		}
	}
	return tr, db, write, first
}

// Warm every positive retry result. An intact cached object must not hide
// a same-size change, a replacement with a valid check or a different head.
func TestRetryStoredBytes(t *testing.T) {
	ctx := t.Context()
	tr, db, retry, first := retryChain(t, historyEntries+5)
	x, err := tr.Open(ctx, "")
	ok(t, err)
	_, err = x.History()
	ok(t, err)
	check := func() {
		t.Helper()
		n, p := db.Gets, db.Puts
		got, err := retry()
		if err != nil || got != first || db.Gets-n != 4 || db.Puts != p {
			t.Fatalf("retry returned %v, %v after %d GETs", got, err, db.Gets-n)
		}
	}
	check()
	check()
	for _, name := range []string{"views/" + first.ID, "views/" + x.ID, x.Head.Blocks[0].Key} {
		key := tr.Key(name)
		raw, _, err := store.Read(ctx, db, key)
		ok(t, err)
		replacement := bytes.Replace(raw, []byte(first.ID), []byte(ID()), 1)
		if bytes.Equal(replacement, raw) {
			replacement = bytes.Clone(raw)
			replacement[0] ^= 1
		}
		bad := [][]byte{replacement}
		if name == "views/"+first.ID {
			old, err := tr.Open(ctx, first.ID)
			ok(t, err)
			old.Parent = ID()
			bad = append(bad, encodeViewBytes(old.View, false))
		}
		for _, data := range bad {
			ok(t, db.Delete(ctx, key))
			ok(t, store.Save(ctx, db, key, data, ""))
			puts := db.Puts
			if got, err := retry(); !IsMetadataError(err) || got.ID != "" || db.Puts != puts {
				t.Fatalf("accepted changed %s: %v", name, err)
			}
			ok(t, db.Delete(ctx, key))
			ok(t, store.Save(ctx, db, key, raw, ""))
			check()
		}
	}
}

func BenchmarkRetryBytes(b *testing.B) {
	for _, tc := range []struct {
		name        string
		extra, gets int
	}{{"Current", 0, 2}, {"Older", 1, 3}, {"Archived", historyEntries + 5, 4}} {
		b.Run(tc.name, func(b *testing.B) {
			_, db, retry, first := retryChain(b, tc.extra)
			if got, err := retry(); err != nil || got != first {
				b.Fatal("wrong first retry", err)
			}
			n, p := db.Gets, db.Puts
			for b.Loop() {
				if got, err := retry(); err != nil || got != first {
					b.Fatal("wrong revision", err)
				}
			}
			if db.Gets-n != int64(b.N*tc.gets) || db.Puts != p {
				b.Fatal("wrong store cost")
			}
			b.ReportMetric(float64(tc.gets), "GET/op")
		})
	}
}
