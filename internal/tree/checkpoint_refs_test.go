package tree

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// Omit the member and its manifest entry. Every remaining digest and the
// link to the full archive still match. Only the retained graph is broken.
func omitCheckpointMember(t *testing.T, src *io.SectionReader, key string) *io.SectionReader {
	t.Helper()
	z, err := zip.NewReader(src, src.Size())
	ok(t, err)
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for _, f := range z.File {
		switch f.Name {
		case key:
			continue
		case manifestName:
			r, err := f.Open()
			ok(t, err)
			var m backupManifest
			ok(t, json.NewDecoder(r).Decode(&m))
			ok(t, r.Close())
			if m.Digests[key] == "" {
				t.Fatal("expected checkpoint member", key)
			}
			delete(m.Digests, key)
			dst, err := w.Create(manifestName)
			ok(t, err)
			_, err = dst.Write(JSON(m))
			ok(t, err)
		default:
			ok(t, w.Copy(f))
		}
	}
	ok(t, w.Close())
	return io.NewSectionReader(bytes.NewReader(out.Bytes()), 0, int64(out.Len()))
}

func TestCheckpointReferences(t *testing.T) {
	ctx := t.Context()
	db, src := store.NewSimStore(41), store.NewSimStore(42)
	raw := storedSource(t, "seed")
	sum := api.Hash(raw)
	ok(t, store.Save(ctx, src, "seed.zip", raw, ""))
	tr := Tree{DB: db, Root: "project", Keep: 41, Cache: NewCache(2 << 20), ChunkCloud: true,
		SourceDB: src, SourceZIPs: map[string]string{sum: "seed.zip"}}
	_, err := tr.LinkZIP(ctx, "0", sum)
	ok(t, err)
	save := func(base *io.SectionReader) *io.SectionReader {
		var buf bytes.Buffer
		ok(t, tr.BackupMetadataSince(ctx, &buf, base))
		return io.NewSectionReader(bytes.NewReader(buf.Bytes()), 0, int64(buf.Len()))
	}
	base := save(nil)
	data := bytes.Repeat([]byte("a"), 2<<20)
	old := putDiskFiles(t, &tr, data)
	recipe := verifyDiskFile(t, old, "/a", data)
	if !blocked(recipe) {
		t.Fatal("expected a chunk recipe")
	}
	_, err = tr.WriteContent(ctx, "/a", old.ID, "new", false, bytes.NewReader([]byte("new")))
	ok(t, err)
	commit := func() {
		x, err := tr.Open(ctx, "")
		ok(t, err)
		_, err = x.Commit(ID(), "edit")
		ok(t, err)
	}
	for range historyEntries {
		commit()
	}
	// The old view is reachable only through a history block. Its page
	// and recipe remain available in the live root and the warm cache.
	for _, b := range []*io.SectionReader{nil, base} {
		top := save(b)
		gets, puts, source := db.Gets, db.Puts, src.Gets
		_, same, err := tr.Checkpoint(ctx, top, b)
		ok(t, err)
		if !same || db.Gets != gets+1 || db.Puts != puts || src.Gets != source {
			t.Fatal("expected only a live head read")
		}
		for _, key := range []string{"views/" + old.ID, old.Pages[0].Key, recipe} {
			bad := omitCheckpointMember(t, top, key)
			if _, _, err = tr.Checkpoint(ctx, bad, b); !IsMetadataError(err) {
				t.Errorf("accepted missing %q with base=%v: %v", key, b != nil, err)
			}
		}
	}
	// The old source view can expire from the retained set. The complete
	// base still contains that view and must remain usable for the delta.
	for range 7 {
		commit()
	}
	top := save(base)
	_, same, err := tr.Checkpoint(ctx, top, base)
	ok(t, err)
	if !same {
		t.Fatal("wrong retained checkpoint")
	}
}

// A replacement history block has valid row checks, IDs and parents but
// changes a retained request hash. It must not displace the independent copy.
func TestCheckpointRotatedReceipt(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(43)
	tr := Tree{DB: db, Root: "project"}
	commit := func() {
		x, err := tr.Open(ctx, "")
		ok(t, err)
		_, err = x.Commit(ID(), "edit")
		ok(t, err)
	}
	for range historyEntries + 3 {
		commit()
	}
	var buf bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &buf))
	saved := io.NewSectionReader(bytes.NewReader(buf.Bytes()), 0, int64(buf.Len()))
	commit()
	_, same, err := tr.Checkpoint(ctx, saved, nil)
	ok(t, err)
	if same {
		t.Fatal("expected a newer revision")
	}
	x, err := tr.Open(ctx, "")
	ok(t, err)
	block := &x.Head.Blocks[0]
	receipts, err := x.readBlock(ctx, *block)
	ok(t, err)
	raw, _, err := store.Read(ctx, db, x.Key(block.Key))
	ok(t, err)
	receipts[0].Hash = "swap"
	encode := func(key string) []byte {
		var rows []json.RawMessage
		for _, r := range receipts {
			rows = append(rows, checkedRecord(key, JSON(r)))
		}
		return JSON(rows)
	}
	change := encode(block.Key)
	block.Key = "history/" + ID()
	ok(t, store.Save(ctx, db, x.Key(block.Key), encode(block.Key), ""))
	ok(t, store.Save(ctx, db, x.Key("head"), storedHead(x.Head), x.tag))
	ok(t, tr.Check(ctx))
	if _, _, err := tr.Checkpoint(ctx, saved, nil); !IsMetadataError(err) {
		t.Fatal("accepted a replacement history block with changed receipts", err)
	}

	// The first read matches the manifest. A second read presents the
	// changed receipt under the old key with a valid row checksum.
	off := bytes.Index(buf.Bytes(), raw)
	if off < 0 || len(raw) != len(change) {
		t.Fatal("invalid history fixture")
	}
	changing := &changingArchive{Reader: bytes.NewReader(buf.Bytes()), offset: int64(off), change: change}
	if _, _, err := tr.Checkpoint(ctx, io.NewSectionReader(changing, 0, changing.Size()), nil); !IsMetadataError(err) || changing.reads < 2 {
		t.Fatal("accepted history changed after verification", err, changing.reads)
	}
}
