package store

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// CreateSnapshot creates an immutable ZIP at an operator-selected key.
// A retry can confirm a racing writer or a lost PUT response only by
// reading the complete object. Never replace a release or trust its ETag.
func CreateSnapshot(ctx context.Context, db Store, key string, data []byte) error {
	if !fs.ValidPath(key) || !strings.HasSuffix(key, ".zip") {
		return Invalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if d, ok := db.(Disk); ok {
		return d.createSnapshot(ctx, key, data)
	}
	err := Save(ctx, db, key, data, "")
	if err == nil || ctx.Err() != nil {
		return err
	}
	r, _, readErr := db.Get(ctx, key, 0, -1)
	if readErr != nil {
		if errors.Is(readErr, Missing) {
			return err
		}
		return readErr
	}
	return compareSnapshot(ctx, r, data)
}

// Compare in bounded chunks, including the last read and close errors.
func compareSnapshot(ctx context.Context, r io.ReadCloser, data []byte) error {
	buf := make([]byte, 32<<10)
	var err error
	for {
		if err = ctx.Err(); err != nil {
			break
		}
		var n int
		n, err = r.Read(buf)
		if !bytes.HasPrefix(data, buf[:n]) {
			err = Conflict
			break
		}
		data = data[n:]
		if err != nil {
			break
		}
	}
	closeErr := r.Close()
	if err != io.EOF {
		return err
	}
	if len(data) != 0 {
		return Conflict
	}
	return closeErr
}

func (d Disk) createSnapshot(ctx context.Context, key string, data []byte) error {
	name, err := filepath.Localize(key)
	if err != nil {
		return Invalid
	}
	// Stage in the trusted store root. A release directory can contain
	// links to other roots, including the private PackFS namespace.
	w, err := d.stage(ctx, ".snapshot", bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	defer w.Discard()
	root, err := os.OpenRoot(string(d))
	if err != nil {
		return err
	}
	defer root.Close()
	dir := "."
	parts := strings.Split(name, string(filepath.Separator))
	for _, part := range parts[:len(parts)-1] {
		dir = filepath.Join(dir, part)
		if err := root.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		info, err := root.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return Invalid
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := root.Link(filepath.Base(w.temp), name); errors.Is(err, fs.ErrExist) {
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return Invalid
		}
		r, err := root.Open(name)
		if err != nil {
			return err
		}
		if err := compareSnapshot(ctx, r, data); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	// A competing writer may not have finished syncing the directory.
	return SyncPublished(d, key)
}
