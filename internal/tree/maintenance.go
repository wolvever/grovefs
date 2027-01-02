package tree

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
	"golang.org/x/sync/errgroup"
)

// A view can be written before a competing writer wins the head. It is
// never safe to infer which view was published from timestamps or names.
var errMissingHead = errors.New("missing PackFS head with existing objects. Stop writes and restore trusted metadata")

func (t *Tree) scanRoot(ctx context.Context) error {
	prefix := t.Key("")
	return t.DB.Walk(ctx, prefix, func(k string, _ time.Time) error {
		if strings.HasPrefix(k, prefix) {
			return errMissingHead
		}
		return nil
	})
}

func (x *Tx) checkNewRoot(err error) error {
	// Only a successful empty listing proves absence. A missing child
	// during traversal must not turn a partial listing into an empty one.
	if errors.Is(err, Missing) {
		return errMetadata
	}
	if errors.Is(err, errMissingHead) {
		// A first writer can publish while we check the prefix.
		if _, _, _, e := store.ReadHead(x.ctx, x.DB, x.Key("head")); e == nil {
			return Conflict
		} else if !errors.Is(e, Missing) {
			return e
		}
	}
	return err
}

// Reserve before staging the first object, including upload plans and pages.
// The empty head distinguishes an interrupted first publication from a
// lost head. Racing creators must still publish against the same condition.
func (x *Tx) reserveRoot() error {
	h := Head{Epoch: ID(), SnapshotPolicy: x.snapshotPolicy()}
	data := storedHead(h)
	tag, err := store.CreateHead(x.ctx, x.DB, x.Key("head"), data)
	if err == nil {
		x.Head, x.tag = h, tag
		return nil
	}
	if !errors.Is(err, Conflict) {
		return err
	}
	fresh, e := x.readHead(x.ctx)
	if e != nil {
		return e
	}
	if fresh.tag == "" || len(fresh.Head.History) != 0 {
		return Conflict
	}
	x.tag, x.Head = fresh.tag, fresh.Head
	return nil
}

// Check only the revision being restored. A private cache lets the
// traversal reuse its view without trusting a previous server read.
func (x *Tx) restoreSource(id string) (*Tx, error) {
	if x.rebuilding != nil {
		// Replay stages metadata separately. Rebuild checks payloads in
		// the target store before it publishes the recovered head.
		return x.At(id)
	}
	cold, reader := *x.Tree, *x
	cold.Cache = NewCache(8 << 20)
	reader.Tree = &cold
	src, err := reader.At(id)
	if err != nil {
		return nil, err
	}
	src.Head.History = []Receipt{{Revision: src.Revision}}
	src.Head.Blocks = nil
	live := retainedObjects{}
	if err = src.markRetained(live, nil); err != nil {
		return nil, err
	}
	if err = src.inventory(live, nil); err != nil {
		return nil, metadataReadError("restore", err)
	}
	return src, nil
}

// A direct download exposes the whole object. ZIPs with a recorded size
// also have a known end. Other ranges require only a minimum length.
type objectSize struct {
	n     int64
	exact bool
}

type retainedObjects map[string]objectSize

func (live retainedObjects) require(key string, n int64, exact bool) error {
	old := live[key]
	if old.exact && n > old.n || exact && (old.n > n || old.exact && n != old.n) {
		return errMetadata
	}
	live[key] = objectSize{max(old.n, n), old.exact || exact}
	return nil
}

func (x *Tx) mark(live retainedObjects) error {
	return x.markRetained(live, nil)
}

type pageSummary struct {
	first, last string
	Counts
}

// A scan consumes each referenced range once. Join only adjacent frames
// in the same object. Never cache a partial range as a full page group.
type pageScan struct {
	seen    map[pageID]pageSummary
	pending []byte
	groups  *Cache
	ready   [][]Entry
}

func (s *pageScan) span(pages []*Page) (int, int64) {
	p := pages[0]
	n := p.Length
	count := 1
	if n != 0 {
		for _, q := range pages[1:] {
			if q.Key != p.Key || q.Start != p.Start+n || q.Length <= 0 || q.Length > maxPageGroup-n {
				break
			}
			if _, seen := s.seen[q.identity()]; seen {
				break
			}
			n += q.Length
			count++
		}
	}
	return count, n
}

// Decode independent spans concurrently. Only the caller updates the
// mark set and checks cross-page ordering. Do not split a range to fit
// a batch or let workers retain a whole snapshot.
func (s *pageScan) next(x *Tx, pages []*Page) ([]Entry, error) {
	if len(s.ready) == 0 && len(s.pending) == 0 && len(pages) >= 4 {
		const batch = 12
		var spans [6]int
		groups, n := 0, 0
		for groups < len(spans) && n < len(pages) && n < batch {
			if _, seen := s.seen[pages[n].identity()]; seen || pages[n].Length > maxPageGroup {
				break
			}
			count, _ := s.span(pages[n:])
			if count > batch-n {
				break
			}
			n += count
			spans[groups] = n
			groups++
		}
		if groups > 1 {
			rows := make([][]Entry, n)
			g, ctx := errgroup.WithContext(x.ctx)
			first := 0
			for _, end := range spans[:groups] {
				start := first
				first = end
				g.Go(func() error {
					local := *x
					local.ctx = ctx
					reader := pageScan{groups: s.groups}
					for j := start; j < end; j++ {
						if err := ctx.Err(); err != nil {
							return err
						}
						v, err := reader.read(&local, pages[j:end], true)
						if err != nil {
							return err
						}
						rows[j] = v
					}
					return nil
				})
			}
			if err := g.Wait(); err != nil {
				return nil, err
			}
			s.ready = rows
		}
	}
	if len(s.ready) == 0 {
		return s.read(x, pages, false)
	}
	rows := s.ready[0]
	s.ready[0] = nil
	s.ready = s.ready[1:]
	if rows == nil {
		// A legacy standalone object exceeded the parallel read limit.
		return s.read(x, pages[:1], false)
	}
	return rows, nil
}

// A checkpoint needs the entire object, including gaps between frames.
// Decode the ranges from the same verified bytes. The private cache joins
// parallel spans without using or populating the server's cache.
func (s *pageScan) readSpan(x *Tx, pages []*Page, n int64, bounded bool) ([]byte, error) {
	p := pages[0]
	key := x.Key(p.Key)
	db, ok := x.DB.(*checkpointStore)
	if !ok || n == 0 || p.Start > maxPageGroup-n || db.expected[p.Key] == "" {
		return x.pageRange(key, p.Start, n, bounded)
	}

	db.mu.Lock()
	_, pending := db.remaining[p.Key]
	db.mu.Unlock()
	var group []byte
	var err error
	if !pending && !slices.ContainsFunc(pages, func(q *Page) bool { return q.SHA256 == "" }) {
		// After eviction, only checksummed frames can use a narrow GET.
		group, err = memo[[]byte](s.groups, x.ctx, key, nil)
	} else {
		group, err = s.groups.get(x.ctx, key, func() ([]byte, error) {
			data, err := x.pageRange(key, 0, 0, true)
			if len(data) > maxPageGroup {
				// Leave oversized objects to range reads and the final
				// streaming digest check. Never cache a partial group.
				return nil, err
			}
			return data, err
		})
	}
	if err != nil {
		return nil, err
	}
	if group == nil {
		return x.pageRange(key, p.Start, n, bounded)
	}
	if p.Start > int64(len(group))-n {
		return nil, io.ErrUnexpectedEOF
	}
	return group[p.Start : p.Start+n], nil
}

// Decoded rows own their strings. The scanner can reuse the plain JSON
// buffer after decoding, but ordinary page reads can retain those bytes.
var scanBuffers = sync.Pool{New: func() any { return new(bytes.Buffer) }}

func releaseScanBuffer(buf *bytes.Buffer) {
	if buf.Cap() <= 256<<10 {
		scanBuffers.Put(buf)
	}
}

func (s *pageScan) read(x *Tx, pages []*Page, bounded bool) ([]Entry, error) {
	p := pages[0]
	var raw []byte
	var err error
	if p.Length == 0 && !bounded {
		raw, err = x.pageBytes(p, false)
	} else {
		if len(s.pending) == 0 {
			count, n := s.span(pages)
			s.pending, err = s.readSpan(x, pages[:count], n, bounded)
			if err != nil {
				return nil, metadataReadError(p.Key, err)
			}
		}
		length := p.Length
		if length == 0 {
			if len(s.pending) > maxPageGroup {
				// Never hold several oversized plain pages at once. Leave
				// this slot empty for the serial reader to fetch again.
				return nil, nil
			}
			length = int64(len(s.pending))
		}
		frame := s.pending[:length]
		s.pending = s.pending[length:]
		buf := scanBuffers.Get().(*bytes.Buffer)
		raw, err = p.checked(decodePageInto(frame, buf))
		defer releaseScanBuffer(buf)
	}
	if err != nil {
		return nil, metadataReadError(p.Key, err)
	}
	return decodeEntries(raw)
}

func (x *Tx) markRetained(live retainedObjects, check *contentCheck) error {
	if !x.acceptsHead(x.Head) {
		return errMetadata
	}
	if len(x.Head.History) == 0 {
		return fmt.Errorf("no published PackFS revision: %w", Missing)
	}
	records, err := x.History()
	if err != nil {
		return err
	}
	return x.markRecords(live, check, records)
}

// Decode a bounded batch of independent ZIP views. Large members use
// the serial path. Only the caller checks page order and marks objects.
func (x *Tx) archivedViews(src backupReader, records []Receipt) ([]View, error) {
	const workers = 4
	budget := int64(32 << 10)
	n := 0
	for _, r := range records[:min(16, len(records))] {
		member := src.objects[x.Key("views/"+r.ID)]
		if member == nil || member.Size() > budget {
			break
		}
		budget -= member.Size()
		n++
	}
	if n < workers {
		return nil, nil
	}
	views := make([]View, n)
	var g errgroup.Group
	for start := range workers {
		g.Go(func() error {
			for i := start; i < n; i += workers {
				v, err := x.receiptView(records[i], nil)
				if err != nil {
					return err
				}
				views[i] = v
			}
			return nil
		})
	}
	return views, g.Wait()
}

// The checkpoint also compares these verified receipts with the live history.
func (x *Tx) markRecords(live retainedObjects, check *contentCheck, records []Receipt) error {
	reader := pageScan{seen: make(map[pageID]pageSummary)}
	sizes := map[string]int64{}
	for _, b := range x.Head.Blocks {
		live[b.Key] = objectSize{}
	}
	// Expand receipts once for this pass. Keep the original head for CAS.
	scan := *x
	scan.Head.Blocks = nil
	// Small views do not use the parallel page scanner. Overlap their
	// checks with one next view on remote checkpoint runs only.
	var pending func() (View, error)
	var ahead context.Context
	var views sync.WaitGroup
	var archive backupReader
	var batch []View
	if db, ok := x.DB.(*checkpointStore); ok {
		reader.groups = NewCache(8 << 20)
		archive, _ = db.Store.(backupReader)
		if _, remote := db.Store.(store.Direct); remote && len(records) > 1 {
			var cancel context.CancelFunc
			ahead, cancel = context.WithCancel(x.ctx)
			defer views.Wait()
			defer cancel()
		}
	}
	for i, r := range records {
		if x.Head.Replay {
			// A newer revision may already refer to this inline ZIP.
			key := partKey(r.ID, 0)
			if err := live.require(key, 1, false); err != nil {
				return err
			}
			if check != nil {
				info, err := x.readReplay(x.ctx, r.ID)
				if err != nil {
					return err
				}
				if info.Source != "" {
					// Even an empty ZIP is required to restart this chain.
					if _, err := x.sourceRange(info.Source, 0, -1); err != nil {
						return err
					}
				}
				if info.Receipt != r {
					return errMetadata
				}
			}
		}
		// The record is already verified. Searching the full history for it
		// on every iteration makes a long retention scan quadratic.
		scan.Head.History = records[i : i+1]
		var e error
		if archive.objects != nil && len(batch) == 0 {
			batch, e = x.archivedViews(archive, records[i:])
			if e != nil {
				return e
			}
		}
		if len(batch) > 0 {
			scan.View, batch = batch[0], batch[1:]
		} else {
			scan.View, e = scan.receiptView(r, pending)
			if e != nil {
				return e
			}
		}
		v := &scan
		pending = nil
		if ahead != nil && i+1 < len(records) && len(v.Pages) > 0 && len(v.Pages) < 4 {
			pending = x.prefetchView(ahead, &views, records[i+1].ID)
		}
		viewKey := "views/" + r.ID
		if _, duplicate := live[viewKey]; duplicate {
			return errMetadata
		}
		live[viewKey] = objectSize{}
		// The oldest retained revision may point to an expired parent,
		// but never back into this history.
		if i == len(records)-1 {
			if _, cycle := live["views/"+r.Parent]; cycle {
				return errMetadata
			}
		}
		var total Counts
		var last string
		for j, p := range v.Pages {
			entry, seen := reader.seen[p.identity()]
			var rows []Entry
			if !seen {
				rows, e = reader.next(v, v.Pages[j:])
				if e != nil {
					return e
				}
				entry.first = rows[0].Path
				entry.last = rows[len(rows)-1].Path
				for _, row := range rows {
					if row.Directory {
						entry.Directories++
					} else {
						entry.Files++
					}
				}
				reader.seen[p.identity()] = entry
			}
			if !p.matches(entry.first, entry.last) || entry.first <= last {
				return errMetadata
			}
			last = entry.last
			total.Files += entry.Files
			total.Directories += entry.Directories
			if seen {
				continue
			}
			live[p.Key] = objectSize{}
			for _, row := range rows {
				for _, s := range row.Data {
					// A later segment can require more of an already seen
					// object. Recipes have a logical, not a stored length.
					_, seen := live[s.Key]
					if !blocked(s.Key) {
						n := max(s.PackBytes, s.Offset+s.Length)
						if err := live.require(s.Key, n, s.PackBytes > 0 || wholeObject(row)); err != nil {
							return err
						}
					}
					if seen {
						if blocked(s.Key) && sizes[s.Key] != s.Length {
							return errMetadata
						}
						continue
					}
					if sum, linked := strings.CutPrefix(s.Key, sourcePrefix); linked &&
						(!x.Head.Linked || x.SourceDB == nil || !ValidSource(sum, x.SourceZIPs[sum])) {
						return errMetadata
					}
					if blocked(s.Key) {
						live[s.Key] = objectSize{}
						r, e := v.recipe(s.Key)
						if e != nil {
							return e
						}
						var size int64
						for _, b := range r.Blocks {
							size += int64(b.Size)
							if err := live.require(b.Key, int64(b.Offset+b.Length), false); err != nil {
								return err
							}
						}
						if size != s.Length {
							return errMetadata
						}
						sizes[s.Key] = size
					}
				}
			}
			if check != nil {
				if err := check.page(v, rows); err != nil {
					return err
				}
			}
		}
		if v.Counts != nil && total != *v.Counts {
			return errMetadata
		}
	}

	return nil
}

// inventory consumes the mark set in one prefix listing. Neither GC nor
// recovery may proceed if a retained object is absent.
func (x *Tx) inventory(live retainedObjects, unused func(string, time.Time)) error {
	prefix := x.Key("")
	db, sized := x.DB.(store.SizedWalker)
	visit := func(key string, modified time.Time, size int64) error {
		k, ok := strings.CutPrefix(key, prefix)
		if !ok {
			return nil
		}
		if strings.HasPrefix(k, sourcePrefix) {
			return errMetadata // Virtual bindings must never be satisfied by local objects.
		}
		if need, tracked := live[k]; tracked {
			if need.n < 0 {
				return fmt.Errorf("duplicate retained object %q: %w", k, errMetadata)
			}
			if sized && size < 0 && (need.n > 0 || need.exact) {
				if err := x.checkTail(k, need); err != nil {
					return err
				}
			}
			if size >= 0 && need.n > size {
				return fmt.Errorf("short retained object %q: %w", k, io.ErrUnexpectedEOF)
			}
			if need.exact && size > need.n {
				return fmt.Errorf("extended retained object %q: %w", k, errMetadata)
			}
			live[k] = objectSize{n: -1}
		} else if unused != nil {
			unused(k, modified)
		}
		return nil
	}
	var err error
	if sized {
		err = db.WalkSizes(x.ctx, prefix, visit)
	} else {
		err = x.DB.Walk(x.ctx, prefix, func(k string, t time.Time) error { return visit(k, t, -1) })
	}
	if err != nil {
		return err
	}
	for k, need := range live {
		if need.n < 0 {
			continue
		}
		if strings.HasPrefix(k, sourcePrefix) {
			if err := x.checkTail(k, need); err != nil {
				return err
			}
			live[k] = objectSize{n: -1}
			continue
		}
		return fmt.Errorf("missing retained object %q: %w", k, Missing)
	}
	return nil
}

// A linked ZIP or a LIST entry without a size needs one tail read.
// For exact sizes the open end also catches appends in the same GET.
func (x *Tx) checkTail(key string, need objectSize) error {
	want := min(1, need.n)
	off, length, limit := need.n-want, int64(1), int64(1)
	if need.exact {
		length, limit = -1, want+1
	}
	var r io.ReadCloser
	var err error
	if sum, linked := strings.CutPrefix(key, sourcePrefix); linked {
		r, err = x.openSource(x.ctx, sum, off, length)
	} else {
		r, _, err = x.DB.Get(x.ctx, x.Key(key), off, length)
	}
	if err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(r, limit))
	if err = finishRead(r, err); err != nil {
		return err
	}
	if int64(len(data)) < want {
		return io.ErrUnexpectedEOF
	}
	if int64(len(data)) > want {
		return errMetadata
	}
	return nil
}

// A shared bucket can also contain source ZIPs or operator backups.
// Collect only names that PackFS generates, including legacy tickets.
func collectibleObject(key string) bool {
	if metadataKey(key) || objectID(key, "gc/") {
		return true
	}
	rest, ok := strings.CutPrefix(key, "uploads/")
	if !ok {
		return false
	}
	folder, name, ok := strings.Cut(rest, "/")
	if !ok || !revisionID(folder) {
		return false
	}
	if name == "plan" || name == "ticket" || name == "ticket-v2" || revisionID(name) {
		return true
	}
	part := strings.TrimSuffix(name, ".blob")
	i, err := strconv.Atoi(part)
	return err == nil && i >= 0 && i < api.MaxParts && strconv.Itoa(i) == part
}

func (x *Tx) candidates() (map[string]time.Time, error) {
	if x.Head.Candidates == "" {
		return nil, nil
	}
	raw, _, err := store.Read(x.ctx, x.DB, x.Key(x.Head.Candidates))
	if err != nil {
		return nil, err
	}
	var prior map[string]time.Time
	if json.Unmarshal(raw, &prior) != nil || prior == nil {
		return nil, errMetadata
	}
	for _, first := range prior {
		if first.IsZero() {
			return nil, errMetadata
		}
	}
	return prior, nil
}

// Check reads authoritative metadata and checks object presence and lengths.
// It may probe the tail of an object. It never writes to the store.
func (t Tree) Check(ctx context.Context) error {
	return t.CheckAgainst(ctx, nil, false)
}

// CheckAgainst checks the intersection of a trusted checkpoint and the
// live history. A valid but altered page may otherwise pass a structure check.
func (t Tree) CheckAgainst(ctx context.Context, saved *BackupCheckpoint, contents bool) error {
	t.Cache = nil
	var check *contentCheck
	if contents {
		t.Cache = NewCache(16 << 20)
		check = newContentCheck(ctx)
	}
	x, err := t.readHead(ctx)
	if err != nil {
		return err
	}
	var digests map[string]string
	if saved != nil {
		digests = saved.digests
	}
	if err := x.checkRetained(digests, check); err != nil {
		return err
	}
	_, tag, digest, err := store.ReadHead(ctx, t.DB, t.Key("head"))
	if err != nil {
		return err
	}
	if tag != x.tag || digest != x.headDigest || saved != nil && saved.HeadDigest != digest {
		return Conflict
	}
	return nil
}

// A repair uses the same cold verification as a checkpoint scan, even
// before there is a head to publish. Keep the sized listing on the store.
func (x Tx) checkRetained(digests map[string]string, check *contentCheck) error {
	t, ctx := x.Tree, x.ctx
	var err error
	// Verify complete reads as they pass through the cold traversal.
	// Keep the original store for sized listings and both head reads.
	var remaining map[string]string
	if digests != nil {
		remaining = maps.Clone(digests)
		delete(remaining, "head") // Checked separately against the live digest.
		source := *t
		source.DB = &checkpointStore{Store: t.DB, prefix: t.Key(""), expected: digests, remaining: remaining}
		x.Tree = &source
	}
	live := retainedObjects{}
	if err = x.markRetained(live, check); err != nil {
		return err
	}
	x.Tree = t
	if _, err = x.candidates(); err != nil {
		return err
	}
	if err = x.inventory(live, nil); err != nil {
		return err
	}
	if len(remaining) != 0 {
		// A range cannot prove the digest of an entire group. Bound
		// concurrent streams and wait for every close before reading head.
		g, child := errgroup.WithContext(ctx)
		g.SetLimit(6)
		for key, sum := range remaining {
			if child.Err() != nil {
				break
			}
			if _, retained := live[key]; !retained {
				continue
			}
			g.Go(func() error {
				if err := child.Err(); err != nil {
					return err
				}
				r, _, err := t.DB.Get(child, t.Key(key), 0, -1)
				if err != nil {
					return err
				}
				if err := finishRead(r, verifyObject(r, sum)); err != nil {
					return fmt.Errorf("checkpoint mismatch at %q: %w", key, err)
				}
				return nil
			})
		}
		if err = g.Wait(); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// RestoreHead accepts only a saved head from an operator's backup.
// The create-only write cannot replace an existing head. Drop old GC
// candidates so no previous deletion schedule survives recovery.
func (t Tree) RestoreHead(ctx context.Context, data []byte) error {
	t.Cache = nil
	h, err := decodeHead(data)
	if err != nil {
		return err
	}
	return t.restoreHead(ctx, h, nil)
}

func (t Tree) restoreHead(ctx context.Context, h Head, digests map[string]string) error {
	if _, _, _, err := store.ReadHead(ctx, t.DB, t.Key("head")); err == nil {
		return Conflict
	} else if !errors.Is(err, Missing) {
		return err
	}
	h.Candidates = ""
	h.Epoch = "restore-" + ID()
	x := Tx{Tree: &t, ctx: ctx, Head: h}
	if err := x.checkRetained(digests, nil); err != nil {
		return err
	}
	return store.Save(ctx, t.DB, t.Key("head"), storedHead(h), "")
}
