package tree

import (
	"context"
	"io"
	"sort"
	"strings"
	"sync"

	"github.com/wolvever/packfs/sdk"
	"golang.org/x/sync/errgroup"
)

// Changes compares both revisions against one head, including retention.
// The first receipt identifies the current revision even on a cold node.
func (t *Tree) Changes(ctx context.Context, p, since, revision string) (packfs.Listing, error) {
	listing, _, err := t.ChangesWithDelta(ctx, p, since, revision, "")
	return listing, err
}

// ChangesWithDelta can stream one changed file against a cached base digest.
// Both the listing and the delta use the same retained revisions.
func (t *Tree) ChangesWithDelta(ctx context.Context, p, since, revision, digest string) (packfs.Listing, func(io.Writer) error, error) {
	return t.changes(ctx, p, since, revision, digest, "", 0)
}
func (t *Tree) changes(ctx context.Context, p, since, revision, digest, after string, limit int) (packfs.Listing, func(io.Writer) error, error) {
	if since == "" {
		return packfs.Listing{}, nil, packfs.Invalid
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
		return packfs.Listing{}, nil, err
	}
	if revision == "" && len(head.Head.History) != 0 && head.Head.History[0].ID == since {
		return packfs.Listing{Revision: since}, nil, nil
	}
	current, err := head.at(revision, pending)
	if err != nil {
		return packfs.Listing{}, nil, err
	}
	if current.ID != "0" && current.ID == since {
		return packfs.Listing{Revision: current.ID}, nil, nil
	}
	old, err := head.At(since)
	if err != nil {
		return packfs.Listing{}, nil, err
	}
	listing, err := current.diff(old, p, after, limit)
	if err != nil || len(listing.Files) != 1 || len(listing.Removed) != 0 ||
		!validDigest(digest) || !revisionID(since) || !revisionID(current.ID) {
		return listing, nil, err
	}
	f := listing.Files[0]
	if f.Path == p || !packfs.Under(f.Path, p) || f.Directory || f.Symlink != "" || !useBlocks(f.Size) {
		return listing, nil, nil
	}
	stream, err := current.prepareDelta(packfs.DeltaRequest{Path: f.Path, Revision: current.ID, Base: since, Digest: digest}, old)
	return listing, stream, err
}

// ChangesPage returns a path cursor. The HTTP handler binds it to the
// root, revisions and query before exposing it to the client.
func (t *Tree) ChangesPage(ctx context.Context, p, since, revision, after string, limit int) (packfs.Listing, error) {
	if limit <= 0 || limit > 10000 {
		return packfs.Listing{}, Bad
	}
	out, _, err := t.changes(ctx, p, since, revision, "", after, limit)
	return out, err
}

func (x *Tx) Diff(old *Tx, p string) (packfs.Listing, error) {
	return x.diff(old, p, "", 0)
}

// The two sorted streams skip shared leaves and stop one change past
// the requested page. A path and its descendants are separate intervals
// because /a.txt sorts between /a and /a/file.
func (x *Tx) diff(old *Tx, p, after string, limit int) (packfs.Listing, error) {
	out := packfs.Listing{Revision: x.ID}
	if !packfs.Valid(p) {
		return out, Bad
	}
	if x.ID == old.ID && x.ID != "" {
		return out, nil
	}
	before := diffStream(old, x, p, after)
	current := diffStream(x, old, p, after)
	// The net change is a lower bound on adds or removals for the whole
	// root. Avoid allocating a full result for sparse replacement edits.
	if p == "/" && x.Counts != nil && old.Counts != nil {
		delta := x.Counts.Files + x.Counts.Directories - old.Counts.Files - old.Counts.Directories
		capacity := 10000
		if limit > 0 {
			capacity = min(capacity, limit)
		}
		if delta > 0 {
			out.Files = make([]packfs.File, 0, min(capacity, delta, len(current.pages)*pageSize))
		}
		if delta < 0 {
			out.Removed = make([]string, 0, min(capacity, -delta, len(before.pages)*pageSize))
		}
	}
	last := ""
	for {
		left, err := before.peek(limit)
		if err != nil {
			return packfs.Listing{}, err
		}
		right, err := current.peek(limit)
		if err != nil {
			return packfs.Listing{}, err
		}
		if left == nil && right == nil {
			return out, nil
		}
		if left != nil && right != nil && left.Path == right.Path {
			before.rows = before.rows[1:]
			if *left == *right {
				current.rows = current.rows[1:]
				continue
			}
		}
		if limit > 0 && len(out.Files)+len(out.Removed) == limit {
			out.Next = last
			return out, nil
		}
		if right == nil || left != nil && left.Path < right.Path {
			last = left.Path
			out.Removed = append(out.Removed, last)
			before.rows = before.rows[1:]
		} else {
			last = right.Path
			out.Files = append(out.Files, *right)
			current.rows = current.rows[1:]
		}
	}
}

type fileStream struct {
	tx           *Tx
	scope, after string
	pages        []*Page
	rows         []packfs.File
	pending      [4][]packfs.File
}

func diffStream(tx, other *Tx, scope, after string) fileStream {
	s := fileStream{tx: tx, scope: scope, after: after}
	prefix := strings.TrimSuffix(scope, "/") + "/"
	start := sort.Search(len(tx.Pages), func(i int) bool { k := tx.Pages[i].Max; return k >= scope && k > after })
	otherPos := sort.Search(len(other.Pages), func(i int) bool { return other.Pages[i].Max >= scope && other.Pages[i].Max > after })
	for _, p := range tx.Pages[start:] {
		if p.Min > prefix+"\xff" {
			break
		}
		if p.Min > scope && p.Max < prefix {
			continue
		}
		for otherPos < len(other.Pages) && other.Pages[otherPos].Max < p.Max {
			otherPos++
		}
		if otherPos < len(other.Pages) && p.identity() == other.Pages[otherPos].identity() {
			continue
		}
		s.pages = append(s.pages, p)
	}
	return s
}

func (s *fileStream) peek(limit int) (*packfs.File, error) {
	for {
		for len(s.rows) > 0 {
			if packfs.Under(s.rows[0].Path, s.scope) {
				return &s.rows[0], nil
			}
			s.rows = s.rows[1:]
		}
		if s.pending[0] == nil {
			if len(s.pages) == 0 {
				return nil, nil
			}
			if err := s.tx.ctx.Err(); err != nil {
				return nil, err
			}
			n := min(len(s.pages), len(s.pending))
			if limit > 0 {
				n = min(n, 1+(limit-1)/pageSize)
			}
			if n == 1 {
				rows, err := s.tx.listPage(s.pages[0])
				if err != nil {
					return nil, err
				}
				s.pending[0] = rows
			} else {
				reader := *s.tx
				tasks, ctx := errgroup.WithContext(reader.ctx)
				reader.ctx = ctx
				for i := range n {
					tasks.Go(func() error {
						rows, err := reader.listPage(s.pages[i])
						s.pending[i] = rows
						return err
					})
				}
				if err := tasks.Wait(); err != nil {
					return nil, err
				}
			}
			s.pages = s.pages[n:]
		}
		s.rows = s.pending[0]
		copy(s.pending[:], s.pending[1:])
		s.pending[len(s.pending)-1] = nil
		if s.after != "" {
			i := sort.Search(len(s.rows), func(i int) bool { return s.rows[i].Path > s.after })
			s.rows = s.rows[i:]
			s.after = ""
		}
	}
}
