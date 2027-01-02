package tree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// Only the operator can bind an archive digest to an object in this root.
// No stored path or client request can select a bucket or an object key.
const sourcePrefix = "sources/"

func ValidSource(sum, key string) bool {
	return validDigest(sum) && api.Valid("/"+key) && strings.HasSuffix(key, ".zip") && !strings.ContainsAny(key, "?#")
}

func sourceReceipt(base, sum string, recoverable bool) (string, string) {
	domain := "source-zip"
	if recoverable {
		domain = "source-zip-replay"
	}
	hash := api.Hash([]byte(domain + "\x00" + base + "\x00" + sum))
	return "source-" + hash, hash
}

// LinkZIP validates an existing ZIP and atomically replaces the root. Only
// metadata and optional recovery instructions are written. Replays have the same receipt for this base.
func (t *Tree) LinkZIP(ctx context.Context, base, sum string) (api.Revision, error) {
	if base == "" || !validBase(base) || !ValidSource(sum, t.SourceZIPs[sum]) {
		return api.Revision{}, Bad
	}
	x, err := t.open(ctx, "", base)
	if err != nil {
		return api.Revision{}, err
	}
	if t.Recoverable && (base != "0" || x.ID != "0" && !x.Head.Replay) {
		return api.Revision{}, Conflict
	}
	token, hash := sourceReceipt(base, sum, t.Recoverable)
	if rev, err := x.Check(base, token, hash); err != nil || rev != nil {
		if rev != nil {
			return *rev, nil
		}
		return api.Revision{}, err
	}
	data, err := t.readSource(ctx, sum)
	if err != nil {
		return api.Revision{}, err
	}
	x.linkZIP = true
	x.replay.source = sum
	if err = x.unpackZIP(bytes.NewReader(data), int64(len(data)), sourcePrefix+sum, "/", true); err != nil {
		return api.Revision{}, err
	}
	return x.Commit(token, hash)
}

func (t *Tree) openSource(ctx context.Context, sum string, off, n int64) (io.ReadCloser, error) {
	key := t.SourceZIPs[sum]
	if t.SourceDB == nil || !ValidSource(sum, key) {
		return nil, errors.New("missing source ZIP binding for this root")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d, ok := t.SourceDB.(store.Disk); ok {
		f, err := os.OpenInRoot(string(d), key)
		if err != nil {
			return nil, err
		}
		if off != 0 {
			if _, err = f.Seek(off, io.SeekStart); err != nil {
				f.Close()
				return nil, err
			}
		}
		return f, nil
	}
	r, _, err := t.SourceDB.Get(ctx, key, off, n)
	return r, err
}

func (t *Tree) readSource(ctx context.Context, sum string) ([]byte, error) {
	r, err := t.openSource(ctx, sum, 0, -1)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(r, api.PackLimit+1))
	err = finishRead(r, err)
	if err != nil {
		return nil, err
	}
	if len(data) > api.PackLimit {
		return nil, api.TooLarge
	}
	if api.Hash(data) != sum {
		return nil, errors.New("source ZIP digest mismatch")
	}
	return data, nil
}

// A range from a replaced ZIP must never reach a client. Cache only verified
// bytes. A cold read checks the whole archive even for a single member.
func (x *Tx) payload(key string, off, n int64) (io.ReadCloser, error) {
	var data []byte
	var err error
	if sum, linked := strings.CutPrefix(key, sourcePrefix); linked {
		data, err = x.sourceRange(sum, off, n)
	} else {
		object := x.Key(key)
		// A single file read can reuse the same pack as a directory export.
		if off > 0 {
			data, err = x.residentRange(object, off, n)
		}
		if data == nil && err == nil {
			r, _, err := x.DB.Get(x.ctx, object, off, n)
			if err != nil {
				return nil, err
			}
			return &payloadRange{ReadCloser: r, left: n}, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// A decoder can finish as soon as it sees the final compressed block.
// Remember a provider error returned with the last bytes and require
// a clean EOF before a successful read can enter the file cache.
type payloadRange struct {
	io.ReadCloser
	left int64
	err  error
}

func (r *payloadRange) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	if r.left == 0 {
		return 0, io.EOF
	}
	n, err := r.ReadCloser.Read(p[:min(int64(len(p)), r.left)])
	r.left -= int64(n)
	r.err = err
	return n, err
}

func (r *payloadRange) Close() error {
	err := r.err
	if err == nil && r.left == 0 {
		var extra [1]byte
		if _, err = io.ReadFull(r.ReadCloser, extra[:]); err == nil {
			err = Bad
		}
	}
	if err == io.EOF {
		err = nil
	}
	if err == nil && r.left != 0 {
		err = io.ErrUnexpectedEOF
	}
	return finishRead(r.ReadCloser, err)
}

// Cache whole sources separately. A selection window can then borrow a
// slice without evicting its own archive during a large checkout.
func (x *Tx) sourceRange(sum string, off, n int64) ([]byte, error) {
	if x.SourceZIPs[sum] == "" {
		return nil, errMetadata
	}
	var cache *Cache
	if c := x.Cache; c != nil {
		c.mu.Lock()
		if c.sources == nil {
			c.sources = NewCache(api.PackLimit + 4096)
		}
		cache = c.sources
		c.mu.Unlock()
	}
	data, err := cache.get(x.ctx, x.Key(sourcePrefix+sum), func() ([]byte, error) { return x.readSource(x.ctx, sum) })
	if err != nil {
		return nil, err
	}
	if off < 0 || off > int64(len(data)) || n < -1 || n > int64(len(data))-off {
		return nil, io.ErrUnexpectedEOF
	}
	data = data[off:]
	if n >= 0 {
		data = data[:n]
	}
	return data, nil
}
