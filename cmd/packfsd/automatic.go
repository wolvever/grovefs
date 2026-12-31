package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/gofrs/flock"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/server"
)

// Keep one full backup and replace just the latest differential. Never
// fall back to the full backup when latest.zip is missing or damaged.
func (m maintenance) automatic(ctx context.Context, s server.Server, dir string) (string, error) {
	tr := s.Tree(m.check + m.backup + m.restore)
	if err := tr.CheckOutputDir(dir); err != nil {
		return "", err
	}
	lockName := filepath.Join(dir, "backup.lock")
	info, err := os.Lstat(lockName)
	fresh := errors.Is(err, os.ErrNotExist)
	if !fresh && (err != nil || !info.Mode().IsRegular()) {
		return "", errors.New("expected a regular backup.lock")
	}
	lock := flock.New(lockName)
	locked, err := lock.TryLock()
	if err != nil {
		return "", err
	}
	if !locked {
		return "", errors.New("backup directory is busy")
	}
	defer lock.Unlock()
	latest, full := filepath.Join(dir, "latest.zip"), filepath.Join(dir, "full.zip")
	active, err := os.Lstat(latest)
	if errors.Is(err, os.ErrNotExist) && m.backup != "" {
		files, err := os.ReadDir(dir)
		if err != nil {
			return "", err
		}
		if !fresh || len(files) != 1 || files[0].Name() != "backup.lock" {
			return "", errors.New("missing latest.zip in a nonempty backup directory")
		}
		return "Saved full metadata backup. Keep payload objects separately.", advanceBackup(ctx, tr, latest, nil, nil, nil)
	}
	if err != nil {
		return "", err
	}
	if !active.Mode().IsRegular() {
		return "", errors.New("expected a regular latest.zip")
	}
	var base *io.SectionReader
	original, err := os.Lstat(full)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	// An interrupted first rotation can leave two names for the same
	// full ZIP. Continue from that full backup, without a differential.
	if original != nil && !os.SameFile(original, active) {
		if !original.Mode().IsRegular() {
			return "", errors.New("expected a regular full.zip")
		}
		f, err := os.Open(full)
		if err != nil {
			return "", err
		}
		defer f.Close()
		base = io.NewSectionReader(f, 0, original.Size())
	}
	if m.restore != "" {
		return "Restored latest metadata. Check all retained file contents before resuming writes.", loadMetadata(ctx, tr, latest, "", base)
	}
	f, err := os.Open(latest)
	if err != nil {
		return "", err
	}
	defer f.Close()
	top := io.NewSectionReader(f, 0, active.Size())
	checkpoint, same, err := tr.Checkpoint(ctx, top, base)
	if err != nil {
		return "", err
	}
	if m.check != "" {
		msg := "Verified checkpoint, metadata and object references"
		if m.verifyContent {
			msg = "Verified checkpoint, metadata and file contents"
			err = tr.CheckContent(ctx)
		} else {
			err = tr.Check(ctx)
		}
		if err != nil {
			return "", err
		}
		_, _, end, err := store.ReadHead(ctx, tr.DB, tr.Key("head"))
		if err == nil && end != checkpoint.HeadDigest {
			return "", store.Conflict
		}
		return msg, err
	}
	if same {
		return "No revision change since the latest backup", nil
	}
	if base == nil {
		if original == nil {
			if err := os.Link(latest, full); err != nil {
				return "", err
			}
		}
		base = top
	}
	return "Updated differential metadata backup. Keep payload objects separately.", advanceBackup(ctx, tr, latest, checkpoint, base, f)
}

func advanceBackup(ctx context.Context, tr *tree.Tree, latest string, checkpoint *tree.BackupCheckpoint, base *io.SectionReader, old *os.File) error {
	f, err := os.CreateTemp(filepath.Dir(latest), ".backup-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = tr.BackupMetadataAt(ctx, f, base, checkpoint)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if old != nil {
		// Windows can prevent replacing an open file.
		if err := old.Close(); err != nil {
			return err
		}
	}
	if err := os.Rename(f.Name(), latest); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(filepath.Dir(latest))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
