package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

type contentProbe struct {
	store.Store
	reads int
	hook  func()
}

func (p *contentProbe) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if strings.Contains(key, "/uploads/") && !blocked(key) {
		p.reads++
		if p.hook != nil {
			p.hook()
		}
	}
	return p.Store.Get(ctx, key, off, n)
}

func TestCheckContentHistory(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(42)
	probe := &contentProbe{Store: db}
	tr := Tree{DB: probe, Root: "test", Cache: NewCache(1 << 20), Keep: 8}
	var data bytes.Buffer
	z := zip.NewWriter(&data)
	for i := range 100 {
		w, err := z.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("file%d", i), Method: uint16(i%2) * zip.Deflate})
		ok(t, err)
		_, err = fmt.Fprintf(w, "contents %d", i)
		ok(t, err)
	}
	ok(t, z.Close())
	a, err := tr.WriteContent(ctx, "/project", "0", "a", true, &data)
	ok(t, err)
	old, err := tr.Open(ctx, a.ID)
	ok(t, err)
	key := tr.Key(verifyDiskFile(t, old, "/project/file0", []byte("contents 0")))
	row, err := old.Lookup("/project/file0")
	ok(t, err)
	b, err := tr.WriteContent(ctx, row.Path, a.ID, "b", false, strings.NewReader("new"))
	ok(t, err)
	_, err = tr.WriteContent(ctx, "/empty", b.ID, "c", false, strings.NewReader(""))
	ok(t, err)
	before := db.Puts
	probe.reads = 0
	ok(t, tr.Check(ctx))
	if probe.reads != 0 {
		t.Fatal("reference check downloaded content")
	}
	ok(t, tr.CheckContent(ctx))
	// One window for the 99 unchanged members, one for the old version
	// and one GET for the new version. No repeated reads for /empty.
	if probe.reads != 3 || db.Puts != before {
		t.Fatalf("payload reads %d, writes %d", probe.reads, db.Puts-before)
	}

	pack, tag, err := store.Read(ctx, db, key)
	ok(t, err)
	pack[row.Data[0].Offset] ^= 1
	ok(t, store.Save(ctx, db, key, pack, tag))
	ok(t, tr.Check(ctx))
	err = tr.CheckContent(ctx)
	if err == nil || !strings.Contains(err.Error(), a.ID) || !strings.Contains(err.Error(), row.Path) {
		t.Fatalf("changed historical bytes despite warm cache: %v", err)
	}
}

func TestCheckContentChanges(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(43)
	tr := Tree{DB: db, Root: "test"}
	rev, err := tr.WriteContent(ctx, "/file", "0", "a", false, strings.NewReader("data"))
	ok(t, err)
	check := tr
	probe := &contentProbe{Store: db}
	check.DB = probe
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	probe.hook = cancel
	if err = check.CheckContent(canceled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	probe.hook = func() {
		_, err := tr.WriteContent(ctx, "/file", rev.ID, "b", false, strings.NewReader("next"))
		ok(t, err)
	}
	if err = check.CheckContent(ctx); !errors.Is(err, Conflict) {
		t.Fatalf("concurrent publication: %v", err)
	}
	x, err := tr.Open(ctx, "")
	ok(t, err)
	file, err := x.Lookup("/file")
	ok(t, err)
	key := tr.Key(file.Data[0].Key)
	for _, bad := range []string{"nex", "next!", "edit"} {
		db.DeleteKeyRaw(key)
		ok(t, store.Save(ctx, db, key, []byte(bad), ""))
		if err = tr.CheckContent(ctx); err == nil || !strings.Contains(err.Error(), "verify content") {
			t.Fatalf("failed to reject %q: %v", bad, err)
		}
	}
}

func TestCheckContentChecksums(t *testing.T) {
	ctx := t.Context()
	for _, verification := range []string{"crc32", "chunks"} {
		t.Run(verification, func(t *testing.T) {
			tr := Tree{Root: "test", DB: store.Disk(t.TempDir()), Cache: NewCache(8 << 20)}
			size := 32
			if verification == "chunks" {
				size = 2 * maxChunk
			}
			data := bytes.Repeat([]byte("A"), size)
			x := putDiskFiles(t, &tr, data)
			file, err := x.Lookup("/a")
			ok(t, err)
			if blocked(file.Data[0].Key) != (verification == "chunks") {
				t.Fatal("wrong payload type")
			}
			file.Verification = verification
			ok(t, x.Set(file))
			_, err = x.Commit("fixture", "")
			ok(t, err)
			ok(t, tr.CheckContent(ctx))
			for _, kind := range []string{"digest", "crc"} {
				trial, err := tr.Open(ctx, "")
				ok(t, err)
				row := file
				row.Path = "/" + kind
				if kind == "digest" {
					row.Digest = api.Hash(nil)
				} else {
					row.CRC++
				}
				ok(t, trial.Set(row))
				_, err = trial.Commit(kind, "")
				ok(t, err)
				if err = tr.CheckContent(ctx); err == nil || !strings.Contains(err.Error(), row.Path) {
					t.Fatalf("unchecked %s: %v", kind, err)
				}
			}
		})
	}
}
