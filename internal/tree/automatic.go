package tree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"slices"

	"github.com/wolvever/packfs/internal/store"
)

// BackupCheckpoint binds an automatic rotation to a checked head, full
// base and the verified hashes in the previous ZIP.
type BackupCheckpoint struct {
	HeadDigest string
	base       string
	digests    map[string]string
}

// Checkpoint compares an independent backup with the live head. Its digest
// pins a subsequent backup to the checked state. A missing link is ambiguous
// after retention and must never advance the checkpoint automatically.
func (t Tree) Checkpoint(ctx context.Context, latest, base *io.SectionReader) (*BackupCheckpoint, bool, error) {
	t.Cache = nil
	prior, priorManifest, err := t.fullBase(ctx, base, "")
	if err != nil {
		return nil, false, err
	}
	saved, manifest, err := t.readBackup(ctx, latest, latest.Size(), "", prior.manifestSHA)
	if err != nil {
		return nil, false, err
	}
	data, _, err := store.Read(ctx, saved, t.Key("head"))
	if err != nil {
		return nil, false, err
	}
	old, err := decodeHead(data)
	if err != nil || len(old.History) == 0 {
		return nil, false, errMetadata
	}
	raw, _, digest, err := store.ReadHead(ctx, t.DB, t.Key("head"))
	if err != nil {
		return nil, false, err
	}
	head, err := decodeHead(raw)
	if err != nil {
		return nil, false, err
	}
	if old.Replay && !head.Replay || old.Linked && !head.Linked || head.Linked && (t.SourceDB == nil || len(t.SourceZIPs) == 0) {
		return nil, false, errMetadata
	}
	maps.Copy(manifest.Digests, priorManifest.Digests)
	checkpoint := &BackupCheckpoint{HeadDigest: digest, base: prior.manifestSHA, digests: manifest.Digests}
	if base == nil {
		// The first rotation promotes the latest full ZIP to the base.
		checkpoint.base = saved.manifestSHA
	}
	// GC and a restore can change the epoch or candidate set without
	// publishing a revision.
	old.Epoch, old.Candidates = head.Epoch, head.Candidates
	if bytes.Equal(encodeHead(old), encodeHead(head)) {
		return checkpoint, true, nil
	}
	x := Tx{Tree: &t, ctx: ctx, Head: head}
	records, err := x.History()
	if err != nil {
		return nil, false, err
	}
	found := false
	for i, r := range records {
		if i > 0 && records[i-1].Parent != r.ID {
			return nil, false, errMetadata
		}
		if r.ID == old.History[0].ID {
			// The head is mutable. Check every retained recent receipt,
			// even if it has since moved into an immutable block.
			n := min(len(old.History), len(records)-i)
			if found || i == 0 || !slices.Equal(records[i:i+n], old.History[:n]) {
				return nil, false, errMetadata
			}
			found = true
		}
	}
	if found {
		return checkpoint, false, nil
	}
	return nil, false, errors.New("head does not retain the backup checkpoint. Check for rollback, divergent history or expired retention")
}
