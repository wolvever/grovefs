package store

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A searchable, writable directory can accept a link or rename even if
// the writer cannot open the directory to sync it.
func TestDiskDirectoryFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix directory permissions")
	}
	for _, key := range []string{"root/head", "root/pages/p", "root/uploads/id/0"} {
		t.Run(key, func(t *testing.T) {
			d := Disk(t.TempDir())
			w, err := d.Stage(key, []byte("data"))
			if err != nil {
				t.Fatal(err)
			}
			defer w.Discard()
			dir := filepath.Dir(w.path)
			if key == "root/uploads/id/0" {
				dir = filepath.Dir(dir)
			}
			if err := os.Chmod(dir, 0300); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(dir, 0700)
			if f, err := os.Open(dir); err == nil {
				f.Close()
				t.Skip("test user can open an unreadable directory")
			} else if !errors.Is(err, os.ErrPermission) {
				t.Fatal(err)
			}
			if err := w.Publish(t.Context(), ""); !errors.Is(err, os.ErrPermission) {
				t.Fatalf("acknowledged without directory sync: %v", err)
			}
		})
	}
}
