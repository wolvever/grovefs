package tree

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/wolvever/packfs/internal/store"
)

type cachedPage struct {
	key    string
	data   any
	weight int
	done   chan struct{}
	err    error
}

// Cache belongs to one backend. Readers share immutable pages and byte ranges.
type Cache struct {
	sources     *Cache
	mu          sync.Mutex
	pages       map[string]*list.Element
	lru         list.List
	used, limit int
}

func NewCache(limit int) *Cache { return &Cache{pages: map[string]*list.Element{}, limit: limit} }

// A provider can report an error after the last byte. Preserve an
// earlier read error and never cache or publish a failed read.
func finishRead(body io.Closer, err error) error {
	if closeErr := body.Close(); err == nil {
		return closeErr
	}
	return err
}

func (x *Tx) cached(key string, off, n int64) ([]byte, error) {
	return x.cachedRange(key, off, n, func() ([]byte, error) {
		r, _, err := x.DB.Get(x.ctx, x.Key(key), off, n)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(r)
		err = finishRead(r, err)
		return data, err
	})
}

func (x *Tx) cachedRange(key string, off, n int64, load func() ([]byte, error)) ([]byte, error) {
	if sum, ok := strings.CutPrefix(key, sourcePrefix); ok {
		return x.sourceRange(sum, off, n)
	}
	if x.Cache == nil {
		return load()
	}
	object := x.Key(key)
	if data, err := x.residentRange(object, off, n); data != nil || err != nil {
		return data, err
	}
	return x.Cache.get(x.ctx, fmt.Sprintf("%s:%d:%d", object, off, n), load)
}

// Borrow a range only while reading it. Never cache the slice itself,
// which could keep a large pack alive after eviction.
func (x *Tx) residentRange(object string, off, n int64) ([]byte, error) {
	if x.Cache == nil || off < 0 || n <= 0 {
		return nil, nil
	}
	if err := x.ctx.Err(); err != nil {
		return nil, err
	}
	data := x.Cache.residentBytes(object + ":0:-1")
	if data == nil && off > 0 && off <= autoPackLimit-n {
		// Small verified edits already have a full copy for compaction.
		data = x.Cache.residentBytes("edit:" + object)
	}
	if data == nil {
		return nil, nil
	}
	if off > int64(len(data))-n {
		return nil, io.ErrUnexpectedEOF
	}
	return data[off : off+n : off+n], nil
}

// A previous full checkout may already hold the immutable pack. Reuse
// it without waiting for an unrelated full read or caching the slice.
func (c *Cache) residentBytes(key string) []byte {
	data, _ := c.resident(key).([]byte)
	return data
}

func (c *Cache) resident(key string) any {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.pages[key]; el != nil {
		p := el.Value.(*cachedPage)
		select {
		case <-p.done:
			c.lru.MoveToFront(el)
			return p.data
		default:
		}
	}
	return nil
}

func (c *Cache) get(ctx context.Context, k string, load func() ([]byte, error)) ([]byte, error) {
	return memo(c, ctx, k, func() ([]byte, int, error) {
		data, err := load()
		return data, len(data), err
	})
}

// A retry must see the complete live record, including any final read
// or close error. Only reuse the decode for identical bytes at this key.
// Decoders must not keep references to the pooled input.
func freshRecord[T any](ctx context.Context, t *Tree, name string, decode func([]byte) (T, error)) (T, error) {
	var zero T
	key := t.Key(name)
	r, _, err := t.DB.Get(ctx, key, 0, -1)
	if err != nil {
		return zero, metadataReadError(key, err)
	}
	buf := scanBuffers.Get().(*bytes.Buffer)
	buf.Reset()
	defer releaseScanBuffer(buf)
	_, err = buf.ReadFrom(r)
	if err = finishRead(r, err); err != nil {
		return zero, metadataReadError(key, err)
	}
	if t.Cache == nil {
		return decode(buf.Bytes())
	}
	return memo(t.Cache, ctx, "retry:"+key+":"+store.Hash(buf.Bytes()), func() (T, int, error) {
		data, err := decode(buf.Bytes())
		return data, 2*buf.Len() + 256, err
	})
}

// A nil loader checks the cache or joins a pending read without starting one.
// Charge keys, headers and empty values too. Failed fetches are never retained.
func memo[T any](c *Cache, ctx context.Context, k string, load func() (T, int, error)) (T, error) {
	var zero T
	if c == nil || c.limit <= 0 {
		if load == nil {
			return zero, nil
		}
		v, _, err := load()
		return v, err
	}
retry:
	c.mu.Lock()
	if el := c.pages[k]; el != nil {
		c.lru.MoveToFront(el)
		v := el.Value.(*cachedPage)
		c.mu.Unlock()
		// A completed hit need not register a waiter on the context.
		// Check cancellation even when both channels are ready.
		select {
		case <-v.done:
		default:
			select {
			case <-ctx.Done():
				return zero, ctx.Err()
			case <-v.done:
			}
		}
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		if v.err != nil {
			// An owner may abandon a speculative or sibling read. A
			// live waiter must not inherit the owner's cancellation.
			if errors.Is(v.err, context.Canceled) || errors.Is(v.err, context.DeadlineExceeded) {
				goto retry
			}
			return zero, v.err
		}
		return v.data.(T), nil
	}
	if load == nil {
		c.mu.Unlock()
		return zero, nil
	}
	v := &cachedPage{key: k, done: make(chan struct{})}
	el := c.lru.PushFront(v)
	c.pages[k] = el
	c.mu.Unlock()
	data, weight, err := load()
	weight += len(k) + 192
	c.mu.Lock()
	defer c.mu.Unlock()
	v.data, v.err, v.weight = data, err, weight
	close(v.done)
	if err != nil || weight > c.limit {
		delete(c.pages, k)
		c.lru.Remove(el)
		return data, err
	}
	c.used += weight
	for it := c.lru.Back(); it != nil && c.used > c.limit; {
		prev := it.Prev()
		p := it.Value.(*cachedPage)
		select {
		case <-p.done:
			delete(c.pages, p.key)
			c.lru.Remove(it)
			c.used -= p.weight
		default:
		}
		it = prev
	}
	return data, nil
}
func (x *Tx) prefetch(pages []*Page) error {
	var wg sync.WaitGroup
	errs := make([]error, len(pages))
	for i, p := range pages {
		if p.rows == nil {
			wg.Go(func() { errs[i] = x.load(p) })
		}
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}
