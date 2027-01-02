package tree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"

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
	old, err := saved.head(ctx, t.Key("head"), manifest.Digests["head"])
	if err != nil {
		return nil, false, err
	}
	if len(old.History) == 0 {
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
	if old.Replay && !head.Replay || old.Linked && !head.Linked || !t.acceptsHead(head) || old.SnapshotPolicy != "" && old.SnapshotPolicy != head.SnapshotPolicy {
		return nil, false, errMetadata
	}
	// Validate the saved graph even when the live head has not changed.
	// Only the head may occur in both archives. Extend the full index
	// with the differential so a small edit need not copy the base.
	digests := manifest.Digests
	if base != nil {
		for key, obj := range saved.objects {
			if key != t.Key("head") && prior.objects[key] != nil {
				return nil, false, errMetadata
			}
			prior.objects[key] = obj
		}
		saved.objects = prior.objects
		maps.Copy(priorManifest.Digests, manifest.Digests)
		digests = priorManifest.Digests
	}
	// Never fill a missing ZIP member from live data or a shared cache.
	// This walk stops at payload references. It needs no inventory.
	archive := t
	// A reader can change after readBackup. Bind the full reads used
	// for the comparison to the manifest, including rotated receipts.
	archive.DB = &checkpointStore{Store: saved, prefix: t.Key(""), expected: digests}
	scan := Tx{Tree: &archive, ctx: ctx, Head: old}
	live := retainedObjects{}
	savedRecords, err := scan.History()
	if err != nil {
		return nil, false, err
	}
	if err := scan.markRecords(live, nil, savedRecords); err != nil {
		return nil, false, err
	}
	// Expired records may remain only in the base, as for restore.
	for key := range manifest.Digests {
		if _, ok := live[key]; key != "head" && !ok {
			return nil, false, errMetadata
		}
	}
	checkpoint := &BackupCheckpoint{HeadDigest: digest, base: prior.manifestSHA, digests: digests}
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
			// Compare the entire overlap. A different block key can
			// preserve IDs and parents while changing retry receipts.
			// Retention may shorten this suffix, but cannot extend it.
			n := len(records) - i
			if found || i == 0 || n > len(savedRecords) || !slices.Equal(records[i:], savedRecords[:n]) {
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

// The checkpoint belongs to the caller. Only mutate a private copy of
// the outstanding keys. Parallel page reads can finish in any order.
type checkpointStore struct {
	store.Store
	prefix    string
	expected  map[string]string
	mu        sync.Mutex
	remaining map[string]string
}

func (s *checkpointStore) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	r, tag, err := s.Store.Get(ctx, key, off, n)
	k, ok := strings.CutPrefix(key, s.prefix)
	if err == nil && ok && off == 0 && n < 0 && s.expected[k] != "" {
		r = &checkpointBody{ReadCloser: r, store: s, key: k, h: sha256.New()}
	}
	return r, tag, err
}

type checkpointBody struct {
	io.ReadCloser
	store *checkpointStore
	key   string
	h     hash.Hash
	eof   bool
}

func (r *checkpointBody) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.h.Write(p[:n])
	r.eof = err == io.EOF
	return n, err
}

func (r *checkpointBody) Close() error {
	if err := r.ReadCloser.Close(); err != nil || !r.eof {
		return err
	}
	var digest [sha256.Size * 2]byte
	var buf [sha256.Size]byte
	hex.Encode(digest[:], r.h.Sum(buf[:0]))
	if string(digest[:]) != r.store.expected[r.key] {
		return fmt.Errorf("checkpoint mismatch at %q: %w", r.key, errMetadata)
	}
	r.store.mu.Lock()
	delete(r.store.remaining, r.key)
	r.store.mu.Unlock()
	return nil
}
