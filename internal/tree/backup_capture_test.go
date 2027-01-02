package tree

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

func TestBackupReadsSmallObjectsOnce(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(71)
	tr := Tree{DB: db, Root: "app", Keep: 100, GroupPages: true}
	base := "0"
	for i := range 80 {
		r, err := tr.WriteContent(ctx, "/file", base, "", false, strings.NewReader(fmt.Sprint(i)))
		ok(t, err)
		base = r.ID
	}
	var b bytes.Buffer
	before := db.Gets
	ok(t, tr.BackupMetadata(ctx, &b))
	z, err := zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	ok(t, err)
	// Read the head twice, the manifest zero times and all other objects once.
	if got := db.Gets - before; got != int64(len(z.File)) {
		t.Fatalf("got %d GETs, expected %d", got, len(z.File))
	}
	ok(t, tr.RestoreMetadata(ctx, bytes.NewReader(b.Bytes()), int64(b.Len())))
	ok(t, tr.CheckContent(ctx))
}

// A partial read and a large stream both bypass reuse.
func TestBackupCaptureBounds(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(72)
	c := NewCache(4 << 20)
	b := backupReader{Store: db, capture: c}
	for _, tc := range []struct {
		name   string
		size   int
		off, n int64
		reuse  bool
	}{
		{"small", 1024, 0, -1, true},
		{"partial", 1024, 1, 512, false},
		{"prefix", 1024, 0, 512, false},
		{"large", 1 << 20, 0, -1, false},
	} {
		key := "app/pages/" + ID()
		raw := bytes.Repeat([]byte("x"), tc.size)
		ok(t, store.Save(ctx, db, key, raw, ""))
		r, _, err := b.Get(ctx, key, tc.off, tc.n)
		ok(t, err)
		got, err := io.ReadAll(r)
		ok(t, err)
		ok(t, r.Close())
		want := raw[tc.off:]
		if tc.n >= 0 {
			want = want[:tc.n]
		}
		if !bytes.Equal(got, want) || (c.residentBytes(key) != nil) != tc.reuse {
			t.Fatal(tc.name)
		}
	}
	// A full GET can still be abandoned early or fail on Close.
	for _, early := range []bool{true, false} {
		key := "app/pages/" + ID()
		ok(t, store.Save(ctx, db, key, []byte("ok"), ""))
		if !early {
			b.Store = closeFaultStore{db, "/pages/"}
		}
		r, _, err := b.Get(ctx, key, 0, -1)
		ok(t, err)
		if early {
			_, err = io.ReadFull(r, make([]byte, 1))
		} else {
			_, err = io.ReadAll(r)
		}
		ok(t, err)
		if err := r.Close(); (err == nil) != early || c.residentBytes(key) != nil {
			t.Fatal("reused an incomplete or failed read", err)
		}
	}
}

func TestCheckCheckpointReads(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(38)
	tr := Tree{DB: db, Root: "app", Cache: NewCache(1 << 20)}
	rev, err := tr.WriteContent(ctx, "/file", "0", "seed", false, strings.NewReader("data"))
	ok(t, err)
	var b bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &b))
	top := io.NewSectionReader(bytes.NewReader(b.Bytes()), 0, int64(b.Len()))
	cp, same, err := tr.Checkpoint(ctx, top, nil)
	ok(t, err)
	if !same {
		t.Fatal("wrong checkpoint")
	}
	for _, content := range []bool{false, true} {
		before := db.Gets
		ok(t, tr.CheckAgainst(ctx, cp, content))
		want := int64(4) // head twice, view and page
		if content {
			want++
		}
		if n := db.Gets - before; n != want {
			t.Errorf("content=%v: %d GETs, want %d", content, n, want)
		}
	}
	tr.DB = closeFaultStore{db, "/views/"}
	if err := tr.CheckAgainst(ctx, cp, true); !errors.Is(err, store.ErrSimInjected) {
		t.Fatal("ignored close error", err)
	}
	tr.DB = db
	// Re-encode a valid view as a legacy record. Structural checks pass,
	// but the trusted archive still requires the exact original bytes.
	key := tr.Key("views/" + rev.ID)
	data, tag, err := store.Read(ctx, db, key)
	ok(t, err)
	var view View
	ok(t, decodeView(data, rev.ID, &view))
	ok(t, store.Save(ctx, db, key, encodeView(view), tag))
	ok(t, tr.CheckContent(ctx))
	if !IsMetadataError(tr.CheckAgainst(ctx, cp, true)) {
		t.Fatal("accepted changed view")
	}
}
