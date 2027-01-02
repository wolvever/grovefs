package tree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"os"
	"sync"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// A release is a single conditional PUT. Its limit is independent of the
// smaller pack limit used to accept untrusted ZIP uploads.
const (
	snapshotBlock = 8 << 20
	snapshotLimit = 1 << 30
)

type snapshotBuffer struct {
	data   bytes.Buffer
	file   *os.File
	sums   [][sha256.Size]byte
	digest hash.Hash
}

func (b *snapshotBuffer) discard() {
	if b.file != nil {
		closeTemp(b.file)
	}
}

func (b *snapshotBuffer) Write(p []byte) (int, error) {
	if len(p) > snapshotLimit-len(b.sums)*snapshotBlock-b.data.Len() {
		return 0, api.TooLarge
	}
	n := 0
	for len(p) > 0 {
		if b.data.Len() == snapshotBlock {
			if err := b.spill(); err != nil {
				return n, err
			}
		}
		take := min(len(p), snapshotBlock-b.data.Len())
		b.data.Write(p[:take])
		p = p[take:]
		n += take
	}
	return n, nil
}

func (b *snapshotBuffer) spill() error {
	if b.file == nil {
		f, err := os.CreateTemp(store.TempDir(nil), "packfs-snapshot-*")
		if err != nil {
			return err
		}
		b.file = f
		b.digest = sha256.New()
	}
	raw := b.data.Bytes()
	if _, err := b.file.Write(raw); err != nil {
		return err
	}
	b.digest.Write(raw)
	b.sums = append(b.sums, sha256.Sum256(raw))
	b.data.Reset()
	return nil
}

func (b *snapshotBuffer) publish(ctx context.Context, db store.Store, key string, reserve func(string) (bool, error)) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	confirmed := func(sum string, data io.ReaderAt, size int64) (bool, error) {
		if reserve == nil {
			return false, nil
		}
		retry, err := reserve(sum)
		if err != nil || !retry {
			return false, err
		}
		return store.ConfirmSnapshot(ctx, db, key, data, size)
	}
	if b.file == nil {
		raw := b.data.Bytes()
		sum := api.Hash(raw)
		done, err := confirmed(sum, bytes.NewReader(raw), int64(len(raw)))
		if err == nil && !done {
			err = store.CreateSnapshot(ctx, db, key, raw)
		}
		if err != nil {
			return "", err
		}
		return sum, nil
	}
	// A final write at the old offset can mask a truncation with a sparse hole.
	prev, err := b.file.Stat()
	if err != nil {
		return "", err
	}
	if prev.Size() != int64(len(b.sums)*snapshotBlock) {
		return "", io.ErrUnexpectedEOF
	}
	size := prev.Size() + int64(b.data.Len())
	if err := b.spill(); err != nil {
		return "", err
	}
	// Finish writing before starting the external PUT. Keep the reader
	// open across SDK retries. A failed close must prevent publication.
	f, err := os.Open(b.file.Name())
	if err != nil {
		return "", err
	}
	if err := b.file.Close(); err != nil {
		f.Close()
		return "", err
	}
	defer os.Remove(b.file.Name())
	b.file = nil
	sum := hex.EncodeToString(b.digest.Sum(nil))
	st, err := f.Stat()
	if err == nil && (!os.SameFile(st, prev) || !st.Mode().IsRegular() || st.Size() != size) {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		r := &snapshotReader{ctx: ctx, f: f, size: size, sums: b.sums, buf: b.data.Bytes()[:snapshotBlock], index: -1}
		var done bool
		done, err = confirmed(sum, r, size)
		if err == nil && !done {
			err = store.CreateSnapshotFrom(ctx, db, key, r, size)
		}
	}
	if err = finishRead(f, err); err != nil {
		return "", err
	}
	return sum, nil
}

// Verify each block before exposing any of its bytes to a provider.
// Reuse the writer's memory. A retry can start at any byte offset.
type snapshotReader struct {
	mu    sync.Mutex
	ctx   context.Context
	f     *os.File
	size  int64
	sums  [][sha256.Size]byte
	buf   []byte
	index int64
}

func (r *snapshotReader) ReadAt(p []byte, off int64) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for len(p) > 0 {
		if err := r.ctx.Err(); err != nil {
			return n, err
		}
		if off < 0 || off >= r.size {
			return n, io.EOF
		}
		index := off / snapshotBlock
		if index != r.index {
			start := index * snapshotBlock
			r.buf = r.buf[:min(snapshotBlock, r.size-start)]
			r.index = -1
			if _, err := r.f.ReadAt(r.buf, start); err != nil {
				return n, err
			}
			if sha256.Sum256(r.buf) != r.sums[index] {
				return n, errors.New("snapshot temporary file digest mismatch")
			}
			r.index = index
		}
		take := copy(p, r.buf[off%snapshotBlock:])
		n += take
		off += int64(take)
		p = p[take:]
	}
	return n, nil
}
