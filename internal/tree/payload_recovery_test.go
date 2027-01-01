package tree

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/wolvever/packfs/internal/store"
)

// Two different published trees can leave identical payload bytes. Keep both
// uploads in the same order so even sorting by upload time would not help.
func TestPayloadOnlyRecovery(t *testing.T) {
	ctx := t.Context()
	archive := func(files map[string]string) []byte {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		for name, data := range files {
			f, err := z.Create(name)
			ok(t, err)
			_, err = io.WriteString(f, data)
			ok(t, err)
		}
		ok(t, z.Close())
		return b.Bytes()
	}
	old := archive(map[string]string{"index": "old", "retired": "deleted"})
	next := archive(map[string]string{"index": "new"})
	blob := []byte("plain file")
	chunk := bytes.Repeat([]byte("A"), maxChunk)

	publish := func(replace bool, repeats int) Tree {
		src := Tree{DB: store.Disk(t.TempDir()), Root: "project", Keep: 3}
		full := bytes.Repeat(chunk, repeats)
		x := putDiskFiles(t, &src, blob, full)
		r, err := x.recipe(verifyDiskFile(t, x, "/b", full))
		ok(t, err)
		if len(r.Blocks) != repeats || r.Blocks[0].Codec != "zstd" {
			t.Fatal("expected a repeated chunk")
		}
		first, err := src.WriteContent(ctx, "/site", x.ID, "", true, bytes.NewReader(old))
		ok(t, err)
		path := "/release.zip"
		if replace {
			path = "/site"
		}
		last, err := src.WriteContent(ctx, path, first.ID, "", replace, bytes.NewReader(next))
		ok(t, err)
		current, err := src.Open(ctx, last.ID)
		ok(t, err)
		if replace {
			verifyDiskFile(t, current, "/site/index", []byte("new"))
			if _, err := current.Lookup("/site/retired"); !errors.Is(err, Missing) {
				t.Fatal("replacement must remove the retired file")
			}
		} else {
			verifyDiskFile(t, current, "/site/index", []byte("old"))
			verifyDiskFile(t, current, "/site/retired", []byte("deleted"))
			verifyDiskFile(t, current, "/release.zip", next)
		}
		// An unbased ticket keeps the original staging part until GC.
		// Compare only the surviving payloads once that part is gone.
		var raw string
		ok(t, src.DB.Walk(ctx, src.Key("uploads/"), func(k string, _ time.Time) error {
			if strings.HasSuffix(k, "/1") {
				raw = k
			}
			return nil
		}))
		data, _, err := store.Read(ctx, src.DB, raw)
		ok(t, err)
		if !bytes.Equal(data, full) {
			t.Fatal("lost the unbased part before collection")
		}
		now := time.Now().Add(3 * Lifetime)
		_, err = src.Collect(ctx, now)
		ok(t, err)
		_, err = src.Collect(ctx, now.Add(25*time.Hour))
		ok(t, err)
		if _, _, err := store.Read(ctx, src.DB, raw); !errors.Is(err, Missing) {
			t.Fatal("kept an obsolete part after collection", err)
		}
		ok(t, src.CheckContent(ctx))
		return src
	}

	// Copy only surviving objects to an isolated store. Drop even upload
	// plans and .blocks recipes. Ignore opaque IDs when comparing stores.
	strip := func(src Tree) (*store.SimStore, map[string]int) {
		db := store.NewSimStore(61)
		hashes := map[string]int{}
		ok(t, src.DB.Walk(ctx, src.Key("uploads/"), func(k string, _ time.Time) error {
			if blocked(k) || strings.HasSuffix(k, "/plan") {
				return nil
			}
			b, _, err := store.Read(ctx, src.DB, k)
			ok(t, err)
			hashes[store.Hash(b)]++
			return store.Save(ctx, db, k, b, "")
		}))
		return db, hashes
	}
	src := publish(true, 2)
	db, before := strip(src)
	_, other := strip(publish(false, 3))
	if len(before) != 4 || !maps.Equal(before, other) {
		t.Fatal("expected the same two archives, plain file and compressed chunk")
	}
	lost := Tree{DB: db, Root: src.Root}
	writes := db.Puts
	if lost.Check(ctx) == nil || lost.BackupMetadata(ctx, io.Discard) == nil {
		t.Fatal("payloads do not establish a published revision")
	}

	out := t.TempDir()
	savePayloadCandidates(t, lost.DB, out)
	for _, want := range [][]byte{blob, old, next, chunk} {
		got, err := os.ReadFile(filepath.Join(out, store.Hash(want)))
		ok(t, err)
		if !bytes.Equal(got, want) {
			t.Fatal("wrong candidate bytes")
		}
	}
	if db.Puts != writes || db.Deletes != 0 {
		t.Fatal("recovery changed the surviving objects")
	}
}

// The only self-contained chunk in this fixture is a single Zstandard frame.
// The header gives its size. Only the lost recipe gives its repetition count.
func savePayloadCandidates(t *testing.T, db store.Store, out string) {
	t.Helper()
	save := func(b []byte) {
		ok(t, os.WriteFile(filepath.Join(out, store.Hash(b)), b, 0600))
	}
	ctx := t.Context()
	ok(t, db.Walk(ctx, "", func(k string, _ time.Time) error {
		b, _, err := store.Read(ctx, db, k)
		ok(t, err)
		save(b)
		var h zstd.Header
		if h.Decode(b) == nil && h.FrameContentSize <= maxChunk && singleZstdFrame(b, int(h.FrameContentSize)) {
			d := blockDecoder{raw: make([]byte, h.FrameContentSize)}
			ok(t, d.decodeZstd(b))
			d.zstd.Close()
			save(d.raw)
		}
		return nil
	}))
}
