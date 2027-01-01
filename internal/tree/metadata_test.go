package tree

import (
	"errors"
	"fmt"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

// File and revision records also appear in HTTP responses. Check stored
// keys independently so a public API rename cannot silently alter storage.
func TestStoredFileAndRevisionFields(t *testing.T) {
	const id = "4da11b5c66e54b57ba684617a6c4d009"
	const record = `{"formatVersion":1,"history":{"recent":[{"revision":"4da11b5c66e54b57ba684617a6c4d009","parent":"0","createdAt":"2026-12-01T10:00:00Z"}]}}`
	h, err := decodeHead([]byte(record))
	ok(t, err)
	if len(h.History) != 1 || h.History[0].ID != id || h.History[0].Parent != "0" || string(encodeHead(h)) != record {
		t.Fatal("unexpected head encoding", string(encodeHead(h)))
	}
	file := Entry{File: packfs.File{Path: "/a", Size: 3, Digest: packfs.Hash([]byte("abc")), Executable: true}}
	const row = `{"path":"/a","size":3,"executable":true,"sha256":"ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"}`
	if got := string(JSON(file)); got != row {
		t.Fatal("unexpected file encoding", got)
	}
}

func TestMetadataHeadGuards(t *testing.T) {
	for _, raw := range [][]byte{encodeHead(Head{}), []byte(`{"formatVersion":1,"history":{"recent":[]},"extra":true}`)} {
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
		`{"formatVersion":1,"history":{"recent":[]},"candidates":"head"}`,
		`{"formatVersion":1,"history":{"recent":[]},"candidates":"gc/../head"}`,
		fmt.Sprintf(`{"formatVersion":1,"history":{"recent":[]},"snapshots":{"release":%q}}`, ID()),
	} {
		if _, err := decodeHead([]byte(bad)); !errors.Is(err, errMetadata) {
			t.Fatal("accepted", bad, err)
		}
	}
}

// A retired storage reference must stop maintenance before it can discard live data.
func TestRejectRetiredReferences(t *testing.T) {
	id := ID()
	key := "archives/arc-" + id + "/source.zip"
	v := View{Revision: packfs.Revision{ID: id}, Pages: []*Page{{Key: key + ".idx", Max: "/f", Length: 123}}}
	var decoded View
	if err := decodeView(encodeView(v), id, &decoded); !errors.Is(err, errMetadata) {
		t.Fatalf("accepted retired page reference: %v", err)
	}
	data := JSON([]Entry{{File: packfs.File{Path: "/f", Size: 1}, Data: []Segment{{Key: key, Length: 1}}}})
	if _, err := decodeEntries(data); !errors.Is(err, errMetadata) {
		t.Fatalf("accepted retired data reference: %v", err)
	}
	if metadataKey(key + ".idx") {
		t.Fatal("accepted retired backup entry")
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
	if decodeView([]byte(fmt.Sprintf(`{"revision":%q,"Pages":null}`, id)), id, &view) == nil {
		t.Fatal("unversioned view accepted")
	}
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

func TestSmallRevisionMetadata(t *testing.T) {
	id := ID()
	var pages []*Page
	for i := range 12 {
		pages = append(pages, &Page{
			Min: fmt.Sprintf("/src/%04d", i*64), Max: fmt.Sprintf("/src/%04d", i*64+63),
			Key: "pages/" + ID(),
		})
	}
	v := View{Revision: packfs.Revision{ID: id}, Pages: pages}
	raw, compressed := encodeViewBytes(v, false), encodeViewBytes(v, true)
	if len(raw) >= 4096 || len(compressed) >= len(raw) {
		t.Fatalf("small view bytes %d -> %d", len(raw), len(compressed))
	}
	for _, data := range [][]byte{raw, compressed} {
		var got View
		ok(t, decodeView(data, id, &got))
		if string(encodeViewBytes(got, false)) != string(raw) {
			t.Fatal("small view round trip changed page references")
		}
	}

	for _, keep := range []int{40, 512} {
		tr := Tree{Root: "test", DB: store.NewSimStore(42), Keep: keep}
		var first string
		for i := range 35 {
			tx, err := tr.Open(t.Context(), "")
			ok(t, err)
			rev, err := tx.Commit(fmt.Sprint(i), "request")
			ok(t, err)
			if i == 0 {
				first = rev.ID
			}
		}
		x, err := tr.Open(t.Context(), "")
		ok(t, err)
		if keep == 40 && len(x.Head.Blocks) != 0 || keep == 512 && len(x.Head.History) != 3 {
			t.Fatalf("keep %d: %d recent, %d blocks", keep, len(x.Head.History), len(x.Head.Blocks))
		}
		replay, err := x.Check("0", "0", "request")
		ok(t, err)
		if replay == nil || replay.ID != first {
			t.Fatal("missing receipt after rotation")
		}
		if keep == 512 {
			x.Head.Blocks[0].IDs = ""
			if _, err := x.At(first); !IsMetadataError(err) {
				t.Fatalf("truncated history index: %v", err)
			}
		}
	}
}

// Compare decoding costs without storage or cache effects.
func BenchmarkMetadata(b *testing.B) {
	var h Head
	id := ID()
	for range 32 {
		parent := ID()
		h.History = append(h.History, Receipt{Revision: packfs.Revision{ID: id, Parent: parent}, Token: ID(), Hash: packfs.Hash([]byte("operation"))})
		id = parent
	}
	v := View{Revision: h.History[0].Revision, Counts: &Counts{Files: packfs.MaxFiles}}
	for i := 0; i < packfs.MaxFiles; i += pageSize {
		p := &Page{Key: "pages/" + ID(), Min: fmt.Sprintf("/file%06d", i), Max: fmt.Sprintf("/file%06d", min(i+pageSize, packfs.MaxFiles)-1)}
		v.Pages = append(v.Pages, p)
	}
	for _, tc := range []struct {
		name string
		data []byte
		head bool
	}{
		{"head-v1", encodeHead(h), true},
		{"view-v2", encodeView(v), false},
		{"view-v2-compressed", encodeViewBytes(v, true), false},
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

func TestHistoryCheckVersion(t *testing.T) {
	ctx := t.Context()
	tr := Tree{DB: store.NewSimStore(3), Root: "app", Cache: NewCache(1 << 20)}
	x := Tx{Tree: &tr, ctx: ctx}
	rows := []Receipt{{}}
	rows[0].ID = ID()
	b := historyBlock{Key: "history/" + ID(), Count: 1}
	b.IDs, b.Tokens = historyHints(rows)
	ok(t, store.Save(ctx, tr.DB, tr.Key(b.Key), JSON(rows), ""))
	_, err := x.readBlock(ctx, b) // Warm a legacy block.
	ok(t, err)
	b.CheckVersion = 1
	if _, err := x.readBlock(ctx, b); !IsMetadataError(err) {
		t.Fatal("accepted cached receipt without required checksum")
	}
	b.CheckVersion++
	if b.valid() {
		t.Fatal("accepted unknown history check version")
	}
}

func TestPageDigestCache(t *testing.T) {
	ctx := t.Context()
	tr := Tree{DB: store.NewSimStore(2), Root: "project", GroupPages: true, Cache: NewCache(8 << 20)}
	tx, err := tr.Open(ctx, "")
	ok(t, err)
	for i := range 2 * pageSize {
		ok(t, tx.Set(Entry{File: packfs.File{Path: fmt.Sprintf("/x%04d", i), Digest: packfs.Hash(nil)}}))
	}
	_, err = tx.Commit("test", "hash")
	ok(t, err)
	tx, err = tr.Open(ctx, "")
	ok(t, err)
	if len(tx.Pages) != 2 || tx.Pages[1].Start == 0 {
		t.Fatal("expected grouped pages")
	}
	p := tx.Pages[1]
	if !validDigest(p.SHA256) {
		t.Fatal("missing digest")
	}
	_, err = tx.listPage(p)
	ok(t, err)
	ok(t, tx.load(p))
	// The same range can appear under a different view. The new
	// descriptor must still agree with the cached public and full rows.
	bad := &Page{Key: p.Key, Start: p.Start, Length: p.Length, Min: p.Min, Max: p.Max, SHA256: tx.Pages[0].SHA256}
	if _, err = tx.listPage(bad); !IsMetadataError(err) {
		t.Fatal("trusted cached listing", err)
	}
	if err = tx.load(bad); !IsMetadataError(err) {
		t.Fatal("trusted cached entries", err)
	}
}
