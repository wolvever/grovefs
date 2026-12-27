package tree

import (
	"container/list"
	"context"
	"fmt"
	"io"
	"sync"
)

type cachedPage struct {
	key  string
	data []byte
	done chan struct{}
	err  error
}

// Cache belongs to one backend. It only holds immutable, encoded data.
type Cache struct {
	mu          sync.Mutex
	pages       map[string]*list.Element
	lru         list.List
	used, limit int
}

func NewCache(limit int) *Cache { return &Cache{pages: map[string]*list.Element{}, limit: limit} }
func (x *Tx) cached(key string, off, n int64) ([]byte, error) {
	load := func() ([]byte, error) {
		r, _, e := x.DB.Get(x.ctx, x.Key(key), off, n)
		if e != nil {
			return nil, e
		}
		defer r.Close()
		return io.ReadAll(r)
	}
	if x.Cache == nil {
		return load()
	}
	return x.Cache.get(x.ctx, fmt.Sprintf("%s:%d:%d", x.Key(key), off, n), load)
}
func (c *Cache) get(ctx context.Context, k string, load func() ([]byte, error)) ([]byte, error) {
	c.mu.Lock()
	if el := c.pages[k]; el != nil {
		c.lru.MoveToFront(el)
		v := el.Value.(*cachedPage)
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-v.done:
			return v.data, v.err
		}
	}
	v := &cachedPage{key: k, done: make(chan struct{})}
	el := c.lru.PushFront(v)
	c.pages[k] = el
	c.mu.Unlock()
	data, err := load()
	c.mu.Lock()
	defer c.mu.Unlock()
	v.data, v.err = data, err
	close(v.done)
	if err != nil || len(data) > c.limit {
		delete(c.pages, k)
		c.lru.Remove(el)
		return data, err
	}
	c.used += len(data)
	for it := c.lru.Back(); it != nil && c.used > c.limit; {
		prev := it.Prev()
		p := it.Value.(*cachedPage)
		select {
		case <-p.done:
			delete(c.pages, p.key)
			c.lru.Remove(it)
			c.used -= len(p.data)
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
