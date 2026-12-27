package tree

import (
	g "github.com/wolvever/packfs/sdk"
	"sort"
	"strings"
)

func (x *Tx) Diff(old *Tx, p string) (g.Listing, error) {
	out := g.Listing{Revision: x.ID}
	if x.ID == old.ID && x.ID != "" {
		return out, nil
	}
	index := func(t *Tx) map[string]bool {
		keys := map[string]bool{}
		for _, v := range t.Pages {
			keys[v.Key] = true
		}
		return keys
	}
	changed := func(t *Tx, skip map[string]bool) (map[string]g.File, error) {
		files := map[string]g.File{}
		for _, page := range t.Pages {
			if skip[page.Key] {
				continue
			}
			if e := t.load(page); e != nil {
				return nil, e
			}
			for k, v := range page.rows {
				if g.Under(k, p) {
					files[k] = v.File
				}
			}
		}
		return files, nil
	}
	a, e := changed(old, index(x))
	if e != nil {
		return out, e
	}
	b, e := changed(x, index(old))
	if e != nil {
		return out, e
	}
	for k, f := range b {
		if a[k] != f {
			out.Files = append(out.Files, f)
		}
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			out.Removed = append(out.Removed, k)
		}
	}
	sort.Slice(out.Files, func(i, j int) bool { return strings.Compare(out.Files[i].Path, out.Files[j].Path) < 0 })
	sort.Strings(out.Removed)
	return out, nil
}
