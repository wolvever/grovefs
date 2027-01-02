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

// Bind a hybrid output to one root, revision and exact ZIP digest before
// writing it. This claim survives deletion of the external object. It is
// a reservation, never proof of publication. Ordinary edits do not use it.
func (x *Tx) claimRelease(key, sum string, create bool) error {
	target, fold := x.Snapshot, key
	if _, disk := x.SourceDB.(store.Disk); disk {
		fold = strings.ToLower(key)
	}
	name := target.prefix + "/releases/" + api.Hash([]byte(target.namespace+"\x00"+fold))
	_, root := backupLocation(x.Root)
	raw := checkedRecord(name, JSON(struct {
		Version  int    `json:"formatVersion"`
		Root     string `json:"root"`
		Revision string `json:"revision"`
		Digest   string `json:"sha256"`
	}{1, root, x.ID, sum}))
	check := func() error {
		r, _, err := x.DB.Get(x.ctx, name, 0, -1)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(r, int64(len(raw))+1))
		if err = finishRead(r, err); err != nil {
			return err
		}
		if !bytes.Equal(data, raw) {
			return Conflict
		}
		return nil
	}
	err := check()
	if !create {
		return err
	}
	if errors.Is(err, Missing) {
		// Older publishers did not reserve keys. Never reserve another
		// release's URL merely because a new writer attempted to use it.
		if err := x.checkReleaseZIP(key, sum, true); err != nil {
			return err
		}
		putErr := store.Save(x.ctx, x.DB, name, raw, "")
		if putErr == nil {
			return nil
		}
		// Resolve both races and lost replies against the exact bytes.
		err = check()
		if errors.Is(err, Missing) {
			return putErr
		}
	}
	if err != nil {
		return err
	}
	// An earlier disk writer may not have synced the new directory.
	return store.SyncPublished(x.DB, name)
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
		if err = x.claimRelease(key, sum, false); err != nil {
			return SnapshotResult{}, err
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
