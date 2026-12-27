package store

import (
	"bytes"
	"context"
	"errors"
	"github.com/gofrs/flock"
	g "github.com/wolvever/packfs/sdk"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

var Conflict = errors.New("revision conflict")
var Missing = fs.ErrNotExist

type Store interface {
	Get(context.Context, string, int64, int64) (io.ReadCloser, string, error)
	Put(context.Context, string, io.Reader, int64, string) error
	Delete(context.Context, string) error
	Walk(context.Context, string, func(string, time.Time) error) error
}
type Direct interface {
	Sign(context.Context, string, g.Part) (g.Target, error)
}

func Read(ctx context.Context, s Store, key string) ([]byte, string, error) {
	r, etag, err := s.Get(ctx, key, 0, -1)
	if err != nil {
		return nil, "", err
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	return data, etag, err
}
func Save(ctx context.Context, s Store, key string, data []byte, match string) error {
	return s.Put(ctx, key, bytes.NewReader(data), int64(len(data)), match)
}

// ReadHead returns the storage precondition and the content hash separately.
// Disk already owns the read buffer and uses its SHA-256 as the precondition.
// Cloud ETags remain opaque, including multipart and encrypted objects.
func ReadHead(ctx context.Context, s Store, key string) (data []byte, tag, digest string, err error) {
	if d, ok := s.(Disk); ok {
		data, err = d.readHead(ctx, d.name(key))
		if err == nil {
			tag = g.Hash(data)
		}
		return data, tag, tag, err
	}
	data, tag, err = Read(ctx, s, key)
	if err == nil {
		digest = g.Hash(data)
	}
	return
}

type Disk string

func (d Disk) name(k string) string { return filepath.Join(string(d), filepath.FromSlash(k)) }

type section struct {
	io.Reader
	io.Closer
}

func lockHead(ctx context.Context, name string) (*flock.Flock, error) {
	l := flock.New(name + ".lock")
	ok, err := l.TryLockContext(ctx, time.Millisecond)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, Conflict
	}
	return l, nil
}

func (d Disk) readHead(ctx context.Context, name string) ([]byte, error) {
	// Windows can reject replacement while a reader has head open.
	// Only the short read needs the same per-root lock as publication.
	if runtime.GOOS == "windows" {
		l, err := lockHead(ctx, name)
		if err != nil {
			return nil, err
		}
		defer l.Unlock()
	}
	return os.ReadFile(name)
}

func (d Disk) Get(ctx context.Context, k string, off, n int64) (io.ReadCloser, string, error) {
	if strings.HasSuffix(k, "/head") {
		b, err := d.readHead(ctx, d.name(k))
		if err != nil {
			return nil, "", err
		}
		return io.NopCloser(bytes.NewReader(b)), g.Hash(b), nil
	}
	f, err := os.Open(d.name(k))
	if err != nil {
		return nil, "", err
	}
	if n < 0 {
		if off > 0 {
			if _, e := f.Seek(off, io.SeekStart); e != nil {
				f.Close()
				return nil, "", e
			}
		}
		return f, "", nil
	}
	return section{io.NewSectionReader(f, off, n), f}, "", nil
}
func (d Disk) Put(ctx context.Context, k string, r io.Reader, n int64, match string) error {
	p := d.name(k)
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".write-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	written, err := io.Copy(f, io.LimitReader(r, n+1))
	if err == nil && written != n {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if !strings.HasSuffix(k, "/head") {
		if err = os.Link(f.Name(), p); errors.Is(err, fs.ErrExist) {
			return Conflict
		}
		return err
	}
	l, err := lockHead(ctx, p)
	if err != nil {
		return err
	}
	defer l.Unlock()
	old, e := os.ReadFile(p)
	if e != nil && !errors.Is(e, Missing) {
		return e
	}
	if e == nil && g.Hash(old) != match || e != nil && match != "" {
		return Conflict
	}
	return os.Rename(f.Name(), p)
}
func (d Disk) Delete(ctx context.Context, k string) error { return os.Remove(d.name(k)) }
func (d Disk) Walk(ctx context.Context, p string, fn func(string, time.Time) error) error {
	return filepath.WalkDir(d.name(p), func(name string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() || strings.HasPrefix(e.Name(), ".write-") {
			return nil
		}
		rel, err := filepath.Rel(string(d), name)
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		return fn(filepath.ToSlash(rel), info.ModTime())
	})
}

type SignedReader interface {
	SignGet(context.Context, string) (g.Target, error)
}
