package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/klauspost/compress/zstd"
	"github.com/wolvever/packfs/internal/store"
)

func TestSalvage(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(5)
	tr := Tree{DB: db, Root: "root"}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, text := range []string{"old", "new", "bad", "old"} {
		w, err := z.CreateHeader(&zip.FileHeader{Name: "same", Method: zip.Store})
		ok(t, err)
		_, err = io.WriteString(w, text)
		ok(t, err)
	}
	_, err := z.Create("../escape")
	ok(t, err)
	ok(t, z.Close())
	pack := bytes.Replace(b.Bytes(), []byte("bad"), []byte("BAD"), 1)
	enc, err := zstd.NewWriter(nil, zstd.WithSingleSegment(true))
	ok(t, err)
	frame := enc.EncodeAll(bytes.Repeat([]byte("z"), 1024), nil)
	enc.Close()
	frames := bytes.Repeat(frame, 2)
	corrupt := bytes.Clone(frames)
	corrupt[len(corrupt)-1] ^= 1     // second frame checksum
	truncated := pack[:len(pack)-22] // no end of central directory
	prefix := tr.Key("uploads/" + ID() + "/")
	for key, data := range map[string][]byte{
		"0": pack, "1.blob": []byte("blob"), "2": frames, "3": frames[:len(frames)-1],
		"4": corrupt, "5": truncated, "plan": []byte("plan"), ID() + ".blocks": []byte("recipe"),
	} {
		ok(t, store.Save(ctx, db, prefix+key, data, ""))
	}
	ok(t, store.Save(ctx, db, "other/uploads/"+ID()+"/0", []byte("unrelated"), ""))
	before := db.Puts
	dir := filepath.Join(t.TempDir(), "new")
	ok(t, tr.Salvage(ctx, dir))
	if db.Gets != 6 || db.Puts != before || db.Deletes != 0 {
		t.Fatal("unexpected object access", db.Gets)
	}
	if !errors.Is(tr.Salvage(ctx, dir), os.ErrExist) {
		t.Fatal("must refuse existing destination")
	}
	inventory, err := os.ReadFile(filepath.Join(dir, "inventory.jsonl"))
	ok(t, err)
	var same int
	skipped := make(map[string]int)
	for _, line := range bytes.Split(bytes.TrimSpace(inventory), []byte("\n")) {
		var row struct{ Hint, Skipped, SHA256 string }
		ok(t, json.Unmarshal(line, &row))
		if row.Hint == "same" && row.SHA256 != "" {
			same++
		}
		if row.Skipped != "" {
			if row.SHA256 != "" {
				t.Fatal("damaged content accepted", row)
			}
			skipped[row.Skipped]++
		}
	}
	want := map[string]int{"damaged member": 1, "unsupported member": 1, "invalid frame sequence": 2, "unreadable ZIP": 1}
	if same != 3 || !maps.Equal(skipped, want) {
		t.Fatal(string(inventory))
	}
	for _, data := range [][]byte{pack, corrupt, truncated, []byte("blob"), []byte("old"), []byte("new"), bytes.Repeat([]byte("z"), 2048)} {
		got, e := os.ReadFile(filepath.Join(dir, "by-sha256", store.Hash(data)))
		ok(t, e)
		if !bytes.Equal(got, data) {
			t.Fatal("wrong candidate")
		}
	}
	entries, err := os.ReadDir(filepath.Join(dir, "by-sha256"))
	ok(t, err)
	if len(entries) != 9 {
		t.Fatal("unexpected candidate count", len(entries))
	}
}

func TestSalvageDisk(t *testing.T) {
	d := t.TempDir()
	tr := Tree{DB: store.Disk(d), Root: "root"}
	ctx := t.Context()
	if tr.CheckOutputDir(d) == nil {
		t.Fatal("store overlap")
	}
	prefix := tr.Key("uploads/" + ID() + "/")
	ok(t, store.Save(ctx, tr.DB, prefix+"0", []byte("plain"), ""))
	ok(t, tr.Salvage(ctx, filepath.Join(t.TempDir(), "clean")))
	if err := tr.Salvage(ctx, filepath.Join(d, "output")); err == nil {
		t.Fatal("write to disk store")
	}
	if _, err := os.Stat(filepath.Join(d, "output")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(d, link); err != nil {
		t.Skip(err)
	}
	if tr.CheckOutputDir(link) == nil {
		t.Fatal("store alias")
	}
	ok(t, os.Symlink(filepath.Join(d, prefix, "0"), filepath.Join(d, prefix, "1")))
	ok(t, os.Symlink(filepath.Join(d, "root"), filepath.Join(d, "alias")))
	alias := Tree{DB: tr.DB, Root: "alias"}
	if err := alias.Salvage(ctx, filepath.Join(t.TempDir(), "new")); err == nil {
		t.Fatal("followed root alias")
	}
	target := filepath.Join(t.TempDir(), "outside")
	if err := tr.Salvage(ctx, target); err == nil || !strings.Contains(err.Error(), "regular") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(target, "inventory.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("incomplete inventory published")
	}
}

type interruptedSalvage struct {
	store.Store
	fail string
}

func (s interruptedSalvage) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if key == s.fail {
		r := io.MultiReader(strings.NewReader("part"), iotest.ErrReader(io.ErrUnexpectedEOF))
		return io.NopCloser(r), "", nil
	}
	return s.Store.Get(ctx, key, off, n)
}

func TestSalvageInterruptedGET(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(1)
	tr := Tree{DB: db, Root: "root"}
	prefix := tr.Key("uploads/" + ID() + "/")
	first, second := []byte("complete"), []byte("part two")
	ok(t, store.Save(ctx, db, prefix+"0", first, ""))
	ok(t, store.Save(ctx, db, prefix+"1", second, ""))
	tr.DB = interruptedSalvage{db, prefix + "1"}
	dir := filepath.Join(t.TempDir(), "interrupted")
	if err := tr.Salvage(ctx, dir); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("expected a failed download", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "inventory.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("incomplete inventory published", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "inventory.partial"))
	ok(t, err)
	var row salvageRow
	ok(t, json.Unmarshal(data, &row))
	entries, err := os.ReadDir(filepath.Join(dir, "by-sha256"))
	ok(t, err)
	if row.SHA256 != store.Hash(first) || len(entries) != 1 || entries[0].Name() != row.SHA256 {
		t.Fatal("unexpected partial results", row, entries)
	}

	tr.DB = db
	if err := tr.Salvage(ctx, dir); !errors.Is(err, os.ErrExist) {
		t.Fatal("retry reused an incomplete directory", err)
	}
	fresh := filepath.Join(t.TempDir(), "retry")
	ok(t, tr.Salvage(ctx, fresh))
	for _, want := range [][]byte{first, second} {
		got, err := os.ReadFile(filepath.Join(fresh, "by-sha256", store.Hash(want)))
		ok(t, err)
		if !bytes.Equal(got, want) {
			t.Fatal("wrong candidate after retry")
		}
	}
	if db.Puts != 2 || db.Deletes != 0 {
		t.Fatal("salvage changed the store")
	}
}
