package tree

import (
	"context"
	"errors"
	"maps"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

const snapshotAttempts = 5

func (t *Tree) Snapshots(ctx context.Context) ([]packfs.Snapshot, error) {
	x, err := t.readHead(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]packfs.Snapshot, 0, len(x.Head.Snapshots))
	for _, name := range slices.Sorted(maps.Keys(x.Head.Snapshots)) {
		out = append(out, packfs.Snapshot{Name: name, Revision: x.Head.Snapshots[name]})
	}
	return out, nil
}

// Keep the read, retention check and publication on one head generation.
// A concurrent collector, snapshot or writer invalidates the same condition.
// Retry transient head CAS conflicts without masking a conflicting snapshot name.
func (t *Tree) Snapshot(ctx context.Context, ref packfs.Snapshot, remove bool) error {
	if !packfs.ValidSnapshotName(ref.Name) || !revisionID(ref.Revision) {
		return Bad
	}
	var lastErr error
	for attempt := range snapshotAttempts {
		x, err := t.readHead(ctx)
		if err != nil {
			return err
		}
		current, ok := x.Head.Snapshots[ref.Name]
		if ok && current != ref.Revision {
			return Conflict
		}
		if remove != ok {
			return nil
		}
		refs := maps.Clone(x.Head.Snapshots)
		if remove {
			delete(refs, ref.Name)
		} else {
			if len(refs) >= 128 {
				return packfs.TooLarge
			}
			if _, err = x.At(ref.Revision); err != nil {
				return err
			}
			if refs == nil {
				refs = map[string]string{}
			}
			refs[ref.Name] = ref.Revision
		}
		x.Head.Snapshots = refs
		x.Head.Epoch = ID()
		err = store.Save(ctx, t.DB, t.Key("head"), encodeHead(x.Head), x.tag)
		if !errors.Is(err, store.Conflict) {
			return err
		}
		lastErr = err
		if attempt == snapshotAttempts-1 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(5+rand.IntN(15)) * time.Millisecond << attempt):
		}
	}
	return lastErr
}
