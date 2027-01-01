package tree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

// All writes, including reconstructed chunk recipes, stay on scratch disk.
// Read original payloads through the target. Reuse the exact replay packs
// already fetched while walking the chain backwards.
type rebuildStore struct {
	store.Store
	payloads store.Store
	uploads  string
	packs    map[string]bool
}

func (s rebuildStore) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if strings.HasPrefix(key, s.uploads) && !blocked(key) && !s.packs[key] {
		return s.payloads.Get(ctx, key, off, n)
	}
	return s.Store.Get(ctx, key, off, n)
}

// Rebuild restores a chain ending at an independently confirmed revision.
// Use an isolated root containing only surviving uploads. Stop writers and GC
// throughout recovery. An empty base requires the full chain to revision zero.
func (t Tree) Rebuild(ctx context.Context, tip, base string) error {
	_, _, err := t.RebuildRange(ctx, tip, base)
	return err
}

// RebuildRange also returns the first restored revision and the number of
// revisions. Only "latest" selects a shorter interval automatically. The
// caller must still supply an independently acknowledged tip.
func (t Tree) RebuildRange(ctx context.Context, tip, base string) (string, int, error) {
	if !ValidPrefix(t.Root) || !revisionID(tip) || base != "" && base != "latest" && !revisionID(base) {
		return "", 0, Bad
	}
	if _, _, _, err := store.ReadHead(ctx, t.DB, t.Key("head")); err == nil {
		return "", 0, Conflict
	} else if !errors.Is(err, Missing) {
		return "", 0, err
	}
	dir, err := os.MkdirTemp(store.TempDir(nil), "packfs-rebuild-*")
	if err != nil {
		return "", 0, err
	}
	defer os.RemoveAll(dir)
	db := rebuildStore{store.Disk(dir), t.DB, t.Key("uploads/"), make(map[string]bool)}
	stage := t
	stage.DB, stage.Cache = db, nil
	// Reserve the private head before staging the first pack. A headless
	// root with uploads would otherwise look like another damaged store.
	empty := Tx{Tree: &stage, ctx: ctx}
	if err = empty.reserveRoot(); err != nil {
		return "", 0, err
	}
	chain, err := t.replayChain(ctx, tip, base, db)
	if err != nil {
		return "", 0, err
	}
	for _, id := range slices.Backward(chain) {
		r, err := stage.readReplay(ctx, id)
		if err != nil {
			return "", 0, err
		}
		x, err := stage.Open(ctx, "")
		if err != nil {
			return "", 0, err
		}
		x.rebuilding = &r.Receipt
		if err = x.applyReplay(r); err != nil {
			return "", 0, fmt.Errorf("rebuild revision %s: %w", id, err)
		}
		rev, err := x.Commit(r.Receipt.Token, r.Receipt.Hash)
		if err != nil {
			return "", 0, err
		}
		if rev != r.Receipt.Revision {
			return "", 0, errMetadata
		}
	}
	if err = t.publishRebuild(ctx, stage); err != nil {
		return "", 0, err
	}
	return chain[len(chain)-1], len(chain), nil
}

func (t *Tree) replayChain(ctx context.Context, tip, base string, db rebuildStore) ([]string, error) {
	limit := t.Keep
	if limit <= 0 {
		limit = 4096
	}
	needed := make(map[string]bool)
	var chain []string
	for id := tip; ; {
		if len(chain) >= limit {
			return nil, errors.New("replay chain exceeds recovery limit. Specify a more recent full ZIP base")
		}
		r, err := t.readReplay(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("read replay pack %s: %w", id, err)
		}
		key := t.Key(partKey(id, 0))
		db.packs[key] = true
		parent := r.Receipt.Parent
		if r.Receipt.ID != id || parent != "0" && (!revisionID(parent) || db.packs[t.Key(partKey(parent, 0))]) {
			return nil, errMetadata
		}
		if err = store.Save(ctx, db, key, r.Raw, ""); err != nil {
			return nil, err
		}
		chain = append(chain, id)
		if base == "latest" {
			// Whole-root restores point at an earlier revision. Continue
			// past a full ZIP if a later edit still needs an older tree.
			delete(needed, id)
			for _, raw := range r.Ops {
				var ref struct {
					Restore string `json:"restore"`
				}
				if json.Unmarshal(raw, &ref) != nil || ref.Restore != "" && !revisionID(ref.Restore) {
					return nil, errMetadata
				}
				if ref.Restore != "" {
					needed[ref.Restore] = true
					if len(needed) > limit-len(chain) {
						return nil, errors.New("restore dependency exceeds recovery limit")
					}
				}
			}
			if r.Source != "" && len(needed) == 0 {
				return chain, nil
			}
		}
		if id == base || parent == "0" {
			if r.Source == "" || base != "" && base != id {
				return nil, errors.New("replay chain does not reach the requested full ZIP base")
			}
			return chain, nil
		}
		id = parent
	}
}

func (t *Tree) publishRebuild(ctx context.Context, stage Tree) error {
	stage.Cache = NewCache(16 << 20)
	x, err := stage.readHead(ctx)
	if err != nil {
		return err
	}
	live := map[string]bool{}
	if err = x.markRetained(live, newContentCheck(ctx)); err != nil {
		return err
	}
	var create []string
	for key := range live {
		if metadataKey(key) {
			create = append(create, t.Key(key))
			delete(live, key)
		} else if blocked(key) || strings.HasSuffix(key, "/plan") {
			return errMetadata
		}
	}
	// Only unreachable uploads may coexist with the requested chain. A
	// surviving plan could authorize a delayed finish after recovery.
	target := Tx{Tree: t, ctx: ctx}
	dirty := false
	if err = target.inventory(live, func(k string, _ time.Time) {
		if !strings.HasPrefix(k, "uploads/") || blocked(k) || strings.HasSuffix(k, "/plan") {
			dirty = true
		}
	}); err != nil {
		return err
	}
	if dirty {
		return Conflict
	}
	for _, key := range create {
		data, _, err := store.Read(ctx, stage.DB, key)
		if err != nil {
			return err
		}
		if err = store.Save(ctx, t.DB, key, data, ""); err != nil {
			return err
		}
	}
	return t.RestoreHead(ctx, encodeHead(x.Head))
}
