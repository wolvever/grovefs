package tree

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

func TestStaleContentReceipt(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(39)
	tr := Tree{DB: db, Root: "project", Keep: 64}
	write := func(base, token string) (string, error) {
		r, err := tr.WriteContent(ctx, "/file", base, token, false, strings.NewReader("data"))
		return r.ID, err
	}
	first, err := write("0", "seed")
	ok(t, err)
	second, err := write(first, "edit")
	ok(t, err)
	tip := second
	for i := 0; i <= 34; i++ {
		if i == 0 || i == 34 {
			reads, writes := db.Gets, db.Puts
			if _, err := write(first, "stale"); !errors.Is(err, Conflict) {
				t.Fatal(err)
			}
			if db.Gets-reads != 1 || db.Puts != writes {
				t.Errorf("wanted only one head GET, got %d GET, %d PUT", db.Gets-reads, db.Puts-writes)
			}
			got, err := write(first, "edit")
			ok(t, err)
			if got != second || db.Puts != writes {
				t.Fatal("failed to replay receipt", i)
			}
		}
		tip, err = write(tip, fmt.Sprint(i))
		ok(t, err)
	}
	// Even an archived receipt cannot acknowledge a damaged current view.
	ok(t, db.Delete(ctx, tr.Key("views/"+tip)))
	if _, err = write(first, "edit"); !IsMetadataError(err) {
		t.Fatal("ignored missing view", err)
	}
}

func BenchmarkStaleContent(b *testing.B) {
	for _, mode := range []string{"Cold", "Warm"} {
		b.Run(mode, func(b *testing.B) {
			tr := Tree{DB: store.NewSimStore(39), Root: "project", Keep: 64}
			if mode == "Warm" {
				tr.Cache = NewCache(4 << 20)
			}
			base := "0"
			for i := range 8 {
				v, err := tr.WriteContent(b.Context(), "/file", base, fmt.Sprint(i), false, strings.NewReader("data"))
				if err != nil {
					b.Fatal(err)
				}
				base = v.ID
			}
			stale := ID()
			for b.Loop() {
				if _, err := tr.WriteContent(b.Context(), "/file", stale, "new", false, strings.NewReader("data")); !errors.Is(err, Conflict) {
					b.Fatal(err)
				}
			}
		})
	}
}
