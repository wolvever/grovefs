package tree

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	g "github.com/wolvever/packfs/sdk"
	"golang.org/x/sync/errgroup"
)

// Files lists a published view. Keep only the public fields in the cache.
// Scans for mutation or export still need the complete entries and segments.
func (x *Tx) Files(dir, after string, limit int) ([]g.File, error) {
	if !g.Valid(dir) || limit < 1 {
		return nil, Bad
	}
	prefix := strings.TrimSuffix(dir, "/") + "/"
	start := sort.Search(len(x.Pages), func(i int) bool { k := x.Pages[i].Max; return k >= prefix && k > after })
	out := make([]g.File, 0, min(limit, (len(x.Pages)-start)*pageSize))
	for start < len(x.Pages) {
		n := min(6, len(x.Pages)-start, 1+(limit-len(out)-1)/pageSize)
		var rows [6][]g.File
		var tasks errgroup.Group
		for i := 0; i < n; i++ {
			p := x.Pages[start+i]
			if p.Max >= prefix+"\xff" {
				n = i + 1
			}
			read := func() error {
				entries, e := x.listPage(p)
				rows[i] = entries
				return e
			}
			if n == 1 {
				if err := read(); err != nil {
					return nil, err
				}
			} else {
				tasks.Go(read)
			}
		}
		if err := tasks.Wait(); err != nil {
			return nil, err
		}
		for _, page := range rows[:n] {
			first := sort.Search(len(page), func(i int) bool { return page[i].Path >= prefix && page[i].Path > after })
			for _, v := range page[first:] {
				if !strings.HasPrefix(v.Path, prefix) {
					return out, nil
				}
				out = append(out, v)
				if len(out) == limit {
					return out, nil
				}
			}
		}
		start += n
		if x.Pages[start-1].Max >= prefix+"\xff" {
			break
		}
	}
	return out, nil
}

func (x *Tx) listPage(p *Page) ([]g.File, error) {
	if p.dirty {
		return nil, Bad
	}
	key := fmt.Sprintf("files:%s:%d:%d", x.Key(p.Key), p.Start, p.Length)
	return memo(x.Cache, x.ctx, key, func() ([]g.File, int, error) {
		data, err := x.pageBytes(p, true)
		if err != nil {
			return nil, 0, err
		}
		rows := make([]g.File, 0, min(pageSize, len(data)/100))
		if err := json.Unmarshal(data, &rows); err != nil {
			return nil, 0, err
		}
		compare := func(a, b g.File) int { return strings.Compare(a.Path, b.Path) }
		if !slices.IsSortedFunc(rows, compare) {
			slices.SortFunc(rows, compare)
		}
		size := cap(rows) * 96
		for i, v := range rows {
			if i > 0 && rows[i-1].Path == v.Path {
				return nil, 0, Bad
			}
			size += len(v.Path) + len(v.Digest) + len(v.Verification)
		}
		return rows, size, nil
	})
}
