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
	return createSnapshot(ctx, db, key, bytes.NewReader(data), int64(len(data)))
}

// A section reader gives retries their own position without reopening a path.
type snapshotBody struct{ *io.SectionReader }

// CreateSnapshotFrom streams an immutable, verified source. The caller owns src.
func CreateSnapshotFrom(ctx context.Context, db Store, key string, src io.ReaderAt, n int64) error {
	return createSnapshot(ctx, db, key, snapshotBody{io.NewSectionReader(src, 0, n)}, n)
}

type snapshotSource interface {
	io.Reader
	io.ReaderAt
}

func createSnapshot(ctx context.Context, db Store, key string, data snapshotSource, n int64) error {
	if n < 0 || !fs.ValidPath(key) || !strings.HasSuffix(key, ".zip") {
		return Invalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if d, ok := db.(Disk); ok {
		return d.createSnapshot(ctx, key, data, n)
	}
	err := db.Put(ctx, key, data, n, "")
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
	return compareSnapshot(ctx, r, data, n)
}

// ConfirmSnapshot checks a retry before sending a second ZIP. A missing
// object at open still requires a create-only PUT. Never trust a receipt,
// size or ETag alone, even if the previous request succeeded.
func ConfirmSnapshot(ctx context.Context, db Store, key string, data io.ReaderAt, size int64) (bool, error) {
	r, err := OpenSnapshot(ctx, db, key)
	if errors.Is(err, Missing) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err = compareSnapshot(ctx, r, data, size); err != nil {
		return false, err
	}
	return true, SyncPublished(db, key)
}

// Compare in bounded chunks, including the last read and close errors.
func compareSnapshot(ctx context.Context, r io.ReadCloser, data io.ReaderAt, size int64) error {
	buf := make([]byte, 32<<10)
	want := make([]byte, len(buf))
	var off int64
	var err error
	for {
		if err = ctx.Err(); err != nil {
			break
		}
		var n int
		n, err = r.Read(buf)
		if int64(n) > size-off {
			err = Conflict
			break
		}
		if n > 0 {
			read, e := data.ReadAt(want[:n], off)
			if e != nil || read != n {
				err = errors.Join(io.ErrUnexpectedEOF, e)
				break
			}
		}
		if !bytes.Equal(want[:n], buf[:n]) {
			err = Conflict
			break
		}
		off += int64(n)
		if err != nil {
			break
		}
	}
	closeErr := r.Close()
	if err != io.EOF {
		return err
	}
	if off != size {
		return Conflict
	}
	return closeErr
}

func (d Disk) createSnapshot(ctx context.Context, key string, data snapshotSource, n int64) error {
	name, err := filepath.Localize(key)
	if err != nil {
		return Invalid
	}
	// Stage in the trusted store root. A release directory can contain
	// links to other roots, including the private PackFS namespace.
	w, err := d.stage(ctx, ".snapshot", data, n)
	if err != nil {
		return err
	}
	defer w.Discard()
	root, err := os.OpenRoot(string(d))
	if err != nil {
		return err
	}
	defer root.Close()
	if err := snapshotParents(root, name, true); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := root.Link(filepath.Base(w.temp), name); errors.Is(err, fs.ErrExist) {
		r, err := openSnapshotFile(root, name)
		if err != nil {
			return err
		}
		if err := compareSnapshot(ctx, r, data, n); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	// A competing writer may not have finished syncing the directory.
	return SyncPublished(d, key)
}

// OpenSnapshot applies the same path rules to verification and publication.
func OpenSnapshot(ctx context.Context, db Store, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d, ok := db.(Disk)
	if !ok {
		r, _, err := db.Get(ctx, key, 0, -1)
		return r, err
	}
	name, err := filepath.Localize(key)
	if err != nil {
		return nil, Invalid
	}
	root, err := os.OpenRoot(string(d))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := snapshotParents(root, name, false); err != nil {
		return nil, err
	}
	return openSnapshotFile(root, name)
}

func openSnapshotFile(root *os.Root, name string) (*os.File, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, Invalid
	}
	return root.Open(name)
}

func snapshotParents(root *os.Root, name string, create bool) error {
	dir := "."
	parts := strings.Split(name, string(filepath.Separator))
	for _, part := range parts[:len(parts)-1] {
		dir = filepath.Join(dir, part)
		if create {
			if err := root.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
		}
		info, err := root.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return Invalid
		}
	}
	return nil
}
