// Package tree stores immutable pages. Each revision has a complete page map.
package tree

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/wolvever/grovefs/internal/store"
	g "github.com/wolvever/grovefs/sdk"
	"io"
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
	Key            string
	Offset, Length int64
	Method         uint16
	RawName        string `json:"rawName,omitempty"`
}
type Entry struct {
	g.File
	CRC  uint32
	Data []Segment
}
type Page struct {
	Max    string
	Key    string
	Start  int64 `json:"start,omitempty"`
	Length int64 `json:"length,omitempty"`
	rows   map[string]Entry
	dirty  bool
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
	History []Receipt
	Epoch   string
}
type Tree struct {
	DB   store.Store
	Root string
	Keep int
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
	x := &Tx{Tree: t, ctx: ctx}
	b, tag, e := store.Read(ctx, t.DB, t.Key("head"))
	if e != nil && !errors.Is(e, Missing) {
		return nil, e
	}
	if e == nil {
		if e = json.Unmarshal(b, &x.Head); e != nil {
			return nil, e
		}
		x.tag = tag
	}
	return x.At(revision)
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
	for _, r := range x.Head.History {
		if revision == "" || r.ID == revision {
			b, _, e := store.Read(x.ctx, x.DB, x.Key("views/"+r.ID))
			if e != nil {
				return nil, e
			}
			if e = json.Unmarshal(b, &y.View); e != nil {
				return nil, e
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
	for _, r := range x.Head.History {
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
	r, _, err := x.DB.Get(x.ctx, x.Key(p.Key), p.Start, length)
	if err != nil {
		return err
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	var rows []Entry
	if err = json.Unmarshal(b, &rows); err != nil {
		return err
	}
	p.rows = make(map[string]Entry, len(rows))
	for _, r := range rows {
		p.rows[r.Path] = r
	}
	return nil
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
	p.rows[v.Path] = v
	p.dirty = true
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
		delete(p.rows, name)
		p.dirty = true
	}
	return nil
}

// Scan visits only pages intersecting the directory prefix.
func (x *Tx) Scan(dir, after string, limit int) ([]Entry, error) {
	if !g.Valid(dir) {
		return nil, Bad
	}
	prefix := strings.TrimSuffix(dir, "/") + "/"
	out := []Entry{}
	for i, p := range x.Pages {
		if i < len(x.Pages)-1 && (p.Max < prefix || p.Max <= after) {
			continue
		}
		if e := x.load(p); e != nil {
			return nil, e
		}
		start := len(out)
		for k, v := range p.rows {
			if k > after && strings.HasPrefix(k, prefix) {
				out = append(out, v)
			}
		}
		slices.SortFunc(out[start:], func(a, b Entry) int { return strings.Compare(a.Path, b.Path) })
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
	if x.Keep > 0 && len(h.History) > x.Keep {
		h.History = h.History[:x.Keep]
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
	for _, r := range x.Head.History {
		v, e := x.At(r.ID)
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
					live[s.Key] = true
				}
			}
		}
	}
	x.Head.Epoch = ID()
	if e = store.Save(ctx, t.DB, t.Key("head"), JSON(x.Head), x.tag); e != nil {
		return 0, e
	}
	count := 0
	e = t.DB.Walk(ctx, t.Key(""), func(key string, modified time.Time) error {
		name := strings.TrimPrefix(key, t.Key(""))
		if live[name] || !modified.Before(now.Add(-24*time.Hour)) {
			return nil
		}
		if strings.HasPrefix(name, "pages/") || strings.HasPrefix(name, "views/") || strings.HasPrefix(name, "uploads/") {
			if e := t.DB.Delete(ctx, key); e != nil && !errors.Is(e, Missing) {
				return e
			}
			count++
		}
		return nil
	})
	return count, e
}
