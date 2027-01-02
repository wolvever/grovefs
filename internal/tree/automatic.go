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
	if old.Replay && !head.Replay || old.Linked && !head.Linked || head.Linked && (t.SourceDB == nil || len(t.SourceZIPs) == 0) {
		return nil, false, errMetadata
	}
	// Only the head may occur in both archives. Check the saved head's
	// direct references even when the live head has not changed.
	for key, digest := range priorManifest.Digests {
		if key == "head" {
			continue
		}
		if _, exists := manifest.Digests[key]; exists {
			return nil, false, errMetadata
		}
		manifest.Digests[key] = digest
	}
	for _, r := range old.History {
		if manifest.Digests["views/"+r.ID] == "" {
			return nil, false, errMetadata
		}
	}
	for _, block := range old.Blocks {
		if manifest.Digests[block.Key] == "" {
			return nil, false, errMetadata
		}
	}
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
