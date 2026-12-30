package tree

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

// Keep the old wire bytes independent of current Go types and field tags.
// The old block retained one receipt after its second receipt expired.
func TestLegacyHistorySnapshot(t *testing.T) {
	ctx := t.Context()
	tr := Tree{DB: store.Disk(t.TempDir()), Root: "legacy", Keep: 1}
	save := func(key, raw string) {
		ok(t, store.Save(ctx, tr.DB, tr.Key(key), []byte(raw), ""))
	}
	const prior = "11111111111111111111111111111111"
	const expired = "22222222222222222222222222222222"
	const current = "33333333333333333333333333333333"
	const history = "history/44444444444444444444444444444444"
	const page = "pages/55555555555555555555555555555555"
	const blob = "uploads/66666666666666666666666666666666/0"
	save("head", `{"History":[{"revision":"33333333333333333333333333333333","parent":"11111111111111111111111111111111","Token":"current","Hash":"current-input"}],"blocks":[{"Key":"history/44444444444444444444444444444444","IDs":"8a83660d6ba1","Tokens":"b4693afa64ea","Count":1}]}`)
	save(history, `[
		{"revision":"11111111111111111111111111111111","parent":"22222222222222222222222222222222","Token":"retry-legacy","Hash":"previous-input"},
		{"revision":"22222222222222222222222222222222","parent":"0","Token":"expired","Hash":"expired-input"}]`)
	save("views/"+current, `{"revision":"33333333333333333333333333333333","parent":"11111111111111111111111111111111","Pages":null}`)
	save("views/"+prior, `{"revision":"11111111111111111111111111111111","parent":"22222222222222222222222222222222","counts":{"Files":1,"Directories":0},"Pages":[{"Key":"pages/55555555555555555555555555555555","Max":"/doc"}]}`)
	save(page, `[{"path":"/doc","size":6,"sha256":"c49fea7425fa7f8699897a97c159c6690267d9003bb78c53fafa8fc15c325d84","Data":[{"Key":"uploads/66666666666666666666666666666666/0","Length":6}]}]`)
	save(blob, "legacy")
	check := func() *Tx {
		tx, err := tr.Open(ctx, "")
		ok(t, err)
		h, err := tx.History()
		ok(t, err)
		if len(h) != 2 || h[0].ID != current || h[1].ID != prior {
			t.Fatal(h)
		}
		r, err := tx.Check("0", "retry-legacy", "previous-input")
		ok(t, err)
		if r == nil || r.ID != prior {
			t.Fatal(r)
		}
		if _, err = tx.Check("", "retry-legacy", "changed-input"); !errors.Is(err, Conflict) {
			t.Fatal(err)
		}
		if _, err = tx.At(expired); !errors.Is(err, Missing) {
			t.Fatal(err)
		}
		if r, err = tx.Check("", "expired", "expired-input"); err != nil || r != nil {
			t.Fatal(r, err)
		}
		return tx
	}
	check()
	ref := packfs.Snapshot{Name: "legacy", Revision: prior}
	ok(t, tr.Snapshot(ctx, ref, false))
	tx := check()
	_, err := tx.Commit("another", "input")
	ok(t, err)
	collect := func() {
		now := time.Now()
		for _, age := range []time.Duration{4 * time.Hour, 48 * time.Hour} {
			_, err := tr.Collect(ctx, now.Add(age))
			ok(t, err)
		}
	}
	collect()
	tx, err = tr.Open(ctx, "")
	ok(t, err)
	if r, err := tx.Check("", "retry-legacy", "previous-input"); err != nil || r != nil {
		t.Fatal("snapshot retained a receipt", r, err)
	}
	ok(t, tx.Copy(packfs.Operation{Path: "/", To: "/", Revision: prior, Overwrite: true}, false))
	restored, err := tx.Commit("restore", "input")
	ok(t, err)
	ok(t, tr.Snapshot(ctx, ref, true))
	collect()
	tx, err = tr.Open(ctx, restored.ID)
	ok(t, err)
	if _, err = tx.At(prior); !errors.Is(err, Missing) {
		t.Fatal(err)
	}
	row, err := tx.Lookup("/doc")
	ok(t, err)
	var dst bytes.Buffer
	ok(t, tx.File(&dst, row))
	if dst.String() != "legacy" {
		t.Fatal(dst.String())
	}
}

func TestListingRequiresSize(t *testing.T) {
	ctx := t.Context()
	tr := Tree{DB: store.Disk(t.TempDir()), Root: "listing"}
	tx := &Tx{ctx: ctx, Tree: &tr}
	for _, row := range []string{`{"path":"/b"}`, `{"path":"/b","size":null}`, `{"path":"/b","size":0}`} {
		p := &Page{Key: "pages/" + ID(), Max: "/b"}
		raw := `[{"path":"/a-long-enough-for-both-rows","size":0},` + row + "]"
		ok(t, store.Save(ctx, tr.DB, tr.Key(p.Key), []byte(raw), ""))
		tx.Pages = []*Page{p}
		files, err := tx.Files("/", "", 2)
		if strings.Contains(row, `"size":0`) {
			if err != nil || len(files) != 2 {
				t.Fatal(files, err)
			}
		} else if !errors.Is(err, errMetadata) {
			t.Fatal(row, files, err)
		}
	}
}
