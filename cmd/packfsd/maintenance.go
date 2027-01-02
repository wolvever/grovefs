package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
)

type maintenance struct {
	replay, revision, snapshot, versionID                                        string
	recoverable                                                                  bool
	salvage, backupDir, link, sha256, base                                       string
	check, recoverRoot, backup, restore, file, gc, compact, fromPrefix, baseFile string
	verifyContent, releasesOnly                                                  bool
}

func (m *maintenance) register(fs *flag.FlagSet) {
	fs.StringVar(&m.backupDir, "backup-dir", "", "Private directory for automatic metadata backup, checkpoint comparison or restore")
	fs.StringVar(&m.salvage, "salvage", "", "Read surviving uploads for a root and save candidate bytes in a new directory")
	fs.StringVar(&m.link, "link-zip", "", "Publish a configured source ZIP as a replacement for this root")
	fs.StringVar(&m.sha256, "sha256", "", "Expected SHA-256 of the source ZIP")
	fs.BoolVar(&m.recoverable, "recoverable", false, "Record recovery data from the first -link-zip onward")
	fs.StringVar(&m.replay, "replay", "", "Rebuild this root in isolated storage from a linked ZIP and surviving packs")
	fs.StringVar(&m.snapshot, "snapshot", "", "Export a retained revision to the configured ZIP key for this root")
	fs.StringVar(&m.versionID, "version-id", "", "External version for -snapshot or -check with -revision (defaults to the revision ID)")
	fs.StringVar(&m.revision, "revision", "", "Acknowledged revision ID for -replay, -snapshot or a release check")
	fs.StringVar(&m.base, "base", "", "Required revision for -link-zip (0 for a new root). For -replay, specify a full ZIP revision or latest for the shortest complete interval")
	fs.StringVar(&m.compact, "compact", "", "Merge sparse pages and repack fragmented ZIPs for a root")
	fs.StringVar(&m.check, "check", "", "Check metadata and retained objects for a root without writing")
	fs.BoolVar(&m.verifyContent, "verify-content", false, "Read and verify every retained file with -check")
	fs.BoolVar(&m.releasesOnly, "releases-only", false, "Back up or restore only the private ZIP reservations of this root with -file")
	fs.StringVar(&m.baseFile, "base-file", "", "Full metadata ZIP for differential backup or restore")
	fs.StringVar(&m.recoverRoot, "restore-head", "", "Restore a missing root head from trusted head JSON on stdin")
	fs.StringVar(&m.backup, "backup-metadata", "", "Save retained metadata for a root to a new ZIP file")
	fs.StringVar(&m.fromPrefix, "from-prefix", "", "Original namespace for an offline metadata move of the same root")
	fs.StringVar(&m.restore, "restore-metadata", "", "Restore missing metadata for a root from a trusted ZIP file")
	fs.StringVar(&m.file, "file", "", "Metadata backup ZIP or new salvage directory")
	fs.StringVar(&m.gc, "gc", "", "collect one root and exit")
}
func (m maintenance) validate(args int) error {
	if m.verifyContent && m.check == "" {
		return errors.New("-verify-content requires -check")
	}
	if m.releasesOnly && (m.backup == "" && m.restore == "" || m.backupDir != "" || m.fromPrefix != "") {
		return errors.New("use -releases-only with -backup-metadata or -restore-metadata and -file in the same namespace")
	}
	if m.baseFile != "" && m.backup == "" && m.restore == "" {
		return errors.New("-base-file requires -backup-metadata or -restore-metadata")
	}
	if m.fromPrefix != "" && m.restore == "" {
		return errors.New("-from-prefix requires -restore-metadata")
	}
	if m.recoverable && (m.link == "" || m.base != "0") {
		return errors.New("-recoverable requires -link-zip with -base 0")
	}
	releaseCheck := m.check != "" && m.revision != ""
	if releaseCheck && (m.verifyContent || m.backupDir != "") {
		return errors.New("a release check cannot use -verify-content or -backup-dir")
	}
	if (m.replay != "" || m.snapshot != "" || releaseCheck) != (m.revision != "") || m.versionID != "" && m.snapshot == "" && !releaseCheck {
		return errors.New("use -revision with -replay, -snapshot or -check and -version-id only for a ZIP release")
	}
	if m.link != "" {
		if m.sha256 == "" || m.base == "" {
			return errors.New("-link-zip requires -sha256 and -base")
		}
	} else if m.sha256 != "" || m.base != "" && m.replay == "" {
		return errors.New("use -sha256 with -link-zip and -base with -link-zip or -replay")
	}
	if m.backupDir != "" && (m.check == "" && m.backup == "" && m.restore == "" || m.file != "" || m.fromPrefix != "" || m.baseFile != "") {
		return errors.New("use -backup-dir only with -check, -backup-metadata or -restore-metadata and no other file options")
	}
	actions := 0
	for _, root := range []string{m.replay, m.snapshot, m.link, m.salvage, m.check, m.recoverRoot, m.backup, m.restore, m.gc, m.compact} {
		if root == "" {
			continue
		}
		if !packfs.Valid(root) {
			return errors.New("specify an absolute root path")
		}
		actions++
	}
	if args != 0 || actions > 1 && !(actions == 2 && m.gc != "" && m.gc == m.compact) {
		return errors.New("select one maintenance operation. Only -compact and -gc may run together on the same root")
	}
	if m.backupDir == "" && (m.backup != "" || m.restore != "" || m.salvage != "") != (m.file != "") {
		return errors.New("use -file with -backup-metadata, -restore-metadata or -salvage")
	}
	return nil
}
func (m maintenance) readOnly() bool { return m.check != "" || m.backup != "" || m.salvage != "" }

func (m maintenance) run(ctx context.Context, s server.Server, in io.Reader, out io.Writer) error {
	var msg string
	var err error
	var base *io.SectionReader
	if m.baseFile != "" {
		f, e := os.Open(m.baseFile)
		if e != nil {
			return e
		}
		defer f.Close()
		info, e := f.Stat()
		if e != nil {
			return e
		}
		base = io.NewSectionReader(f, 0, info.Size())
	}
	switch {
	case m.backupDir != "":
		msg, err = m.automatic(ctx, s, m.backupDir)
	case m.salvage != "":
		err = s.Tree(m.salvage).Salvage(ctx, m.file)
		msg = "Saved candidate bytes. Check inventory.jsonl for omissions. Paths and versions are unconfirmed."
	case m.snapshot != "" || m.check != "" && m.revision != "":
		var result tree.SnapshotResult
		if m.check != "" {
			result, err = s.Tree(m.check).VerifySnapshot(ctx, m.revision, m.versionID)
		} else {
			result, err = s.Tree(m.snapshot).ExportSnapshot(ctx, m.revision, m.versionID)
		}
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(result)
	case m.link != "":
		tr := s.Tree(m.link)
		tr.Recoverable = m.recoverable
		rev, e := tr.LinkZIP(ctx, m.base, m.sha256)
		if e != nil {
			return e
		}
		msg = rev.ID
	case m.replay != "":
		var first string
		var count int
		first, count, err = s.Tree(m.replay).RebuildRange(ctx, m.revision, m.base)
		msg = "Rebuilt and verified history through " + m.revision
		if m.base == "latest" {
			msg = fmt.Sprintf("Rebuilt and verified %d revisions from %s through %s", count, first, m.revision)
		}
	case m.backup != "":
		err = m.saveMetadata(ctx, s.Tree(m.backup), m.file, base)
		msg = "Saved retained metadata. Keep the referenced payload objects separately."
		if m.releasesOnly {
			msg = "Saved release reservations. Keep the full base and public ZIPs separately."
		} else if base != nil {
			msg = "Saved differential metadata. Keep the full base and referenced payload objects."
		}
	case m.restore != "":
		err = m.loadMetadata(ctx, s.Tree(m.restore), m.file, m.fromPrefix, base)
		msg = "Restored metadata. Run -check with -verify-content before resuming writes."
		if m.releasesOnly {
			msg = "Restored release reservations. Verify the published ZIPs separately."
		}
	case m.verifyContent:
		err = s.Tree(m.check).CheckContent(ctx)
		msg = "Verified metadata and retained file contents"
	case m.check != "":
		err = s.Tree(m.check).Check(ctx)
		msg = "Verified metadata and retained object references"
	case m.recoverRoot != "":
		const maxHead = 16 << 20
		raw, e := io.ReadAll(io.LimitReader(in, maxHead+1))
		if e != nil || len(raw) > maxHead {
			return errors.New("cannot read saved head JSON up to 16 MiB")
		}
		err = s.Tree(m.recoverRoot).RestoreHead(ctx, raw)
		msg = "Restored missing head. Run -check with -verify-content before resuming writes."
	default:
		if m.compact != "" {
			result, e := s.Tree(m.compact).Compact(ctx, 256<<20)
			if e != nil {
				return e
			}
			log.Printf("maintenance: %+v", result)
		}
		if m.gc != "" {
			n, e := s.Tree(m.gc).Collect(ctx, time.Now())
			if e != nil {
				return e
			}
			log.Printf("removed %d objects", n)
		}
		return nil
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, msg)
	return err
}

func (m maintenance) saveMetadata(ctx context.Context, source *tree.Tree, name string, base *io.SectionReader) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if m.releasesOnly {
		err = source.BackupReleases(ctx, f, base)
	} else {
		err = source.BackupMetadataSince(ctx, f, base)
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		_ = os.Remove(name)
		return err
	}
	return store.SyncDir(filepath.Dir(name))
}

func (m maintenance) loadMetadata(ctx context.Context, target *tree.Tree, name, fromPrefix string, base *io.SectionReader) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if m.releasesOnly {
		return target.RestoreReleases(ctx, f, info.Size(), base)
	}
	return target.RestoreMetadataWithBase(ctx, f, info.Size(), fromPrefix, base)
}
