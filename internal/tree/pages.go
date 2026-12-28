package tree

import (
	"bytes"
	"sort"

	"github.com/wolvever/packfs/internal/store"
	"golang.org/x/sync/errgroup"
)

// A key can hold several independently referenced pages. A later revision
// can replace one of them and still depend on the other ranges.
type pageID struct {
	key           string
	start, length int64
}

func (p *Page) identity() pageID { return pageID{p.Key, p.Start, p.Length} }

// Build the map in path order. Only immutable object writes can overlap.
// A failed batch leaves no published view or head.
func (x *Tx) savePages() ([]*Page, error) {
	writes, ctx := errgroup.WithContext(x.ctx)
	writes.SetLimit(4)
	var pages []*Page
	var key string
	var blocks [][]byte
	var first *Page
	size := 0
	flush := func() {
		data := blocks[0]
		if len(blocks) == 1 {
			first.Length = 0
		} else {
			data = bytes.Join(blocks, nil)
		}
		name := x.Key(key)
		writes.Go(func() error { return store.Save(ctx, x.DB, name, data, "") })
		blocks = nil
		size = 0
	}

outer:
	for _, p := range x.Pages {
		if !p.dirty {
			if p.Key != "" {
				pages = append(pages, p)
			}
			continue
		}
		names := make([]string, 0, len(p.rows))
		for k := range p.rows {
			names = append(names, k)
		}
		sort.Strings(names)
		for len(names) > 0 {
			n := min(pageSize, len(names))
			// Do not leave a one-row page after inserting into a full leaf.
			// Keep the initial bulk load dense and split existing leaves evenly.
			if p.Key != "" && n < len(names) {
				parts := (len(names) + pageSize - 1) / pageSize
				n = (len(names) + parts - 1) / parts
			}
			rows := make([]Entry, n)
			for i, k := range names[:n] {
				rows[i] = p.rows[k]
			}
			data := JSON(rows)
			if size > 0 && (!x.GroupPages || len(blocks) >= 8 || size+len(data) > 1<<20) {
				flush()
				if ctx.Err() != nil {
					break outer
				}
			}
			if size == 0 {
				key = "pages/" + ID()
			}
			page := &Page{Max: names[n-1], Key: key, Start: int64(size), Length: int64(len(data))}
			if size == 0 {
				first = page
			}
			pages = append(pages, page)
			blocks = append(blocks, data)
			size += len(data)
			names = names[n:]
		}
	}

	if size > 0 && ctx.Err() == nil {
		flush()
	}
	if err := writes.Wait(); err != nil {
		return nil, err
	}
	return pages, x.ctx.Err()
}
