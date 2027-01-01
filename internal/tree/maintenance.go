package tree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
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
	h := Head{Epoch: ID()}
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
	live := map[string]bool{}
	if err = src.mark(live); err != nil {
		return nil, err
	}
	if err = src.inventory(live, nil); err != nil {
		return nil, metadataReadError("restore", err)
	}
	return src, nil
}

func (x *Tx) mark(live map[string]bool) error {
	return x.markRetained(live, nil)
}

func (x *Tx) markRetained(live map[string]bool, check *contentCheck) error {
	if x.Head.Linked && (x.SourceDB == nil || len(x.SourceZIPs) == 0) {
		return errMetadata
	}
	if len(x.Head.History) == 0 {
		return fmt.Errorf("no published PackFS revision: %w", Missing)
	}
	type summary struct {
		first, last string
		Counts
	}
	visited := map[pageID]summary{}
	records, e := x.History()
	if e != nil {
		return e
	}
	sizes := map[string]int64{}
	for _, b := range x.Head.Blocks {
		live[b.Key] = true
	}
	// Expand receipts once for this pass. Keep the original head for CAS.
	scan := *x
	scan.Head.Blocks = nil
	for i, r := range records {
		if x.Head.Replay {
			live[partKey(r.ID, 0)] = true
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
		v, e := scan.At(r.ID)
		if e != nil {
			return e
		}
		live["views/"+r.ID] = true
		var total Counts
		var last string
		for _, p := range v.Pages {
			entry, seen := visited[p.identity()]
			if !seen {
				if e = v.load(p); e != nil {
					return e
				}
				entry.first = p.ordered[0].Path
				entry.last = p.ordered[len(p.ordered)-1].Path
				for _, row := range p.ordered {
					if row.Directory {
						entry.Directories++
					} else {
						entry.Files++
					}
				}
				visited[p.identity()] = entry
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
			live[p.Key] = true
			if check != nil {
				if err := check.page(v, p.ordered); err != nil {
					return err
				}
			}
			for _, row := range p.ordered {
				for _, s := range row.Data {
					if live[s.Key] {
						if blocked(s.Key) && sizes[s.Key] != s.Length {
							return errMetadata
						}
						continue
					}
					live[s.Key] = true
					if blocked(s.Key) {
						r, e := v.recipe(s.Key)
						if e != nil {
							return e
						}
						var size int64
						for _, b := range r.Blocks {
							size += int64(b.Size)
							live[b.Key] = true
						}
						if size != s.Length {
							return errMetadata
						}
						sizes[s.Key] = size
					}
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
func (x *Tx) inventory(live map[string]bool, unused func(string, time.Time)) error {
	prefix := x.Key("")
	err := x.DB.Walk(x.ctx, prefix, func(key string, modified time.Time) error {
		k, ok := strings.CutPrefix(key, prefix)
		if !ok {
			return nil
		}
		if strings.HasPrefix(k, sourcePrefix) {
			return errMetadata // Virtual bindings must never be satisfied by local objects.
		}
		if _, tracked := live[k]; tracked {
			live[k] = false
		} else if unused != nil {
			unused(k, modified)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for k, missing := range live {
		if !missing {
			continue
		}
		if sum, linked := strings.CutPrefix(k, sourcePrefix); linked {
			r, err := x.openSource(x.ctx, sum, 1)
			if err != nil {
				return err
			}
			if err = r.Close(); err != nil {
				return err
			}
			live[k] = false
			continue
		}
		return fmt.Errorf("missing retained object %q: %w", k, Missing)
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

// Check reads authoritative metadata and checks object presence without
// fetching file contents or writing to the store.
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
	live := map[string]bool{}
	if err = x.markRetained(live, check); err != nil {
		return err
	}
	if _, err = x.candidates(); err != nil {
		return err
	}
	if err = x.inventory(live, nil); err != nil {
		return err
	}
	if saved != nil {
		for key, sum := range saved.digests {
			if _, retained := live[key]; !retained {
				continue
			}
			r, _, err := t.DB.Get(ctx, t.Key(key), 0, -1)
			if err != nil {
				return err
			}
			err = verifyObject(r, sum)
			r.Close()
			if err != nil {
				return fmt.Errorf("checkpoint mismatch at %q: %w", key, err)
			}
		}
	}
	_, tag, digest, err := store.ReadHead(ctx, t.DB, t.Key("head"))
	if err != nil {
		return err
	}
	if tag != x.tag || saved != nil && saved.HeadDigest != digest {
		return Conflict
	}
	return nil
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
	if _, _, _, err = store.ReadHead(ctx, t.DB, t.Key("head")); err == nil {
		return Conflict
	} else if !errors.Is(err, Missing) {
		return err
	}
	h.Candidates = ""
	h.Epoch = "restore-" + ID()
	x := &Tx{Tree: &t, ctx: ctx, Head: h}
	live := map[string]bool{}
	if err = x.mark(live); err != nil {
		return err
	}
	if err = x.inventory(live, nil); err != nil {
		return err
	}
	return store.Save(ctx, t.DB, t.Key("head"), storedHead(h), "")
}
