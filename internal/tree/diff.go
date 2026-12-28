package tree

import (
	"context"
	g "github.com/wolvever/packfs/sdk"
	"sort"
	"strings"
)

// Changes compares both revisions against one head, including retention.
// The first receipt identifies the current revision even on a cold node.
func (t *Tree) Changes(ctx context.Context, p, since, revision string) (g.Listing, error) {
	if since == "" {
		return g.Listing{}, g.Invalid
	}
	head, err := t.readHead(ctx)
	if err != nil {
		return g.Listing{}, err
	}
	if revision == "" && len(head.Head.History) != 0 && head.Head.History[0].ID == since {
		return g.Listing{Revision: since}, nil
	}
	current, err := head.At(revision)
	if err != nil {
		return g.Listing{}, err
	}
	if current.ID != "0" && current.ID == since {
		return g.Listing{Revision: current.ID}, nil
	}
	old, err := head.At(since)
	if err != nil {
		return g.Listing{}, err
	}
	return current.Diff(old, p)
}

func (x *Tx) Diff(old *Tx, p string) (g.Listing, error) {
	out := g.Listing{Revision: x.ID}
	if x.ID == old.ID && x.ID != "" {
		return out, nil
	}
	index := func(t *Tx) map[pageID]bool {
		keys := map[pageID]bool{}
		for _, v := range t.Pages {
			keys[v.identity()] = true
		}
		return keys
	}
	changed := func(t *Tx, skip map[pageID]bool) (map[string]g.File, error) {
		files := map[string]g.File{}
		for _, page := range t.Pages {
			if skip[page.identity()] {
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
