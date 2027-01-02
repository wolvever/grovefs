// Package tree stores immutable pages. Each revision has a complete page map.
package tree

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
	"golang.org/x/sync/errgroup"
)

const pageSize = 512
const Lifetime = time.Hour

var Bad = api.Invalid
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
	Prefix    *prefixState `json:"prefix,omitempty"`
	Key       string
	Offset    int64    `json:",omitempty"`
	Length    int64    `json:",omitempty"`
	Method    uint16   `json:",omitempty"`
	PackBytes int64    `json:"packBytes,omitempty"`
	PartSize  int64    `json:"partSize,omitempty"`
	Parts     []string `json:"parts,omitempty"`
}
type Entry struct {
	api.File
	CRC  uint32    `json:",omitempty"`
	Data []Segment `json:",omitempty"`
}
type Page struct {
	Min      string `json:"min,omitempty"`
	Max      string `json:"max"`
	Key      string `json:"key"`
	SHA256   string `json:"sha256,omitempty"`
	Start    int64  `json:"start,omitempty"`
	Length   int64  `json:"length,omitempty"`
	rows     map[string]Entry
	ordered  []Entry
	dirty    bool
	replaced bool
}
type Counts struct {
	Files       int `json:"files"`
	Directories int `json:"directories"`
}
type View struct {
	FormatVersion int     `json:"formatVersion,omitempty"`
	Counts        *Counts `json:"counts,omitempty"`
	api.Revision
	Pages []*Page `json:"pages"`
	// One-based indexes of recently replaced leaves. Layout hints only.
	LastEdit    int   `json:"lastEdit,omitempty"`
	RecentEdits []int `json:"recentEdits,omitempty"`
}
type Receipt struct {
	api.Revision
	Token string `json:"token,omitempty"`
	Hash  string `json:"hash,omitempty"`
}
type Head struct {
	SnapshotPolicy string
	Replay         bool
	Linked         bool
	History        []Receipt
	Blocks         []historyBlock `json:"blocks,omitempty"`
	Epoch          string
	Candidates     string `json:"candidates,omitempty"`
}
type Tree struct {
	Snapshot          *SnapshotTarget
	Recoverable       bool // Only the initial LinkZIP can enable replay.
	SourceZIPs        map[string]string
	SourceDB          store.Store
	GroupPages        bool
	ReuseChunks       bool
	ChunkCloud        bool
	TrustClientSHA256 bool
	DB                store.Store
	Root              string
	Keep              int
	Cache             *Cache
}
type Tx struct {
	expires    time.Time // Earliest ticket deadline, if this edit uses uploads.
	linkZIP    bool
	rebuilding *Receipt
	replay     replayLog
	*Tree
	ctx        context.Context
	Head       Head
	tag        string
	headDigest string // Exact bytes observed by loadHead, independent of the store tag.
	View
}

func (t *Tree) Key(key string) string { return t.Root + "/" + key }
func (t *Tree) Open(ctx context.Context, revision string) (*Tx, error) {
	return t.open(ctx, revision, "")
}

func (t *Tree) open(ctx context.Context, revision, base string) (*Tx, error) {
	return t.openRequest(ctx, revision, base, "")
}

func (t *Tree) openRequest(ctx context.Context, revision, base, token string) (*Tx, error) {
	// A pinned read names its view. A conditional edit can predict the
	// current view, but only the authoritative head can confirm it.
	hint := revision
	if hint == "" {
		hint = base
	}
	var pending func() (View, error)
	var cancel context.CancelFunc
	if _, cloud := t.DB.(store.Direct); cloud && revisionID(hint) && (base != "" || t.Cache != nil) {
		// Only overlap actual I/O. Retention and the receipt still come
		// from the authoritative head, even on an immutable view hit.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if v, ok := t.Cache.resident("view:" + t.Key("views/"+hint)).(View); ok {
			pending = func() (View, error) { return v, ctx.Err() }
		} else {
			var child context.Context
			child, cancel = context.WithCancel(ctx)
			var wg sync.WaitGroup
			pending = t.prefetchView(child, &wg, hint)
			defer func() { cancel(); wg.Wait() }()
		}
	}
	x, err := t.loadHead(ctx, base, token)
	if err != nil {
		return nil, err
	}
	if base != "" && (len(x.Head.History) == 0 || x.Head.History[0].ID != base) {
		if token != "" && len(x.Head.History) != 0 {
			// Both conditional writers call Check with this nonempty
			// base. A head-only transaction has no ID, so Check can
			// only return a verified receipt or an error. Do not load
			// an editable copy of the tip before checking it again.
			return x, nil
		}
		// A stale base can still be an idempotent retry. Let Check resolve
		// it against the current revision, even if the old view is missing.
		if cancel != nil {
			cancel()
		}
		pending = nil
	}
	return x.at(revision, pending)
}

func (t *Tree) prefetchView(ctx context.Context, wg *sync.WaitGroup, id string) func() (View, error) {
	load := sync.OnceValues(func() (View, error) { return t.loadView(ctx, id) })
	wg.Go(func() { load() })
	return load
}

func (t *Tree) readHead(ctx context.Context) (*Tx, error) {
	return t.loadHead(ctx, "", "")
}

func (t *Tree) loadHead(ctx context.Context, base, token string) (*Tx, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// A first sync usually needs both GET head and LIST the root. The base
	// is only a hint. A retry can find a published head, which takes precedence.
	var pending chan error
	var cancel context.CancelFunc
	if _, direct := t.DB.(store.Direct); direct && base == "0" {
		var scanCtx context.Context
		scanCtx, cancel = context.WithCancel(ctx)
		defer cancel()
		pending = make(chan error, 1)
		go func() { pending <- t.scanRoot(scanCtx) }()
	}
	// Head decoders own their strings. Reuse only the input buffer, never
	// a previous observation of the mutable head.
	buf := scanBuffers.Get().(*bytes.Buffer)
	defer releaseScanBuffer(buf)
	b, tag, digest, e := store.ReadHeadInto(ctx, t.DB, t.Key("head"), buf)
	var scanErr error
	if pending != nil {
		if !errors.Is(e, Missing) {
			cancel()
		}
		scanErr = <-pending
	}
	if errors.Is(e, Missing) {
		// A missing head with surviving objects must never look like an empty
		// directory to a reader or a client preparing a mirror operation.
		if pending == nil {
			scanErr = t.scanRoot(ctx)
		}
		x := &Tx{Tree: t, ctx: ctx}
		if err := x.checkNewRoot(scanErr); err != nil {
			return nil, err
		}
		return x, nil
	}
	if e != nil {
		return nil, e
	}
	// Always read the authoritative head. Only reuse a decoded value
	// after matching its exact bytes, including retention and GC state.
	h, err := t.cachedHead(ctx, b, digest, nil)
	if err != nil {
		return nil, err
	}
	// Only reserveRoot can persist an empty head. A missing epoch or
	// pending collection cannot describe an interrupted first write.
	if len(h.History) == 0 && (!revisionID(h.Epoch) || h.Candidates != "") {
		return nil, errMetadata
	}
	if !t.acceptsHead(h) {
		return nil, errMetadata
	}
	// Only a validated head can reject a stale edit without allocating a
	// transaction. A possible retry still needs the full receipt check.
	if base != "" && token != "" && len(h.History) != 0 && h.History[0].ID != base && !h.mayHaveToken(token) {
		return nil, Conflict
	}
	x := &Tx{Tree: t, ctx: ctx, Head: h, tag: tag, headDigest: digest}
	// Receipts and history blocks are immutable. A commit prepends its
	// own records. Limit capacity so appending cannot touch another reader.
	x.Head.History = slices.Clip(h.History)
	x.Head.Blocks = slices.Clip(h.Blocks)
	return x, nil
}

func (t *Tree) cachedHead(ctx context.Context, raw []byte, digest string, written *Head) (Head, error) {
	return memo(t.Cache, ctx, "head:"+t.Root+":"+digest, func() (Head, int, error) {
		var h Head
		var err error
		if written == nil {
			h, err = decodeHead(raw)
		} else {
			h, err = validateHead(*written)
		}
		return h, 2*len(raw) + 256, err
	})
}

func (t *Tree) loadView(ctx context.Context, id string) (View, error) {
	return t.cachedView(ctx, id, nil)
}

// A writer can supply the exact bytes it published. Decode those bytes like
// a cold read so the cache never retains pages or counts owned by a writer.
func (t *Tree) cachedView(ctx context.Context, id string, written []byte) (View, error) {
	key := t.Key("views/" + id)
	return memo(t.Cache, ctx, "view:"+key, func() (View, int, error) {
		var v View
		var err error
		b := written
		if b == nil {
			r, _, e := t.DB.Get(ctx, key, 0, -1)
			if e != nil {
				return v, 0, metadataReadError(key, e)
			}
			buf := scanBuffers.Get().(*bytes.Buffer)
			buf.Reset()
			defer releaseScanBuffer(buf)
			_, e = buf.ReadFrom(r)
			err = finishRead(r, e)
			b = buf.Bytes()
		}
		if err == nil {
			err = decodeView(b, id, &v)
		}
		return v, 2*len(b) + len(v.Pages)*128 + 256, metadataReadError(key, err)
	})
}

// Even a cached view must match this head's retained receipt. The result
// is read-only. Only an editable transaction needs its own descriptors.
func (x *Tx) receiptView(r Receipt, pending func() (View, error)) (View, error) {
	var v View
	var err error
	if pending != nil {
		v, err = pending()
	} else {
		v, err = x.loadView(x.ctx, r.ID)
	}
	if err == nil && v.Revision != r.Revision {
		err = errMetadata
	}
	return v, err
}

func (x *Tx) At(revision string) (*Tx, error) {
	return x.at(revision, nil)
}

func (x *Tx) at(revision string, pending func() (View, error)) (*Tx, error) {
	y := *x
	y.View = View{}
	y.replay = replayLog{}
	if len(x.Head.History) == 0 && revision == "" {
		y.ID = "0"
		return &y, nil
	}
	records, e := x.receipts(revision, "")
	if e != nil {
		return nil, e
	}
	for _, r := range records {
		if revision == "" || r.ID == revision {
			view, err := x.receiptView(r, pending)
			if err != nil {
				return nil, err
			}
			// A transaction loads and edits its own descriptors and counts.
			// The cached view never points to mutable rows.
			y.View = view
			y.RecentEdits = slices.Clone(view.RecentEdits)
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
func (x *Tx) Check(base, token, hash string) (*api.Revision, error) {
	if len(token) > 128 {
		return nil, Bad
	}
	records, e := x.receipts("", token)
	if e != nil {
		return nil, e
	}
	for _, r := range records {
		if token != "" && r.Token == token {
			if r.Hash != hash {
				return nil, Conflict
			}
			if err := x.checkRetryViews(r); err != nil {
				return nil, err
			}
			// A previous rename may be visible after a directory sync error.
			if err := store.SyncPublished(x.DB, x.Key("head")); err != nil {
				return nil, err
			}
			return &r.Revision, nil
		}
	}
	if base != "" && base != x.ID {
		return nil, Conflict
	}
	return nil, nil
}

// Check the revision we are about to acknowledge as well as the current
// one. A later publication can leave an intact tip above a damaged view.
func (x *Tx) checkRetryViews(r Receipt) error {
	current := x.Head.History[0]
	// An uncached Open already checked the tip. A CAS loser starts
	// from just the head, and a cache hit can hide missing objects.
	check := func(ctx context.Context, receipt Receipt) error {
		rev, err := freshRecord(ctx, x.Tree, "views/"+receipt.ID, func(raw []byte) (api.Revision, error) {
			var v View
			err := decodeView(raw, receipt.ID, &v)
			return v.Revision, err
		})
		if err == nil && rev != receipt.Revision {
			return errMetadata
		}
		return err
	}
	tip := x.Cache != nil || x.Revision != current.Revision
	older := r.Revision != current.Revision
	if _, direct := x.DB.(store.Direct); direct && tip && older {
		g, ctx := errgroup.WithContext(x.ctx)
		g.Go(func() error { return check(ctx, current) })
		g.Go(func() error { return check(ctx, r) })
		return g.Wait()
	}
	if tip {
		if err := check(x.ctx, current); err != nil {
			return err
		}
	}
	if older {
		return check(x.ctx, r)
	}
	return nil
}

func (x *Tx) load(p *Page) error {
	return x.loadPage(p, false)
}

func (x *Tx) loadPage(p *Page, listing bool) error {
	if p.rows != nil {
		return nil
	}
	length := p.Length
	if length == 0 {
		length = -1
	}
	key := fmt.Sprintf("rows:%s:%d:%d:%s", x.Key(p.Key), p.Start, length, p.SHA256)
	type decoded struct {
		sources map[string]bool
		rows    map[string]Entry
		ordered []Entry
	}
	data, err := memo(x.Cache, x.ctx, key, func() (decoded, int, error) {
		b, err := x.pageBytes(p, listing)
		if err != nil {
			return decoded{}, 0, metadataReadError(p.Key, err)
		}
		entries, err := decodeEntries(b)
		if err != nil {
			return decoded{}, 0, err
		}
		m := make(map[string]Entry, len(entries))
		var sources map[string]bool
		for _, v := range entries {
			if len(v.Data) == 1 {
				if sum, ok := strings.CutPrefix(v.Data[0].Key, sourcePrefix); ok {
					if sources == nil {
						sources = make(map[string]bool)
					}
					sources[sum] = true
				}
			}
			m[v.Path] = v
		}
		return decoded{sources, m, entries}, len(b)*2 + len(m)*448, nil
	})
	if err != nil {
		return err
	}
	for sum := range data.sources {
		if !x.Head.Linked || x.SourceDB == nil || !ValidSource(sum, x.SourceZIPs[sum]) {
			return errMetadata
		}
	}
	// Views can share the same page bytes with separate descriptors.
	// Check each reference, including cache hits, before exposing the rows.
	if !x.matchesPage(p, data.ordered[0].Path, data.ordered[len(data.ordered)-1].Path) {
		return errMetadata
	}
	p.rows, p.ordered = data.rows, data.ordered
	return nil
}

func (x *Tx) matchesPage(p *Page, first, last string) bool {
	if !p.matches(first, last) {
		return false
	}
	// decodeView checks Min against the preceding Max. Legacy pages
	// without Min can only be checked once their first row is known.
	if p.Min != "" || len(x.Pages) < 2 {
		return true
	}
	i := sort.Search(len(x.Pages), func(i int) bool { return x.Pages[i].Max >= p.Max })
	return i == 0 || first > x.Pages[i-1].Max
}

// Entries and segment slices are immutable. Clone only the first time a
// transaction changes this leaf, including during compaction.
func (p *Page) edit() {
	if !p.dirty && p.Key != "" {
		p.rows = maps.Clone(p.rows)
	}
	p.ordered = nil
	p.replaced = false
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
	if !api.Valid(name) {
		return Entry{}, Bad
	}
	if name == "/" {
		return Entry{File: api.File{Path: "/", Directory: true}}, nil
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
		if delta > 0 && x.Counts.Directories >= api.MaxDirectories {
			return api.TooManyDirs
		}
		x.Counts.Directories += delta
	} else {
		if delta > 0 && x.Counts.Files >= api.MaxFiles {
			return api.TooManyFiles
		}
		x.Counts.Files += delta
	}
	return nil
}

func (x *Tx) Set(v Entry) error {
	return x.set(v, false)
}

func (x *Tx) set(v Entry, relocate bool) error {
	if !api.Valid(v.Path) || v.Path == "/" {
		return Bad
	}
	if parent := path.Dir(v.Path); parent != "/" {
		d, e := x.Lookup(parent)
		if errors.Is(e, Missing) {
			e = x.Set(Entry{File: api.File{Path: parent, Directory: true}})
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
	old, exists := p.rows[v.Path]
	if exists {
		if old.Directory != v.Directory {
			return Conflict
		}
		if old.File == v.File && !relocate {
			return nil
		}
	} else if e = x.count(v.Directory, 1); e != nil {
		return e
	}
	single := exists && !p.dirty
	p.edit()
	p.replaced = single
	p.rows[v.Path] = v
	if x.recording() {
		return x.recordEntry(v)
	}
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
		if x.recording() {
			return x.replay.add(replayOp{Erase: name})
		}
	}
	return nil
}

func comparePath(a, b Entry) int { return strings.Compare(a.Path, b.Path) }

// Scan visits only pages intersecting the directory prefix.
func (x *Tx) Scan(dir, after string, limit int) ([]Entry, error) {
	if !api.Valid(dir) {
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
			// Copy only the requested range. ZIP exports reorder their result.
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
		if recursive && x.recording() {
			if err := x.replay.add(replayOp{Clear: name}); err != nil {
				return err
			}
		}
		switch {
		case !recursive:
			rows, e := x.Scan(name, "", 1)
			if e != nil {
				return e
			}
			if len(rows) != 0 {
				return Conflict
			}
		case name == "/":
			x.Pages, x.Counts = nil, &Counts{}
			x.LastEdit, x.RecentEdits = 0, nil
		default:
			if err := x.removeChildren(name + "/"); err != nil {
				return err
			}
		}
	}
	if !keep {
		return x.Erase(name)
	}
	return nil
}

// Whole immutable pages can be detached without decoding their segments.
// Count the smaller side. Only boundary pages and pending edits need row edits.
func (x *Tx) removeChildren(prefix string) error {
	end := prefix + "\xff"
	covered := func(p *Page) bool { return !p.dirty && p.Key != "" && p.Min >= prefix && p.Max < end }
	drop := 0
	for _, p := range x.Pages {
		if covered(p) {
			drop++
		}
	}
	recount := x.Counts == nil || drop > len(x.Pages)/2
	keep := make([]*Page, 0, len(x.Pages)-drop)
	for _, p := range x.Pages {
		if err := x.ctx.Err(); err != nil {
			return err
		}
		if covered(p) {
			if !recount {
				rows, e := x.listPage(p)
				if e != nil {
					return e
				}
				for _, f := range rows {
					if e := x.count(f.Directory, -1); e != nil {
						return e
					}
				}
			}
			continue
		}
		keep = append(keep, p)
		// After a local edit, descriptors still hold the original bounds.
		if !p.dirty && (p.Max < prefix || p.Min >= end) {
			continue
		}
		if err := x.load(p); err != nil {
			return err
		}
		for k, v := range p.rows {
			if strings.HasPrefix(k, prefix) {
				if !recount {
					if err := x.count(v.Directory, -1); err != nil {
						return err
					}
				}
				if !p.dirty {
					p.edit()
				}
				delete(p.rows, k)
			}
		}
	}
	x.Pages = keep
	if recount {
		x.Counts = nil
		return x.count(false, 0)
	}
	return nil
}

func (x *Tx) Copy(op api.Operation, move bool) error {
	return x.copy(op, move, false)
}

func (x *Tx) copy(op api.Operation, move, working bool) error {
	// A current-tree copy can reuse the source in the replay transaction.
	// Keep explicit entries when the source revision might have expired.
	if working && op.Revision == "" && x.recording() {
		x.replay.copying = true
		err := x.copyEntries(op, move, working)
		x.replay.copying = false
		if err != nil {
			return err
		}
		return x.replay.add(replayOp{Copy: &replayCopy{op.Path, op.To, move, op.Overwrite}})
	}
	return x.copyEntries(op, move, working)
}

func (x *Tx) copyEntries(op api.Operation, move, working bool) error {
	if !api.Valid(op.To) || !api.Valid(op.Path) || move && op.Revision != "" || api.Under(op.To, op.Path) && op.To != op.Path || api.Under(op.Path, op.To) && op.To != op.Path || op.Path == op.To && (op.Revision == "" || !op.Overwrite) {
		return Bad
	}
	// Restore from an independently checked snapshot. A synthetic "/"
	// lookup alone cannot tell whether its pages or payloads still exist.
	if op.Path == "/" && op.To == "/" && op.Overwrite && op.Revision != "" {
		src, err := x.restoreSource(op.Revision)
		if err != nil {
			return err
		}
		x.Pages, x.Counts = src.Pages, src.Counts
		if x.recording() {
			return x.replay.add(replayOp{Restore: op.Revision})
		}
		return nil
	}
	src := x
	if op.Revision != "" || !working {
		var err error
		src, err = x.At(op.Revision)
		if err != nil {
			return err
		}
	}
	v, e := src.Lookup(op.Path)
	if e != nil {
		return e
	}
	var rows []Entry
	if v.Directory {
		rows, e = src.Scan(op.Path, "", 0)
		if e != nil {
			return e
		}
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
			if r.Symlink != "" && !api.SafeSymlink("/", r.Path, r.Symlink) {
				return Bad
			}
			if e = x.Set(r); e != nil {
				return e
			}
		}
	}
	return nil
}
func (x *Tx) Commit(token, hash string) (api.Revision, error) {
	return x.commitWith(token, hash, nil)
}

func (x *Tx) commitWith(token, hash string, content func(context.Context) error) (api.Revision, error) {
	rev, err := x.commit(token, hash, content)
	if err == nil {
		return rev, nil
	}
	return x.resolveCommitError(token, hash, err)
}

func (x *Tx) resolveCommitError(token, hash string, err error) (api.Revision, error) {
	if err == errOtherEdit {
		return api.Revision{}, Conflict
	}
	if !errors.Is(err, Conflict) {
		return api.Revision{}, err
	}
	return x.resolveRetry(token, hash, err)
}

func (x *Tx) resolveRetry(token, hash string, err error) (api.Revision, error) {
	if token == "" {
		return api.Revision{}, err
	}
	// A request can finish concurrently with its own retry. Resolve the
	// retained receipt before reporting a competing write or missing part.
	head, e := x.readHead(x.ctx)
	if IsMetadataError(e) {
		return api.Revision{}, e
	}
	if e == nil {
		committed, e := head.Check("", token, hash)
		if e != nil {
			return api.Revision{}, e
		}
		if committed != nil {
			return *committed, nil
		}
	}
	return api.Revision{}, err
}

// Local contenders with the same head condition can have only one winner.
// A successful commit creates a new revision, so waiters can go straight
// to conflict and receipt resolution. Failures never decide another edit.
type activeEdit struct {
	done      chan struct{}
	published bool
	token     string
}

func (e *activeEdit) publish() {
	e.published = true
	close(e.done)
}

var errOtherEdit = fmt.Errorf("different edit published: %w", Conflict)

type editKey struct {
	db        store.Store
	root, tag string
}

var activeEdits sync.Map // editKey -> *activeEdit

func (x *Tx) waitEdit() (*activeEdit, func(), error) {
	key := editKey{x.DB, x.Root, x.tag}
	edit := &activeEdit{done: make(chan struct{})}
	var expiry <-chan time.Time
	for {
		v, loaded := activeEdits.LoadOrStore(key, edit)
		if !loaded {
			return edit, func() {
				activeEdits.Delete(key)
				if !edit.published {
					close(edit.done)
				}
			}, nil
		}
		current := v.(*activeEdit)
		if expiry == nil && !x.expires.IsZero() {
			timer := time.NewTimer(time.Until(x.expires))
			defer timer.Stop()
			expiry = timer.C
		}
		select {
		case <-expiry:
			return nil, nil, Bad
		case <-x.ctx.Done():
			return nil, nil, x.ctx.Err()
		case <-current.done:
			// The writer and deadline can wake us at the same time.
			if err := x.ctx.Err(); err != nil {
				return nil, nil, err
			}
			if x.expired() {
				return nil, nil, Bad
			}
			if current.published {
				return current, nil, Conflict
			}
		}
	}
}

func (x *Tx) expired() bool {
	return !x.expires.IsZero() && !time.Now().Before(x.expires)
}

func (x *Tx) commit(token, hash string, content func(context.Context) error) (api.Revision, error) {
	if x.expired() {
		return api.Revision{}, Bad
	}
	// A pinned transaction has the current head tag but an older view.
	// Restores copy that view into a transaction at the current head.
	if len(x.Head.History) != 0 && x.Head.History[0].ID != x.ID {
		return api.Revision{}, Conflict
	}
	freshRoot := x.ID == "0" && x.tag == ""
	if freshRoot {
		if err := x.reserveRoot(); err != nil {
			return api.Revision{}, err
		}
	}
	replay := x.Head.Replay || x.rebuilding != nil || x.linkZIP && x.Recoverable
	var rev api.Revision
	var pack []byte
	if replay {
		var err error
		rev, pack, err = x.replayRevision(token, hash)
		if err != nil {
			return api.Revision{}, err
		}
	}
	disk, local := x.DB.(store.Disk)
	var update *store.HeadUpdate
	var edit *activeEdit
	// Only these concrete stores have comparable identities. Two
	// independent clients must still compete through the provider CAS.
	join := local && (x.ID != "0" || !x.expires.IsZero())
	switch x.DB.(type) {
	case *store.S3, *store.BOS:
		join = x.ID != "0" && x.tag != ""
	}
	if join {
		var release func()
		var err error
		edit, release, err = x.waitEdit()
		if err != nil {
			// At the winning CAS this exact predecessor could gain only
			// the winner's token. Rule out a retry without rereading it.
			// Only a live receipt and checked view can yield success.
			if edit != nil && edit.token != "" && edit.token != token &&
				token != "" && len(token) <= 128 && len(x.Head.History) != 0 && !x.Head.mayHaveToken(token) {
				return api.Revision{}, errOtherEdit
			}
			return api.Revision{}, err
		}
		defer release()
		if local {
			update, err = x.beginHeadUpdate(disk)
			if err != nil {
				return api.Revision{}, err
			}
			defer func() {
				if !edit.published {
					_ = update.Close()
				}
			}()
		}
		// A failed leader or the file lock can outlast the ticket.
		if x.expired() {
			return api.Revision{}, Bad
		}
	}
	prevPageCount := len(x.Pages)
	split, recent := x.editedPages()
	writes, ctx := errgroup.WithContext(x.ctx)
	writes.SetLimit(4)
	// For local edits, start the payload with the encoded pages so their
	// file syncs can overlap. Start first uploads and remote PUTs early.
	late := local && !freshRoot
	if content != nil && !late {
		writes.Go(func() error { return content(ctx) })
	}
	pages := x.queuePages(ctx, writes, split)
	if content != nil && late {
		writes.Go(func() error { return content(ctx) })
	}
	hint := 0
	if len(pages) != prevPageCount {
		recent = nil
	} else if len(recent) > 0 {
		hint = recent[len(recent)-1]
	}
	if !replay {
		rev = api.Revision{ID: ID(), Parent: x.ID, Created: time.Now().UTC()}
	}
	viewBytes := encodeViewBytes(View{Revision: rev, Pages: pages, Counts: x.Counts, LastEdit: hint, RecentEdits: recent}, x.GroupPages)
	save := func(key string, data []byte) {
		writes.Go(func() error { return store.Save(ctx, x.DB, x.Key(key), data, "") })
	}
	if pack != nil {
		save(partKey(rev.ID, 0), pack)
	}
	viewKey := "views/" + rev.ID
	if !freshRoot {
		save(viewKey, viewBytes)
	}
	h := x.Head
	h.Linked = h.Linked || x.linkZIP
	h.Replay = replay
	h.SnapshotPolicy = x.snapshotPolicy()
	// The new revision changes the head generation. Do not carry the
	// empty root's reservation marker into a published revision.
	h.Epoch = ""
	h.History = append([]Receipt{{rev, token, hash}}, h.History...)
	x.rotate(&h, save)
	headBytes := storedHead(h)

	// Sync private disk files alongside the payload and pages. Keep the
	// first view hidden until its pages are durable, and the head hidden until last.
	var view, head *store.DiskWrite
	if local {
		stage := func(dst **store.DiskWrite, key string, data []byte) {
			writes.Go(func() error {
				if err := ctx.Err(); err != nil {
					return err
				}
				w, err := disk.Stage(x.Key(key), data)
				*dst = w
				return err
			})
		}
		if freshRoot {
			stage(&view, viewKey, viewBytes)
		}
		stage(&head, "head", headBytes)
	}
	err := writes.Wait()
	defer view.Discard()
	defer head.Discard()
	if err != nil {
		return api.Revision{}, err
	}
	if err := x.ctx.Err(); err != nil {
		return api.Revision{}, err
	}
	// A release URL is valid only after the head CAS. A lost race can
	// leave an unreferenced, immutable ZIP. Never delete a competing
	// writer's object or export while rebuilding in an isolated store.
	if h.SnapshotPolicy != "" && x.rebuilding == nil {
		snapshot := *x
		snapshot.Head = h
		snapshot.View = View{Revision: rev, Pages: pages, Counts: x.Counts}
		if _, err := snapshot.saveSnapshot(rev.ID); err != nil {
			return api.Revision{}, err
		}
	}
	publish := func(w *store.DiskWrite, key string, data []byte, match string) error {
		if w != nil {
			return w.Publish(x.ctx, match)
		}
		return store.Save(x.ctx, x.DB, x.Key(key), data, match)
	}
	if freshRoot {
		if err := publish(view, viewKey, viewBytes, ""); err != nil {
			return rev, err
		}
	}
	// Waiting for the disk lock or saving a view can outlast a ticket.
	// Check before starting the head write, never after a successful CAS.
	if x.expired() {
		return api.Revision{}, Bad
	}
	if update != nil {
		err = update.Publish(x.ctx, head)
	} else {
		err = publish(head, "head", headBytes, x.tag)
	}
	if err == nil && edit != nil {
		// Let the next generation write before filling this server's cache.
		// Keep the result for late contenders on the old head until return.
		if update != nil {
			_ = update.Close()
		}
		if !replay && utf8.ValidString(token) {
			edit.token = token
		}
		edit.publish()
	}
	if err == nil && x.Cache != nil && len(headBytes) <= x.Cache.limit/2 && utf8.ValidString(token) && utf8.ValidString(hash) {
		// JSON replaces invalid UTF-8. Let the next reader decode those
		// receipts. Drop references to receipts moved into a history block.
		clear(h.History[len(h.History):cap(h.History)])
		if x.Keep <= 0 {
			// Only unlimited retention can share the old block slice.
			h.Blocks = slices.Clone(h.Blocks)
		}
		_, _ = x.cachedHead(x.ctx, headBytes, store.Hash(headBytes), &h)
	}
	if err == nil && x.Cache != nil && len(viewBytes) <= x.Cache.limit/2 {
		// A cache miss cannot undo publication. Readers still check the
		// authoritative head and retention before using this view.
		_, _ = x.cachedView(x.ctx, rev.ID, viewBytes)
	}
	return rev, err
}

// Collect checks all retained objects before it changes the head generation.
// A writer with an older view must retry.
func (t Tree) Collect(ctx context.Context, now time.Time) (int, error) {
	t.Cache = nil
	x, e := t.readHead(ctx)
	if errors.Is(e, errMissingHead) {
		return 0, fmt.Errorf("%w: %w", e, Missing)
	}
	if e != nil {
		return 0, e
	}
	live := retainedObjects{}
	if e = x.mark(live); e != nil {
		return 0, e
	}
	// A previously live object may be old. Start the grace period when it
	// first becomes unreachable, and recheck against a fresh retained set.
	prior, e := x.candidates()
	if e != nil {
		return 0, e
	}
	old := x.Head.Candidates
	next := map[string]time.Time{}
	var remove []string
	e = x.inventory(live, func(k string, modified time.Time) {
		if modified.After(now.Add(-Lifetime*2)) || k == old || !collectibleObject(k) {
			return
		}
		first, found := prior[k]
		if !found {
			first = now
		}
		if now.Sub(first) >= 24*time.Hour {
			remove = append(remove, t.Key(k))
		} else {
			next[k] = first
		}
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
	x.Head.Epoch = "gc-" + ID()
	if e = store.Save(ctx, t.DB, t.Key("head"), storedHead(x.Head), x.tag); e != nil {
		return 0, e
	}
	if old != "" {
		// The new schedule is already visible. A retry will discover
		// the old one as an orphan if cleanup failed.
		if err := t.DB.Delete(ctx, t.Key(old)); err != nil && !errors.Is(err, Missing) {
			return 0, err
		}
	}
	if batch, ok := t.DB.(store.BatchDeleter); ok && len(remove) > 0 {
		return batch.DeleteBatch(ctx, remove)
	}
	for i, key := range remove {
		if e = t.DB.Delete(ctx, key); e != nil && !errors.Is(e, Missing) {
			return i, e
		}
	}
	return len(remove), nil
}
