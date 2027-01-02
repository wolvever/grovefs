package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

var Conflict = errors.New("revision conflict")
var Missing = fs.ErrNotExist
var Invalid = errors.New("invalid path or transfer")

func Hash(b []byte) string {
	d := sha256.Sum256(b)
	var dst [sha256.Size * 2]byte
	hex.Encode(dst[:], d[:])
	return string(dst[:])
}

type SignedURL struct {
	URL     string
	Headers map[string]string
}

type UploadPart struct {
	Size int64
	ETag string
}

type Store interface {
	Get(context.Context, string, int64, int64) (io.ReadCloser, string, error)
	Put(context.Context, string, io.Reader, int64, string) error
	Delete(context.Context, string) error
	Walk(context.Context, string, func(string, time.Time) error) error
}

// SizedWalker reports the object sizes already returned by a listing.
// A negative value means that the provider supplied no size.
type SizedWalker interface {
	WalkSizes(context.Context, string, func(string, time.Time, int64) error) error
}

type Direct interface {
	Sign(context.Context, string, int64) (SignedURL, error)
}

func TempDir(s Store) string {
	if dir := os.Getenv("PACKFS_TMPDIR"); dir != "" {
		return dir
	}
	if d, ok := s.(Disk); ok && string(d) != "" {
		dir := filepath.Join(string(d), ".tmp")
		if os.MkdirAll(dir, 0700) == nil {
			return dir
		}
	}
	return ""
}

func Read(ctx context.Context, s Store, key string) ([]byte, string, error) {
	r, etag, err := s.Get(ctx, key, 0, -1)
	if err != nil {
		return nil, "", err
	}
	data, err := io.ReadAll(r)
	if closeErr := r.Close(); err == nil {
		err = closeErr
	}
	return data, etag, err
}

func Save(ctx context.Context, s Store, key string, data []byte, match string) error {
	return s.Put(ctx, key, bytes.NewReader(data), int64(len(data)), match)
}

// TaggedWriter lets a storage wrapper preserve a native conditional PUT
// receipt. Without it, CreateHead must fetch the head again.
type TaggedWriter interface {
	PutTagged(context.Context, string, io.Reader, int64, string) (string, error)
}

// CreateHead reserves an empty root and returns the condition for its
// first publication. Only Disk defines its tag as a hash of the bytes.
func CreateHead(ctx context.Context, s Store, key string, data []byte) (string, error) {
	// A create-only PUT can supply the exact precondition for the next
	// write. If a competing writer advances the head, its CAS will win.
	if w, ok := s.(TaggedWriter); ok {
		tag, err := w.PutTagged(ctx, key, bytes.NewReader(data), int64(len(data)), "")
		if err != nil || tag != "" {
			return tag, err
		}
	} else if err := Save(ctx, s, key, data, ""); err != nil {
		return "", err
	}
	if _, ok := s.(Disk); ok {
		return Hash(data), nil
	}
	actual, tag, err := Read(ctx, s, key)
	if err != nil {
		return "", err
	}
	if tag == "" || !bytes.Equal(data, actual) {
		return "", Conflict
	}
	return tag, nil
}

// ReadHead returns the storage precondition and the content hash separately.
// Disk already owns the read buffer and uses its SHA-256 as the precondition.
// Cloud ETags remain opaque, including multipart and encrypted objects.
func ReadHead(ctx context.Context, s Store, key string) (data []byte, tag, digest string, err error) {
	return ReadHeadInto(ctx, s, key, new(bytes.Buffer))
}

// ReadHeadInto reads the current object even on a cache hit. Data is valid
// only until the caller reuses buf. Keep the provider condition opaque.
func ReadHeadInto(ctx context.Context, s Store, key string, buf *bytes.Buffer) (data []byte, tag, digest string, err error) {
	if d, ok := s.(Disk); ok {
		data, err = d.readHead(ctx, d.name(key), buf)
		if err == nil {
			tag = Hash(data)
		}
		return data, tag, tag, err
	}
	r, tag, err := s.Get(ctx, key, 0, -1)
	if err != nil {
		return nil, "", "", err
	}
	data, err = readHeadBody(r, buf)
	if err == nil {
		digest = Hash(data)
	}
	return
}

func readHeadBody(r io.ReadCloser, buf *bytes.Buffer) ([]byte, error) {
	buf.Reset()
	_, err := buf.ReadFrom(r)
	if closeErr := r.Close(); err == nil {
		err = closeErr
	}
	return buf.Bytes(), err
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

func (d Disk) readHead(ctx context.Context, name string, buf *bytes.Buffer) ([]byte, error) {
	// Windows can reject replacement while a reader has head open.
	// Only the short read needs the same per-root lock as publication.
	if runtime.GOOS == "windows" {
		l, err := lockHead(ctx, name)
		if err != nil {
			return nil, err
		}
		defer l.Unlock()
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	return readHeadBody(f, buf)
}

func (d Disk) Get(ctx context.Context, k string, off, n int64) (io.ReadCloser, string, error) {
	if strings.HasSuffix(k, "/head") {
		b, err := d.readHead(ctx, d.name(k), new(bytes.Buffer))
		if err != nil {
			return nil, "", err
		}
		return io.NopCloser(bytes.NewReader(b)), Hash(b), nil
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
	if err := ctx.Err(); err != nil {
		return err
	}
	w, err := d.stage(ctx, k, r, n)
	if err != nil {
		return err
	}
	defer w.Discard()
	return w.Publish(ctx, match)
}

// DiskWrite keeps a file private until its dependencies are ready.
type DiskWrite struct {
	temp, path, root string
	head             bool
}

// Stage writes and syncs metadata without making its key visible.
// Call Discard after publication or on failure.
func (d Disk) Stage(k string, data []byte) (*DiskWrite, error) {
	return d.stage(context.Background(), k, bytes.NewReader(data), int64(len(data)))
}

type diskStream struct {
	ctx context.Context
	src io.Reader
}

func (r diskStream) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}

func (d Disk) stage(ctx context.Context, k string, r io.Reader, n int64) (*DiskWrite, error) {
	// An exact in-memory input can use bytes.Reader.WriteTo directly.
	// Limit streams to one extra byte so an oversized part still fails.
	if b, ok := r.(*bytes.Reader); ok {
		if int64(b.Len()) != n {
			return nil, io.ErrUnexpectedEOF
		}
	} else {
		// Preserve the kernel copy path for local files.
		if _, file := r.(*os.File); !file && ctx.Done() != nil {
			r = diskStream{ctx, r}
		}
		r = io.LimitReader(r, n+1)
	}
	p := d.name(k)
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, ".write-")
	if err != nil {
		return nil, err
	}
	head := strings.HasSuffix(k, "/head")
	written, err := io.Copy(f, r)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && written != n {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		if head {
			// A head can be read immediately after rename.
			err = f.Sync()
		} else {
			err = syncBeforeFlush(f)
		}
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return nil, err
	}
	return &DiskWrite{temp: f.Name(), path: p, root: filepath.Clean(string(d)), head: head}, nil
}

func (w *DiskWrite) Discard() {
	if w != nil {
		_ = os.Remove(w.temp)
	}
}

// Publish checks the current head under the lock, even for an early Stage.
func (w *DiskWrite) Publish(ctx context.Context, match string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p := w.path
	if !w.head {
		err := os.Link(w.temp, p)
		if errors.Is(err, fs.ErrExist) {
			return Conflict
		}
		if err != nil {
			return err
		}
		return syncParents(w.root, w.path)
	}
	l, err := lockHead(ctx, p)
	if err != nil {
		return err
	}
	defer l.Unlock()
	return w.replaceHead(ctx, match)
}

// HeadUpdate reserves one existing head across processes. Conflict losers
// can stop before syncing new objects. Readers on Unix still see the last
// published head. A failed writer releases the OS lock on close or exit.
type HeadUpdate struct {
	lock        *flock.Flock
	path, match string
}

func (d Disk) BeginHeadUpdate(ctx context.Context, key, match string) (*HeadUpdate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p := d.name(key)
	l := flock.New(p + ".lock")
	locked, err := l.TryLock()
	if err != nil {
		return nil, err
	}
	if !locked {
		// After the winner releases the lock, all losers can check the
		// new condition together. Never upgrade a shared lock in place.
		if _, err := l.TryRLockContext(ctx, time.Millisecond); err != nil {
			return nil, err
		}
		err = checkHead(p, match)
		if unlock := l.Unlock(); unlock != nil {
			return nil, unlock
		}
		if err != nil {
			return nil, err
		}
		// The previous writer may have failed. Recheck exclusively.
		l, err = lockHead(ctx, p)
		if err != nil {
			return nil, err
		}
	}
	if err = checkHead(p, match); err != nil {
		_ = l.Unlock()
		return nil, err
	}
	return &HeadUpdate{l, p, match}, nil
}

func (u *HeadUpdate) Close() error { return u.lock.Unlock() }

func (u *HeadUpdate) Publish(ctx context.Context, w *DiskWrite) error {
	if !w.head || u.path != w.path || !u.lock.Locked() {
		return Invalid
	}
	return w.replaceHead(ctx, u.match)
}

func (w *DiskWrite) replaceHead(ctx context.Context, match string) error {
	// Detect removal or damage during staging even under the writer lock.
	if err := checkHead(w.path, match); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(w.temp, w.path); err != nil {
		return err
	}
	return syncParents(w.root, w.path)
}

// SyncPublished retries directory sync for an already visible local
// object. A competing writer may have linked it but not finished syncing.
func SyncPublished(s Store, key string) error {
	d, ok := s.(Disk)
	if !ok {
		return nil
	}
	return syncParents(filepath.Clean(string(d)), d.name(key))
}

// A synced file does not guarantee a durable name. Include ancestors
// inside the store, even if a different writer created them and exited.
// The final flush includes all directory updates on the same volume.
func syncParents(root, name string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	leaf := filepath.Dir(name)
	for dir := leaf; dir != root && dir != filepath.Dir(dir); {
		dir = filepath.Dir(dir)
		f, err := os.Open(dir)
		if err != nil {
			return err
		}
		err = syncBeforeFlush(f)
		f.Close()
		if err != nil {
			return err
		}
	}
	return SyncDir(leaf)
}

// SyncDir persists new directory entries on systems with directory fsync.
func SyncDir(name string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(name)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func checkHead(p, match string) error {
	f, err := os.Open(p)
	if errors.Is(err, Missing) {
		if match == "" {
			return nil
		}
		return Conflict
	}
	if err != nil {
		return err
	}
	// Hash the entire locked head without a stat or an allocation
	// proportional to retained history. Keep scratch private to this call.
	var buf [8 << 10]byte
	h := sha256.New()
	for {
		n, e := f.Read(buf[:])
		h.Write(buf[:n])
		if e != nil {
			if e != io.EOF {
				err = e
			}
			break
		}
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	var sum [sha256.Size]byte
	var tag [sha256.Size * 2]byte
	hex.Encode(tag[:], h.Sum(sum[:0]))
	if string(tag[:]) != match {
		return Conflict
	}
	return nil
}

func (d Disk) Delete(ctx context.Context, k string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Remove(d.name(k)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (d Disk) Walk(ctx context.Context, p string, fn func(string, time.Time) error) error {
	return d.WalkSizes(ctx, p, func(k string, t time.Time, _ int64) error { return fn(k, t) })
}

func (d Disk) WalkSizes(ctx context.Context, p string, fn func(string, time.Time, int64) error) error {
	root := d.name(p)
	return filepath.WalkDir(root, func(name string, e fs.DirEntry, err error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// An absent prefix has no objects. Propagate errors after the
		// initial lookup, even if a child disappears during traversal.
		if name == root && e == nil && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if e.IsDir() {
			if e.Name() == ".tmp" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(e.Name(), ".write-") || strings.HasSuffix(e.Name(), ".lock") {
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
		return fn(filepath.ToSlash(rel), info.ModTime(), info.Size())
	})
}

type SignedReader interface {
	SignGet(context.Context, string) (SignedURL, error)
}

type BatchDeleter interface {
	DeleteBatch(context.Context, []string) (int, error)
}
