package tree

import (
	"errors"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

// A missing or null size must not pass as an empty file.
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
