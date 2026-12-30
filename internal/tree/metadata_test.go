package tree

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func TestMetadataLegacyUpgrade(t *testing.T) {
	ctx := t.Context()
	tr := &Tree{DB: store.Disk(t.TempDir()), Root: "compat", Keep: 16}
	id, key := ID(), "pages/"+ID()
	save := func(name, raw string) { ok(t, store.Save(ctx, tr.DB, tr.Key(name), []byte(raw), "")) }
	save("head", fmt.Sprintf(`{"History":[{"revision":%q,"Token":"token","Hash":"hash"}]}`, id))
	save("views/"+id, fmt.Sprintf(`{"revision":%q,"Pages":[{"Key":%q,"Max":"/old"}]}`, id, key))
	save(key, `[{"path":"/old","size":0}]`)
	tx, err := tr.Open(ctx, "")
	ok(t, err)
	if got, e := tx.Check("", "token", "hash"); e != nil || got == nil || got.ID != id {
		t.Fatal(got, e)
	}
	ok(t, tx.Set(Entry{File: packfs.File{Path: "/new"}}))
	rev, err := tx.Commit("next", "")
	ok(t, err)
	raw, _, err := store.Read(ctx, tr.DB, tr.Key("head"))
	ok(t, err)
	var old struct{ History []Receipt }
	if json.Unmarshal(raw, &old) == nil {
		t.Fatal("legacy maintenance can silently ignore snapshots")
	}
	for revision, want := range map[string]int{id: 1, rev.ID: 2} {
		x, e := tr.Open(ctx, revision)
		ok(t, e)
		rows, e := x.Files("/", "", 10)
		ok(t, e)
		if len(rows) != want {
			t.Fatal(len(rows), want)
		}
	}
}

func TestMetadataHeadGuards(t *testing.T) {
	for _, raw := range [][]byte{[]byte(`{"History":null}`), encodeHead(Head{}), []byte(`{"formatVersion":1,"history":{"recent":[]},"extra":true}`)} {
		if _, err := decodeHead(raw); err != nil {
			t.Fatal(err, string(raw))
		}
	}
	for _, bad := range []string{
		`{}`,
		`{"formatVersion":2,"history":{"recent":[]}}`,
		`{"formatVersion":1,"history":{}}`,
		`{"formatVersion":1,"history":{"recent":null}}`,
		`{"History":[{"revision":"broken"}]}`,
		`{"History":null,"Candidates":"head"}`,
		`{"History":null,"Candidates":"gc/../head"}`,
		`{"formatVersion":1,"history":{"recent":[]},"snapshots":{"lost":"bad"}}`,
	} {
		if _, err := decodeHead([]byte(bad)); !errors.Is(err, errMetadata) {
			t.Fatal("accepted", bad, err)
		}
	}
}

func TestMetadataViewGuards(t *testing.T) {
	id := ID()
	var view View
	valid := encodeView(View{Revision: packfs.Revision{ID: id}})
	ok(t, decodeView(valid, id, &view))
	if view.FormatVersion != viewVersion {
		t.Fatalf("got view formatVersion %d, want %d", view.FormatVersion, viewVersion)
	}
	ok(t, decodeView([]byte(fmt.Sprintf(`{"revision":%q,"Pages":null}`, id)), id, &view))
	ok(t, decodeView([]byte(fmt.Sprintf(`{"revision":%q,"pages":[],"formatVersion":1}`, id)), id, &view))

	// PFZ1-compressed v2 view >= 4 KiB must decode, whereas v1 inside PFZ1 must fail.
	var bigPages []*Page
	for i := range 64 {
		bigPages = append(bigPages, &Page{
			Key: "pages/" + ID(),
			Min: fmt.Sprintf("/f%04d", i*10),
			Max: fmt.Sprintf("/f%04d", i*10+9),
		})
	}
	compressedV2 := encodeViewBytes(View{Revision: packfs.Revision{ID: id}, Pages: bigPages, RecentEdits: []int{1, 3}}, true)
	ok(t, decodeView(compressedV2, id, &view))
	v1Raw := encodePage(JSON(View{FormatVersion: 1, Revision: packfs.Revision{ID: id}, Pages: bigPages}))
	if string(v1Raw[:4]) != pageMagic {
		t.Fatalf("expected PFZ1 prefix, got %q", v1Raw[:4])
	}
	if err := decodeView(v1Raw, id, &view); !errors.Is(err, errMetadata) {
		t.Fatalf("accepted PFZ1-compressed v1 view: %v", err)
	}

	for _, bad := range []string{
		`"pages":[],"formatVersion":3`,
		`"pages":[],"formatVersion":1,"recentEdits":[1]`,
		`"formatVersion":1`,
		`"formatVersion":2`,
		`"pages":null,"formatVersion":1`,
		`"pages":null,"formatVersion":2`,
		`"pages":[],"formatVersion":1,"counts":{"files":1}`,
		`"pages":[null]`,
		`"pages":[{"key":"head","max":"/a"}]`,
		fmt.Sprintf(`"pages":[{"key":"pages/%s","min":"/b","max":"/a"}]`, ID()),
		fmt.Sprintf(`"pages":[{"key":"pages/%s","max":"/a","start":9223372036854775807,"length":2}]`, ID()),
	} {
		raw := []byte(fmt.Sprintf(`{"revision":%q,%s}`, id, bad))
		if err := decodeView(raw, id, &view); !errors.Is(err, errMetadata) {
			t.Fatal("accepted", bad, err)
		}
	}
}

func TestMetadataHistoryContents(t *testing.T) {
	ctx := t.Context()
	tr := &Tree{DB: store.Disk(t.TempDir()), Root: "history"}
	for _, id := range []string{ID(), "broken"} {
		block := historyBlock{Key: "history/" + ID(), IDs: packfs.Hash([]byte(id))[:6], Tokens: packfs.Hash(nil)[:6], Count: 1}
		raw := JSON([]Receipt{{Revision: packfs.Revision{ID: id}}})
		ok(t, store.Save(ctx, tr.DB, tr.Key(block.Key), raw, ""))
		tx := &Tx{ctx: ctx, Tree: tr, Head: Head{Blocks: []historyBlock{block}}}
		records, err := tx.History()
		if id == "broken" {
			if !errors.Is(err, errMetadata) {
				t.Fatal(records, err)
			}
		} else {
			ok(t, err)
			if len(records) != 1 || records[0].ID != id {
				t.Fatal(records)
			}
		}
	}
}

// Compare old and current wire records on one reader. Exclude I/O and
// caches so key checks, JSON parsing and allocations stay visible.
func BenchmarkMetadata(b *testing.B) {
	var h Head
	for range 32 {
		h.History = append(h.History, Receipt{Revision: packfs.Revision{ID: ID()}, Token: ID(), Hash: packfs.Hash([]byte("operation"))})
	}
	v := View{Revision: h.History[0].Revision, Counts: &Counts{Files: packfs.MaxFiles}}
	type legacyPage struct{ Max, Key string }
	legacy := struct {
		packfs.Revision
		Counts *Counts
		Pages  []legacyPage
	}{Revision: v.Revision, Counts: v.Counts}
	for i := 0; i < packfs.MaxFiles; i += pageSize {
		p := &Page{Key: "pages/" + ID(), Min: fmt.Sprintf("/file%06d", i), Max: fmt.Sprintf("/file%06d", min(i+pageSize, packfs.MaxFiles)-1)}
		v.Pages = append(v.Pages, p)
		legacy.Pages = append(legacy.Pages, legacyPage{p.Max, p.Key})
	}
	for _, tc := range []struct {
		name string
		data []byte
		head bool
	}{
		{"head-legacy", JSON(h), true}, {"head-v1", encodeHead(h), true},
		{"view-legacy", JSON(legacy), false}, {"view-v1", encodeView(v), false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if tc.head {
					decoded, e := decodeHead(tc.data)
					if e != nil || len(decoded.History) != len(h.History) {
						b.Fatal(e)
					}
				} else {
					var decoded View
					if e := decodeView(tc.data, v.ID, &decoded); e != nil || len(decoded.Pages) != len(v.Pages) {
						b.Fatal(e)
					}
				}
			}
			b.ReportMetric(float64(len(tc.data)), "record-bytes")
		})
	}
}
