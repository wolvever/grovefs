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
	if !g.Valid(p) {
		return out, Bad
	}
	// The path and its children occupy two ranges. For example /a.txt
	// sorts between /a and /a/b. Keep a boundary page from each range.
	selectPages := func(t *Tx) []*Page {
		if p == "/" {
			return t.Pages
		}
		pages := t.Pages
		start := sort.Search(len(pages), func(i int) bool { return pages[i].Max >= p })
		prefix := p + "/"
		var selected []*Page
		for _, page := range pages[start:] {
			if page.Min > prefix+"\xff" {
				break
			}
			if page.Min <= p || page.Max >= prefix {
				selected = append(selected, page)
			}
			if page.Max >= prefix+"\xff" {
				break
			}
		}
		return selected
	}
	before, after := selectPages(old), selectPages(x)
	index := func(pages []*Page) map[pageID]bool {
		keys := map[pageID]bool{}
		for _, v := range pages {
			keys[v.identity()] = true
		}
		return keys
	}
	changed := func(t *Tx, pages []*Page, skip map[pageID]bool) (map[string]g.File, error) {
		files := map[string]g.File{}
		for _, page := range pages {
			if skip[page.identity()] {
				continue
			}
			rows, e := t.listPage(page)
			if e != nil {
				return nil, e
			}
			for _, v := range rows {
				k := v.Path
				if g.Under(k, p) {
					files[k] = v
				}
			}
		}
		return files, nil
	}
	a, e := changed(old, before, index(after))
	if e != nil {
		return out, e
	}
	b, e := changed(x, after, index(before))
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
