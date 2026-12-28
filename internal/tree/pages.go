package tree

import (
	"bytes"
	"compress/zlib"
	"io"
	"sort"
	"strings"
	"sync"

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
			if x.GroupPages {
				data = encodePage(data)
			}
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

// Old pages are JSON arrays. A compressed frame is self-contained so that
// point reads and immutable references can continue to use byte ranges.
const pageMagic = "PFZ1"
const maxPlainPage = 8 << 20

var pageEncoders = sync.Pool{New: func() any {
	w, _ := zlib.NewWriterLevel(io.Discard, zlib.BestSpeed)
	return w
}}

func encodePage(src []byte) []byte {
	if len(src) < 4096 || len(src) > maxPlainPage {
		return src
	}
	var dst bytes.Buffer
	dst.WriteString(pageMagic)
	w := pageEncoders.Get().(*zlib.Writer)
	w.Reset(&dst)
	_, err := w.Write(src)
	closeErr := w.Close()
	w.Reset(io.Discard)
	pageEncoders.Put(w)
	if err != nil || closeErr != nil || dst.Len() >= len(src) {
		return src
	}
	return dst.Bytes()
}

func decodePage(data []byte) ([]byte, error) {
	if !bytes.HasPrefix(data, []byte(pageMagic)) {
		return data, nil
	}
	src := bytes.NewReader(data[len(pageMagic):])
	r, e := zlib.NewReader(src)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	b, e := io.ReadAll(io.LimitReader(r, maxPlainPage+1))
	if e != nil {
		return nil, e
	}
	if len(b) > maxPlainPage || src.Len() != 0 {
		return nil, Bad
	}
	return b, nil
}

// A listing can use several ranges of a grouped page object. Share the
// bounded read across those requests. Archive indexes can be much larger.
func (x *Tx) pageBytes(p *Page, listing bool) ([]byte, error) {
	key := x.Key(p.Key)
	if p.Start < 0 || p.Length < 0 {
		return nil, Bad
	}
	if listing && p.Length > 0 && strings.HasPrefix(p.Key, "pages/") && x.Cache != nil {
		data, e := x.Cache.get(x.ctx, "group:"+key, func() ([]byte, error) {
			r, _, err := x.DB.Get(x.ctx, key, 0, -1)
			if err != nil {
				return nil, err
			}
			defer r.Close()
			b, err := io.ReadAll(io.LimitReader(r, (1<<20)+1))
			if len(b) > 1<<20 {
				return nil, Bad
			}
			return b, err
		})
		if e != nil {
			return nil, e
		}
		if p.Start > int64(len(data))-p.Length {
			return nil, Bad
		}
		return decodePage(data[p.Start : p.Start+p.Length])
	}
	length := p.Length
	if length == 0 {
		length = -1
	}
	r, _, err := x.DB.Get(x.ctx, key, p.Start, length)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if length > 0 && int64(len(b)) != length {
		return nil, io.ErrUnexpectedEOF
	}
	return decodePage(b)
}
