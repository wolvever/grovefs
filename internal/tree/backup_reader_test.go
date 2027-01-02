package tree

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

type failedViewBody struct{ io.ReadCloser }

func (r failedViewBody) Close() error {
	return errors.Join(r.ReadCloser.Close(), store.ErrSimInjected)
}

func TestBackupRestoreCloseError(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(38)
	tr := Tree{DB: db, Root: "app"}
	_, err := tr.WriteContent(ctx, "/x", "0", "seed", false, strings.NewReader("original"))
	ok(t, err)
	var b bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &b))
	ok(t, db.Delete(ctx, tr.Key("head")))
	puts := db.Puts
	tr.DB = closeFaultStore{db, "/views/"}
	restore := func() error { return tr.RestoreMetadata(ctx, bytes.NewReader(b.Bytes()), int64(b.Len())) }
	if err := restore(); !errors.Is(err, store.ErrSimInjected) || db.Puts != puts {
		t.Fatal("expected close failure before publication", err, db.Puts-puts)
	}
	tr.DB = db
	ok(t, restore())
	ok(t, tr.CheckContent(ctx))
}

// A stored member can span many buffers. The next member has its own digest.
func TestBackupMemberDigests(t *testing.T) {
	tr := Tree{Root: "app"}
	key := "pages/" + ID()
	content := bytes.Repeat([]byte("x"), 128<<10+1)
	m := backupManifest{Format: 2, Root: tr.Root, Digests: map[string]string{
		"head": api.Hash([]byte("head")), key: api.Hash(content),
	}}
	build := func(duplicate bool) []byte {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		add := func(name string, data []byte) {
			w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
			ok(t, err)
			_, err = w.Write(data)
			ok(t, err)
		}
		add(manifestName, JSON(m))
		add(key, content)
		add("head", []byte("head"))
		if duplicate {
			add(manifestName, JSON(m))
		}
		ok(t, z.Close())
		return b.Bytes()
	}
	read := func(raw []byte) error {
		_, _, err := tr.readBackup(t.Context(), bytes.NewReader(raw), int64(len(raw)), "", "")
		return err
	}
	raw := build(false)
	ok(t, read(raw))
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	ok(t, err)
	for _, f := range z.File[1:] {
		offset, err := f.DataOffset()
		ok(t, err)
		last := offset + int64(f.UncompressedSize64) - 1
		raw[last] ^= 1
		if !errors.Is(read(raw), errMetadata) {
			t.Fatal("missed changed suffix", f.Name)
		}
		raw[last] ^= 1
	}
	if read(build(true)) == nil {
		t.Fatal("accepted multiple manifests")
	}
}
