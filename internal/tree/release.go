package tree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

type releaseRecord struct {
	Version  int    `json:"formatVersion"`
	Root     string `json:"root"`
	Revision string `json:"revision"`
	Digest   string `json:"sha256"`
}

// Only a missing key at open proves absence. Errors from the body or
// its Close must never authorize a new reservation.
func checkReleaseRecord(ctx context.Context, db store.Store, name string, raw []byte) (bool, error) {
	r, _, err := db.Get(ctx, name, 0, -1)
	if errors.Is(err, Missing) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	data, err := io.ReadAll(io.LimitReader(r, int64(len(raw))+1))
	if err = finishRead(r, err); err != nil {
		return false, err
	}
	if !bytes.Equal(data, raw) {
		return false, Conflict
	}
	return true, nil
}

// Bind a hybrid output to one root, revision and exact ZIP digest before
// writing it. An existing claim means the ZIP may already exist. It is
// never proof of publication. Ordinary edits do not use it.
func (x *Tx) claimRelease(key, sum string, create bool) (existing bool, err error) {
	target, fold := x.Snapshot, key
	if _, disk := x.SourceDB.(store.Disk); disk {
		fold = strings.ToLower(key)
	}
	name := target.prefix + "/releases/" + api.Hash([]byte(target.namespace+"\x00"+fold))
	_, root := backupLocation(x.Root)
	raw := checkedRecord(name, JSON(releaseRecord{1, root, x.ID, sum}))
	found, err := checkReleaseRecord(x.ctx, x.DB, name, raw)
	if err != nil || !create {
		return found, err
	}
	if !found {
		// Older publishers did not reserve keys. Never reserve another
		// release's URL merely because a new writer attempted to use it.
		if err := x.checkReleaseZIP(key, sum, true); err != nil {
			return false, err
		}
		putErr := store.Save(x.ctx, x.DB, name, raw, "")
		if putErr == nil {
			return false, nil
		}
		// Resolve both races and lost replies against the exact bytes.
		found, err = checkReleaseRecord(x.ctx, x.DB, name, raw)
		if err != nil {
			return false, err
		}
		if !found {
			return false, putErr
		}
	}
	// An earlier disk writer may not have synced the new directory.
	return true, store.SyncPublished(x.DB, name)
}

func (x *Tx) checkReleaseZIP(key, sum string, allowMissing bool) error {
	r, err := store.OpenSnapshot(x.ctx, x.SourceDB, key)
	if err != nil {
		if allowMissing && errors.Is(err, Missing) {
			return nil
		}
		return err
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(r, snapshotLimit+1))
	if err = finishRead(r, err); err != nil {
		return err
	}
	if n > snapshotLimit || hex.EncodeToString(h.Sum(nil)) != sum {
		if !allowMissing {
			return errMetadata
		}
		return Conflict
	}
	return nil
}

// VerifySnapshot checks one trusted release candidate. The caller provides
// the acknowledged revision. A missing receipt cannot distinguish a failed
// writer from expired history and never authorizes removal of an object.
func (t *Tree) VerifySnapshot(ctx context.Context, revision, version string) (SnapshotResult, error) {
	return t.snapshotAt(ctx, revision, version, true)
}

func (x *Tx) verifySnapshot(version string) (SnapshotResult, error) {
	key, err := x.Snapshot.key(version)
	if err != nil || x.SourceDB == nil {
		return SnapshotResult{}, Bad
	}
	h := sha256.New()
	if err = x.WriteSnapshot(h); err != nil {
		return SnapshotResult{}, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if x.snapshotPolicy() == "" {
		found, err := x.claimRelease(key, sum, false)
		if err != nil {
			return SnapshotResult{}, err
		}
		if !found {
			return SnapshotResult{}, Missing
		}
	}
	if err = x.checkReleaseZIP(key, sum, false); err != nil {
		return SnapshotResult{}, err
	}
	_, tag, digest, err := store.ReadHead(x.ctx, x.DB, x.Key("head"))
	if err != nil {
		return SnapshotResult{}, err
	}
	if tag != x.tag || digest != x.headDigest {
		return SnapshotResult{}, Conflict
	}
	return x.snapshotResult(key, sum), nil
}
