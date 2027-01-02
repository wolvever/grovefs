package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
	"golang.org/x/sync/errgroup"
)

// Claims are immutable, independent of the head, and survive retention.
// Bind a differential to the exact full manifest, including its checksum.
const releaseManifestName = "releases.json"

// A v1 claim with its map key occupies more than 256 bytes.
const maxReleaseClaims = maxManifest / 256

type releaseManifest struct {
	Version int                      `json:"formatVersion"`
	Prefix  string                   `json:"prefix"`
	Root    string                   `json:"root"`
	Base    string                   `json:"baseManifestSHA256,omitempty"`
	Claims  map[string]releaseRecord `json:"claims"`
}

func validRelease(r releaseRecord) bool {
	return r.Version == 1 && validDigest(r.Root) && revisionID(r.Revision) && validDigest(r.Digest)
}

func (m releaseManifest) encode() []byte {
	return checkedRecord(releaseManifestName, JSON(m))
}

func (m releaseManifest) read(ctx context.Context, src io.ReaderAt, size int64, base string) (map[string]releaseRecord, string, error) {
	if size < 0 || size > maxManifest+(1<<20) {
		return nil, "", errMetadata
	}
	z, err := zip.NewReader(src, size)
	if err != nil || len(z.File) != 1 || z.File[0].Name != releaseManifestName || !z.File[0].Mode().IsRegular() ||
		z.File[0].UncompressedSize64 > maxManifest {
		return nil, "", errMetadata
	}
	f, err := z.File[0].Open()
	if err != nil {
		return nil, "", err
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxManifest+1))
	if err = finishRead(f, err); err != nil {
		return nil, "", err
	}
	var got releaseManifest
	// Exact canonical bytes reject extra fields, duplicate keys and legacy
	// checksum-free records. Every member must belong to this root.
	// The only extra opening braces in canonical v1 are in the prefix.
	if len(raw) > maxManifest || bytes.Count(raw, []byte{'{'}) > maxReleaseClaims+2+strings.Count(m.Prefix, "{") ||
		!bytes.Contains(raw, []byte(recordFooter)) || !validRecord(releaseManifestName, raw) ||
		json.Unmarshal(raw, &got) != nil || got.Version != m.Version ||
		got.Prefix != m.Prefix || got.Root != m.Root || got.Base != base || got.Claims == nil ||
		base == "" && len(got.Claims) == 0 || len(got.Claims) > maxReleaseClaims {
		return nil, "", errMetadata
	}
	for key, r := range got.Claims {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		if !validDigest(key) || !validRelease(r) || r.Root != m.Root {
			return nil, "", errMetadata
		}
	}
	if !bytes.Equal(raw, got.encode()) {
		return nil, "", errMetadata
	}
	return got.Claims, api.Hash(raw), nil
}

func (t Tree) releaseBase(ctx context.Context, base *io.SectionReader) (releaseManifest, map[string]releaseRecord, error) {
	prefix, root := backupLocation(t.Root)
	m := releaseManifest{Version: 1, Prefix: prefix, Root: root}
	if !ValidPrefix(prefix) || !validDigest(root) {
		return m, nil, Bad
	}
	if err := ctx.Err(); err != nil || base == nil {
		return m, nil, err
	}
	prior, sum, err := m.read(ctx, base, base.Size(), "")
	m.Base = sum
	return m, prior, err
}

// Overlap remote GETs in bounded batches. Keep claim accounting in LIST
// order and join all readers before reusing a batch or returning an error.
func (t Tree) walkReleaseClaims(ctx context.Context, prefix string, accept func(string, releaseRecord) error) error {
	type entry struct {
		key   string
		claim releaseRecord
	}
	read := func(ctx context.Context, item *entry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		key := item.key
		r, _, err := t.DB.Get(ctx, key, 0, -1)
		if err != nil {
			return err
		}
		const maxRecord = 512
		raw, err := io.ReadAll(io.LimitReader(r, maxRecord+1))
		if err = finishRead(r, err); err != nil {
			return err
		}
		var claim releaseRecord
		if len(raw) > maxRecord || json.Unmarshal(raw, &claim) != nil || !validRelease(claim) ||
			!bytes.Equal(raw, checkedRecord(key, JSON(claim))) {
			return errMetadata
		}
		item.claim = claim
		return nil
	}
	limit := 1
	if _, remote := t.DB.(store.Direct); remote {
		limit = 24
	}
	batch := make([]entry, 0, limit)
	flush := func() error {
		if len(batch) == 1 {
			if err := read(ctx, &batch[0]); err != nil {
				return err
			}
		} else if len(batch) > 1 {
			g, child := errgroup.WithContext(ctx)
			g.SetLimit(6)
			for i := range batch {
				if child.Err() != nil {
					break
				}
				g.Go(func() error { return read(child, &batch[i]) })
			}
			if err := g.Wait(); err != nil {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, item := range batch {
			if err := accept(item.key[len(prefix):], item.claim); err != nil {
				return err
			}
		}
		batch = batch[:0]
		return nil
	}
	err := t.DB.Walk(ctx, prefix, func(key string, _ time.Time) error {
		id, ok := strings.CutPrefix(key, prefix)
		if !ok || !validDigest(id) {
			return errMetadata
		}
		batch = append(batch, entry{key: key})
		if len(batch) == cap(batch) {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	return flush()
}

// BackupReleases saves only this root's reservations. Pause release jobs
// for a complete inventory. Ordinary commits can continue.
func (t Tree) BackupReleases(ctx context.Context, dst io.Writer, base *io.SectionReader) error {
	m, prior, err := t.releaseBase(ctx, base)
	if err != nil {
		return err
	}
	m.Claims = make(map[string]releaseRecord)
	prefix := m.Prefix + "/releases/"
	missing := len(prior)
	err = t.walkReleaseClaims(ctx, prefix, func(id string, claim releaseRecord) error {
		if previous, ok := prior[id]; ok {
			if previous != claim {
				return Conflict
			}
			// Mark the entry as seen. A repeated listing cannot hide a gap.
			prior[id] = releaseRecord{}
			missing--
		} else if claim.Root == m.Root {
			if _, duplicate := m.Claims[id]; duplicate {
				return errMetadata
			}
			if len(m.Claims) >= maxReleaseClaims {
				return api.TooLarge
			}
			m.Claims[id] = claim
		}
		return nil
	})
	if err != nil {
		return err
	}
	if missing != 0 || base == nil && len(m.Claims) == 0 {
		return errors.New("missing release reservations")
	}
	raw := m.encode()
	if len(raw) > maxManifest {
		return api.TooLarge
	}
	z := zip.NewWriter(dst)
	w, err := z.Create(releaseManifestName)
	if err != nil {
		return err
	}
	if _, err = w.Write(raw); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return z.Close()
}

// RestoreReleases fills only missing reservations. Validate both archives
// and all existing records before any create. Never touch the public ZIPs.
func (t Tree) RestoreReleases(ctx context.Context, src io.ReaderAt, size int64, base *io.SectionReader) error {
	m, prior, err := t.releaseBase(ctx, base)
	if err != nil {
		return err
	}
	claims, _, err := m.read(ctx, src, size, m.Base)
	if err != nil {
		return err
	}
	for id, claim := range prior {
		if _, duplicate := claims[id]; duplicate {
			return errMetadata
		}
		claims[id] = claim
	}
	t.Root = m.Prefix + "/releases"
	create, err := missingRecords(ctx, t, claims, func(ctx context.Context, id string, claim releaseRecord) (bool, error) {
		key := t.Key(id)
		return checkReleaseRecord(ctx, t.DB, key, checkedRecord(key, JSON(claim)))
	})
	if err != nil {
		return err
	}
	for _, id := range create {
		key := t.Key(id)
		raw := checkedRecord(key, JSON(claims[id]))
		if putErr := store.Save(ctx, t.DB, key, raw, ""); putErr != nil {
			found, err := checkReleaseRecord(ctx, t.DB, key, raw)
			if err != nil {
				return err
			}
			if !found {
				return putErr
			}
			if err := store.SyncPublished(t.DB, key); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}
