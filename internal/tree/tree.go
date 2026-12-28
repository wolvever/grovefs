// Package tree stores immutable pages. Each revision has a complete page map.
package tree

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/wolvever/packfs/internal/store"
	g "github.com/wolvever/packfs/sdk"
	"io"
	"maps"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
)

const pageSize = 512
const Lifetime = time.Hour

var Bad = g.Invalid
var Missing = store.Missing
var Conflict = store.Conflict

func ID() string { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func JSON(x any) []byte {
	b, err := json.Marshal(x)
	if err != nil {
		panic(err)
	}
	return b
}

type Segment struct {
	Prefix         *prefixState `json:"prefix,omitempty"`
	Key            string
	Offset, Length int64
	Method         uint16
	PackBytes      int64    `json:"packBytes,omitempty"`
	PartSize       int64    `json:"partSize,omitempty"`
	Parts          []string `json:"parts,omitempty"`
	RawName        string   `json:"rawName,omitempty"`
}
type Entry struct {
	g.File
	CRC  uint32
	Data []Segment
}
type Page struct {
	Max     string
	Key     string
	Start   int64 `json:"start,omitempty"`
	Length  int64 `json:"length,omitempty"`
	rows    map[string]Entry
	ordered []Entry
	dirty   bool
}
type Counts struct {
	Files       int
	Directories int
}
type View struct {
	Counts *Counts `json:"counts,omitempty"`
	g.Revision
	Pages []*Page
}
type Receipt struct {
	g.Revision
	Token, Hash string
}
type Head struct {
	History    []Receipt
	Blocks     []historyBlock `json:"blocks,omitempty"`
	Epoch      string
	Candidates string `json:"candidates,omitempty"`
}
type Tree struct {
	TrustClientSHA256 bool
	DB                store.Store
	Root              string
	Keep              int
	Cache             *Cache
}
type Tx struct {
	*Tree
	ctx  context.Context
	Head Head
	tag  string
	View
}

func (t *Tree) Key(key string) string { return t.Root + "/" + key }
func (t *Tree) Open(ctx context.Context, revision string) (*Tx, error) {
	x, err := t.readHead(ctx)
	if err != nil {
		return nil, err
	}
	return x.At(revision)
}

func (t *Tree) readHead(ctx context.Context) (*Tx, error) {
	x := &Tx{Tree: t, ctx: ctx}
	b, tag, digest, e := store.ReadHead(ctx, t.DB, t.Key("head"))
	if e != nil && !errors.Is(e, Missing) {
		return nil, e
	}
	if e == nil {
		// Always read the authoritative head. Only reuse a decoded value
		// after matching its exact bytes, including retention and GC state.
		h, err := memo(t.Cache, ctx, "head:"+t.Root+":"+digest, func() (Head, int, error) {
			var h Head
			err := json.Unmarshal(b, &h)
			return h, 2*len(b) + 256, err
		})
		if err != nil {
			return nil, err
		}
		x.Head = h
		// Receipts and history blocks are immutable. A commit prepends its
		// own records. Limit capacity so appending cannot touch another reader.
		x.Head.History = slices.Clip(h.History)
		x.Head.Blocks = slices.Clip(h.Blocks)
		x.tag = tag
	}
	return x, nil
}
func (x *Tx) At(revision string) (*Tx, error) {
	if isArchive(revision) {
		return x.openArchive(revision)
	}
	y := *x
	y.View = View{}
	if len(x.Head.History) == 0 && revision == "" {
		y.ID = "0"
		return &y, nil
	}
	records, e := x.receipts(revision, "", false)
	if e != nil {
		return nil, e
	}
	for _, r := range records {
		if revision == "" || r.ID == revision {
			key := x.Key("views/" + r.ID)
			view, err := memo(x.Cache, x.ctx, "view:"+key, func() (View, int, error) {
				var v View
				b, _, err := store.Read(x.ctx, x.DB, key)
				if err == nil {
					err = json.Unmarshal(b, &v)
				}
				return v, 2*len(b) + len(v.Pages)*128 + 256, err
			})
			if err != nil {
				return nil, err
			}
			// A transaction loads and edits its own descriptors and counts.
			// The cached view never points to mutable rows.
			y.View = view
			if view.Counts != nil {
				counts := *view.Counts
				y.Counts = &counts
			}
			pages := make([]Page, len(view.Pages))
			y.Pages = make([]*Page, len(pages))
			for i, p := range view.Pages {
				pages[i] = *p
				y.Pages[i] = &pages[i]
			}
			return &y, nil
		}
	}
	return nil, Missing
}
func (x *Tx) Check(base, token, hash string) (*g.Revision, error) {
	if len(token) > 128 {
		return nil, Bad
	}
	records, e := x.receipts("", token, false)
	if e != nil {
		return nil, e
	}
	for _, r := range records {
		if token != "" && r.Token == token {
			if r.Hash != hash {
				return nil, Conflict
			}
			return &r.Revision, nil
		}
	}
	if base != "" && base != x.ID {
		return nil, Conflict
	}
	return nil, nil
}
func (x *Tx) load(p *Page) error {
	if p.rows != nil {
		return nil
	}
	length := p.Length
	if length == 0 {
		length = -1
	}
	key := fmt.Sprintf("rows:%s:%d:%d", x.Key(p.Key), p.Start, length)
	type decoded struct {
		rows    map[string]Entry
		ordered []Entry
	}
	data, err := memo(x.Cache, x.ctx, key, func() (decoded, int, error) {
		r, _, err := x.DB.Get(x.ctx, x.Key(p.Key), p.Start, length)
		if err != nil {
			return decoded{}, 0, err
		}
		defer r.Close()
		b, err := io.ReadAll(r)
		if err != nil {
			return decoded{}, 0, err
		}
		var entries []Entry
		if err = json.Unmarshal(b, &entries); err != nil {
			return decoded{}, 0, err
		}
		m := make(map[string]Entry, len(entries))
		for _, v := range entries {
			m[v.Path] = v
		}
		// Current writers emit path order. Keep older unsorted pages readable.
		if len(m) != len(entries) {
			return decoded{}, 0, Bad
		}
		if !slices.IsSortedFunc(entries, comparePath) {
			slices.SortFunc(entries, comparePath)
		}
		return decoded{m, entries}, len(b)*2 + len(m)*448, nil
	})
	p.rows, p.ordered = data.rows, data.ordered
	return err
}

// Entries and segment slices are immutable. Clone only the first time a
// transaction changes this leaf, including during compaction.
func (p *Page) edit() {
	if !p.dirty && p.Key != "" {
		p.rows = maps.Clone(p.rows)
	}
	p.ordered = nil
	p.dirty = true
}
func (x *Tx) page(name string) (*Page, error) {
	if len(x.Pages) == 0 {
		x.Pages = []*Page{{rows: map[string]Entry{}}}
	}
	i := sort.Search(len(x.Pages), func(i int) bool { return x.Pages[i].Max >= name })
	p := x.Pages[min(i, len(x.Pages)-1)]
	return p, x.load(p)
}
func (x *Tx) Lookup(name string) (Entry, error) {
	if !g.Valid(name) {
		return Entry{}, Bad
	}
	if name == "/" {
		return Entry{File: g.File{Path: "/", Directory: true}}, nil
	}
	p, e := x.page(name)
	if e != nil {
		return Entry{}, e
	}
	v, ok := p.rows[name]
	if !ok {
		return Entry{}, Missing
	}
	return v, nil
}

// Only pre-counter revisions need a one-time inventory on their first write.
func (x *Tx) count(directory bool, delta int) error {
	if x.Counts == nil {
		c := new(Counts)
		for _, p := range x.Pages {
			if e := x.load(p); e != nil {
				return e
			}
			for _, r := range p.rows {
				if r.Directory {
					c.Directories++
				} else {
					c.Files++
				}
			}
		}
		x.Counts = c
	}
	if directory {
		if delta > 0 && x.Counts.Directories >= g.MaxDirectories {
			return g.TooManyDirs
		}
		x.Counts.Directories += delta
	} else {
		if delta > 0 && x.Counts.Files >= g.MaxFiles {
			return g.TooManyFiles
		}
		x.Counts.Files += delta
	}
	return nil
}

func (x *Tx) Set(v Entry) error {
	if !g.Valid(v.Path) || v.Path == "/" {
		return Bad
	}
	if parent := path.Dir(v.Path); parent != "/" {
		d, e := x.Lookup(parent)
		if errors.Is(e, Missing) {
			e = x.Set(Entry{File: g.File{Path: parent, Directory: true}})
		} else if e == nil && !d.Directory {
			return Conflict
		}
		if e != nil {
			return e
		}
	}
	p, e := x.page(v.Path)
	if e != nil {
		return e
	}
	if old, ok := p.rows[v.Path]; ok {
		if old.Directory != v.Directory {
			return Conflict
		}
		if old.File == v.File {
			return nil
		}
	} else if e = x.count(v.Directory, 1); e != nil {
		return e
	}
	p.edit()
	p.rows[v.Path] = v
	return nil
}
func (x *Tx) Erase(name string) error {
	p, e := x.page(name)
	if e != nil {
		return e
	}
	if old, ok := p.rows[name]; ok {
		if e = x.count(old.Directory, -1); e != nil {
			return e
		}
		p.edit()
		delete(p.rows, name)
	}
	return nil
}

func comparePath(a, b Entry) int { return strings.Compare(a.Path, b.Path) }

// Scan visits only pages intersecting the directory prefix.
func (x *Tx) Scan(dir, after string, limit int) ([]Entry, error) {
	if !g.Valid(dir) {
		return nil, Bad
	}
	prefix := strings.TrimSuffix(dir, "/") + "/"
	var capacity int
	if dir == "/" && x.Counts != nil {
		capacity = min(10000, x.Counts.Files+x.Counts.Directories)
		if after != "" {
			first := sort.Search(len(x.Pages), func(i int) bool { return x.Pages[i].Max > after })
			capacity = min(capacity, (len(x.Pages)-first)*pageSize)
		}
		if limit > 0 {
			capacity = min(capacity, limit)
		}
	} else if limit > 0 {
		capacity = min(pageSize, limit)
	}
	out := make([]Entry, 0, max(0, capacity))
	for i, p := range x.Pages {
		if i < len(x.Pages)-1 && (p.Max < prefix || p.Max <= after) {
			continue
		}
		if x.Cache != nil && p.rows == nil && (limit == 0 || limit-len(out) > pageSize) {
			end := i
			for end < len(x.Pages) && end < i+6 {
				end++
				if x.Pages[end-1].Max >= prefix+"\xff" || limit > 0 && (end-i)*pageSize >= limit-len(out) {
					break
				}
			}
			if e := x.prefetch(x.Pages[i:end]); e != nil {
				return nil, e
			}
		}
		if e := x.load(p); e != nil {
			return nil, e
		}
		if p.ordered != nil {
			// Copy only the requested range. Archive callers reorder their result.
			first := sort.Search(len(p.ordered), func(i int) bool {
				k := p.ordered[i].Path
				return k >= prefix && k > after
			})
			end := len(p.ordered)
			if limit > 0 {
				end = first + min(end-first, limit-len(out))
			}
			if dir != "/" {
				end = first + sort.Search(end-first, func(i int) bool { return !strings.HasPrefix(p.ordered[first+i].Path, prefix) })
			}
			out = append(out, p.ordered[first:end]...)
		} else {
			// Pending edits invalidate the sorted slice until publication.
			start := len(out)
			for k, v := range p.rows {
				if k > after && strings.HasPrefix(k, prefix) {
					out = append(out, v)
				}
			}
			slices.SortFunc(out[start:], comparePath)
		}
		if limit > 0 && len(out) >= limit {
			return out[:limit], nil
		}
		if p.Max >= prefix+"\xff" {
			break
		}
	}
	return out, nil
}
func (x *Tx) Remove(name string, recursive, keep bool) error {
	v, e := x.Lookup(name)
	if e != nil {
		return e
	}
	if name == "/" && !keep || keep && !v.Directory {
		return Bad
	}
	if v.Directory {
		rows, e := x.Scan(name, "", 0)
		if e != nil {
			return e
		}
		if !recursive && len(rows) > 0 {
			return Conflict
		}
		for _, r := range rows {
			if e = x.Erase(r.Path); e != nil {
				return e
			}
		}
	}
	if !keep {
		return x.Erase(name)
	}
	return nil
}
func (x *Tx) Copy(op g.Operation, move bool) error {
	if !g.Valid(op.To) || !g.Valid(op.Path) || move && op.Revision != "" || g.Under(op.To, op.Path) && op.To != op.Path || g.Under(op.Path, op.To) && op.To != op.Path || op.Path == op.To && (op.Revision == "" || !op.Overwrite) {
		return Bad
	}
	src, e := x.At(op.Revision)
	if e != nil {
		return e
	}
	v, e := src.Lookup(op.Path)
	if e != nil {
		return e
	}
	rows, e := src.Scan(op.Path, "", 0)
	if e != nil {
		return e
	}
	if _, e = x.Lookup(op.To); e == nil {
		if !op.Overwrite {
			return Conflict
		}
		if e = x.Remove(op.To, true, op.To == "/"); e != nil {
			return e
		}
	} else if !errors.Is(e, Missing) {
		return e
	}
	if move {
		if e = x.Remove(op.Path, true, false); e != nil {
			return e
		}
	}
	for _, r := range append([]Entry{v}, rows...) {
		r.Path = path.Join(op.To, strings.TrimPrefix(r.Path, op.Path))
		if r.Path != "/" {
			if e = x.Set(r); e != nil {
				return e
			}
		}
	}
	return nil
}
func (x *Tx) Commit(token, hash string) (g.Revision, error) {
	var pages []*Page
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
			key := "pages/" + ID()
			if e := store.Save(x.ctx, x.DB, x.Key(key), JSON(rows), ""); e != nil {
				return g.Revision{}, e
			}
			pages = append(pages, &Page{Max: names[n-1], Key: key})
			names = names[n:]
		}
	}
	rev := g.Revision{ID: ID(), Parent: x.ID, Created: time.Now().UTC()}
	if e := store.Save(x.ctx, x.DB, x.Key("views/"+rev.ID), JSON(View{Revision: rev, Pages: pages, Counts: x.Counts}), ""); e != nil {
		return rev, e
	}
	h := x.Head
	h.History = append([]Receipt{{rev, token, hash}}, h.History...)
	if e := x.rotate(&h); e != nil {
		return rev, e
	}
	err := store.Save(x.ctx, x.DB, x.Key("head"), JSON(h), x.tag)
	return rev, err
}

// Collect first changes the head generation. A writer with an older view must retry.
// Writers can only reference retained views or objects in a fresh upload.
func (t *Tree) Collect(ctx context.Context, now time.Time) (int, error) {
	x, e := t.Open(ctx, "")
	if e != nil {
		return 0, e
	}
	live := map[string]bool{}
	records, e := x.History()
	if e != nil {
		return 0, e
	}
	for _, b := range x.Head.Blocks {
		live[b.Key] = true
	}
	// Expand receipts once for this pass. Keep the original head for CAS.
	scan := *x
	scan.Head.History = records
	scan.Head.Blocks = nil
	for _, r := range records {
		v, e := scan.At(r.ID)
		if e != nil {
			return 0, e
		}
		live["views/"+r.ID] = true
		for _, p := range v.Pages {
			if live[p.Key] {
				continue
			}
			live[p.Key] = true
			if e = v.load(p); e != nil {
				return 0, e
			}
			for _, row := range p.rows {
				for _, s := range row.Data {
					if live[s.Key] {
						continue
					}
					live[s.Key] = true
					if blocked(s.Key) {
						r, e := v.recipe(s.Key)
						if e != nil {
							return 0, e
						}
						for _, b := range r.Blocks {
							live[b.Key] = true
						}
					}
				}
			}
		}
	}
	// A previously live object may be old. Start the grace period when it
	// first becomes unreachable, and recheck against a fresh retained set.
	prior := map[string]time.Time{}
	old := x.Head.Candidates
	if old != "" {
		raw, _, err := store.Read(ctx, t.DB, t.Key(old))
		if err != nil {
			return 0, err
		}
		if err = json.Unmarshal(raw, &prior); err != nil {
			return 0, err
		}
	}
	next := map[string]time.Time{}
	var remove []string
	e = t.DB.Walk(ctx, t.Key(""), func(key string, modified time.Time) error {
		if !strings.HasPrefix(key, t.Key("")) {
			return nil
		}
		k := strings.TrimPrefix(key, t.Key(""))
		if live[k] || modified.After(now.Add(-Lifetime*2)) || !(strings.HasPrefix(k, "history/") || strings.HasPrefix(k, "pages/") || strings.HasPrefix(k, "views/") || strings.HasPrefix(k, "uploads/") || strings.HasPrefix(k, "gc/") && k != old) {
			return nil
		}
		first, found := prior[k]
		if !found {
			first = now
		}
		if now.Sub(first) >= 24*time.Hour {
			remove = append(remove, key)
		} else {
			next[k] = first
		}
		return nil
	})
	if e != nil {
		return 0, e
	}
	x.Head.Candidates = ""
	if len(next) > 0 {
		x.Head.Candidates = "gc/" + ID()
		if e = store.Save(ctx, t.DB, t.Key(x.Head.Candidates), JSON(next), ""); e != nil {
			return 0, e
		}
	}
	x.Head.Epoch = ID()
	if e = store.Save(ctx, t.DB, t.Key("head"), JSON(x.Head), x.tag); e != nil {
		return 0, e
	}
	if old != "" {
		_ = t.DB.Delete(ctx, t.Key(old))
	}
	for i, key := range remove {
		if e = t.DB.Delete(ctx, key); e != nil && !errors.Is(e, Missing) {
			return i, e
		}
	}
	return len(remove), nil
}
