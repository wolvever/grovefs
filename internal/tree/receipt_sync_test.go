package tree

import (
	"bytes"
	"errors"
	"os"
	"runtime"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

func TestReceiptAfterUncertainSync(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix directory permissions")
	}
	ctx := t.Context()
	dir := t.TempDir()
	tr := Tree{DB: store.Disk(dir), Root: "project", Keep: 2}
	write := func() (string, error) {
		r, err := tr.WriteContent(ctx, "/file", "0", "same", false, bytes.NewReader([]byte("data")))
		return r.ID, err
	}
	id, err := write()
	ok(t, err)
	// An existing receipt alone cannot tell a retry whether the first
	// writer completed the last directory sync.
	ok(t, os.Chmod(dir, 0300))
	defer os.Chmod(dir, 0700)
	if f, err := os.Open(dir); err == nil {
		f.Close()
		t.Skip("test user can open an unreadable directory")
	}
	if _, err := write(); !errors.Is(err, os.ErrPermission) {
		t.Fatal("acknowledged without retrying directory sync", err)
	}
	ok(t, os.Chmod(dir, 0700))
	same, err := write()
	ok(t, err)
	if same != id {
		t.Fatal("duplicate publication")
	}
}

func TestRestoreAfterUncertainSync(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix directory permissions")
	}
	ctx := t.Context()
	base := t.TempDir()
	tr := Tree{DB: store.Disk(base), Root: "project", Keep: 2}
	tx, err := tr.Open(ctx, "")
	ok(t, err)
	_, err = tx.Commit("token", "request")
	ok(t, err)
	var archive bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &archive))
	restore := func() error {
		return tr.RestoreMetadata(ctx, bytes.NewReader(archive.Bytes()), int64(archive.Len()))
	}
	for _, dir := range []string{base + "/project/views", base} {
		ok(t, os.Chmod(dir, 0300))
		defer os.Chmod(dir, 0700)
		if f, err := os.Open(dir); err == nil {
			f.Close()
			t.Skip("test user can open an unreadable directory")
		}
		if err := restore(); !errors.Is(err, os.ErrPermission) {
			t.Fatal("restore skipped directory sync", dir, err)
		}
		ok(t, os.Chmod(dir, 0700))
		ok(t, restore())
	}
}
