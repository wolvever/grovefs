package tree

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

type pageRanges struct {
	store.Store
	reads [][2]int64
}

func (s *pageRanges) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if strings.Contains(key, "/pages/") {
		s.reads = append(s.reads, [2]int64{off, n})
	}
	return s.Store.Get(ctx, key, off, n)
}

// Only adjacent ranges of the same object belong in one GET. A valid
// replacement for the second frame must still fail its own checksum.
func TestRestorePageRanges(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(66)
	meter := &pageRanges{Store: db}
	tr := Tree{DB: meter, Root: "app", Cache: NewCache(2 << 20)}
	id, key := ID(), "pages/"+ID()
	v := View{Revision: api.Revision{ID: id}, Counts: &Counts{Files: 3}}
	var data bytes.Buffer
	data.WriteString("prefix")
	for _, name := range []string{"/a", "/b", "/c"} {
		if name == "/c" {
			data.WriteString("unused")
		}
		row := []byte(`[{"path":"` + name + `","size":0}]`)
		v.Pages = append(v.Pages, &Page{Min: name, Max: name, Key: key, Start: int64(data.Len()), Length: int64(len(row)), SHA256: api.Hash(row)})
		data.Write(row)
	}
	data.WriteString("suffix")
	save := func(k string, b []byte) { ok(t, store.Save(ctx, db, tr.Key(k), b, "")) }
	save(key, data.Bytes())
	save("views/"+id, encodeViewBytes(v, true))
	save("head", storedHead(Head{History: []Receipt{{Revision: v.Revision}}}))
	x, err := tr.Open(ctx, id)
	ok(t, err)
	_, err = x.restoreSource(id)
	ok(t, err)
	a, b, c := v.Pages[0], v.Pages[1], v.Pages[2]
	if len(meter.reads) != 2 || meter.reads[0] != [2]int64{a.Start, a.Length + b.Length} || meter.reads[1] != [2]int64{c.Start, c.Length} {
		t.Fatalf("unexpected restore ranges: %v", meter.reads)
	}
	_, tag, err := store.Read(ctx, db, tr.Key(key))
	ok(t, err)
	changed := bytes.Replace(data.Bytes(), []byte(`"/b","size"`), []byte(`"/b","Size"`), 1)
	ok(t, store.Save(ctx, db, tr.Key(key), changed, tag))
	puts := db.Puts
	if _, err = x.restoreSource(id); !IsMetadataError(err) || db.Puts != puts {
		t.Fatalf("accepted changed frame: %v", err)
	}
}
