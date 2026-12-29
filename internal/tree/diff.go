package tree

import (
	"context"
	"io"
	"sort"
	"strings"
	"sync"

	g "github.com/wolvever/packfs/sdk"
	"golang.org/x/sync/errgroup"
)

// Changes compares both revisions against one head, including retention.
// The first receipt identifies the current revision even on a cold node.
func (t *Tree) Changes(ctx context.Context, p, since, revision string) (g.Listing, error) {
	listing, _, err := t.ChangesWithDelta(ctx, p, since, revision, "")
	return listing, err
}

// ChangesWithDelta can stream one changed file against a cached base digest.
// Both the listing and the delta use the same retained revisions.
func (t *Tree) ChangesWithDelta(ctx context.Context, p, since, revision, digest string) (g.Listing, func(io.Writer) error, error) {
	if since == "" {
		return g.Listing{}, nil, g.Invalid
	}
	// A pinned checkout knows the immutable view ID. Read only that
	// root-scoped metadata alongside the head. at still checks retention
	// before using the result or following any page or data reference.
	var pending func() (View, error)
	if t.Cache != nil && revision != since && revisionID(revision) && revisionID(since) {
		viewCtx, cancel := context.WithCancel(ctx)
		var wg sync.WaitGroup
		pending = sync.OnceValues(func() (View, error) { return t.loadView(viewCtx, revision) })
		wg.Go(func() { pending() })
		defer func() { cancel(); wg.Wait() }()
	}
	head, err := t.readHead(ctx)
	if err != nil {
		return g.Listing{}, nil, err
	}
	if revision == "" && len(head.Head.History) != 0 && head.Head.History[0].ID == since {
		return g.Listing{Revision: since}, nil, nil
	}
	current, err := head.at(revision, pending)
	if err != nil {
		return g.Listing{}, nil, err
	}
	if current.ID != "0" && current.ID == since {
		return g.Listing{Revision: current.ID}, nil, nil
	}
	old, err := head.At(since)
	if err != nil {
		return g.Listing{}, nil, err
	}
	listing, err := current.Diff(old, p)
	if err != nil || len(listing.Files) != 1 || len(listing.Removed) != 0 ||
		!validDigest(digest) || !revisionID(since) || !revisionID(current.ID) {
		return listing, nil, err
	}
	f := listing.Files[0]
	if f.Path == p || !g.Under(f.Path, p) || f.Directory || f.Symlink != "" || !useBlocks(f.Size) {
		return listing, nil, nil
	}
	stream, err := current.prepareDelta(g.DeltaRequest{Path: f.Path, Revision: current.ID, Base: since, Digest: digest}, old)
	return listing, stream, err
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
		// Adjacent pages often share an object. Keep each group together
		// and overlap only independent reads. Sparse edits stay synchronous.
		var groups [][]*Page
		for _, page := range pages {
			if skip[page.identity()] {
				continue
			}
			n := len(groups)
			if n == 0 || page.Key != groups[n-1][0].Key {
				groups = append(groups, []*Page{page})
			} else {
				groups[n-1] = append(groups[n-1], page)
			}
		}
		var mu sync.Mutex
		load := func(reader *Tx, group []*Page) error {
			for _, page := range group {
				if err := reader.ctx.Err(); err != nil {
					return err
				}
				rows, err := reader.listPage(page)
				if err != nil {
					return err
				}
				mu.Lock()
				for _, v := range rows {
					if g.Under(v.Path, p) {
						files[v.Path] = v
					}
				}
				mu.Unlock()
			}
			return nil
		}
		if len(groups) == 0 {
			return files, nil
		}
		if len(groups) == 1 {
			return files, load(t, groups[0])
		}
		tasks, ctx := errgroup.WithContext(t.ctx)
		reader := *t
		reader.ctx = ctx
		tasks.SetLimit(4)
		for _, group := range groups {
			if ctx.Err() != nil {
				break
			}
			tasks.Go(func() error { return load(&reader, group) })
		}
		if err := tasks.Wait(); err != nil {
			return nil, err
		}
		return files, t.ctx.Err()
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
