package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
)

type maintenance struct {
	check, recoverRoot, backup, restore, file, gc, compact, refs string
}

func (m *maintenance) register(fs *flag.FlagSet) {
	fs.StringVar(&m.compact, "compact", "", "Merge sparse pages and repack fragmented ZIPs for a root")
	fs.StringVar(&m.refs, "archive-refs", "", "List archives referenced by retained working revisions")
	fs.StringVar(&m.check, "check", "", "Check metadata and retained objects for a root without writing")
	fs.StringVar(&m.recoverRoot, "restore-head", "", "Restore a missing root head from trusted head JSON on stdin")
	fs.StringVar(&m.backup, "backup-metadata", "", "Save retained metadata for a root to a new ZIP file")
	fs.StringVar(&m.restore, "restore-metadata", "", "Restore missing metadata for a root from a trusted ZIP file")
	fs.StringVar(&m.file, "file", "", "Local ZIP file for metadata backup or restore")
	fs.StringVar(&m.gc, "gc", "", "collect one root and exit")
}
func (m maintenance) validate(args int) error {
	actions := 0
	for _, root := range []string{m.check, m.recoverRoot, m.backup, m.restore, m.gc, m.compact, m.refs} {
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
	if (m.backup != "" || m.restore != "") != (m.file != "") {
		return errors.New("use -file with -backup-metadata or -restore-metadata")
	}
	return nil
}
func (m maintenance) readOnly() bool { return m.check != "" || m.backup != "" || m.refs != "" }

func (m maintenance) run(ctx context.Context, s server.Server, in io.Reader, out io.Writer) error {
	var msg string
	var err error
	switch {
	case m.backup != "":
		err = saveMetadata(ctx, s.Tree(m.backup), m.file)
		msg = "Saved retained metadata. Keep the referenced payload objects separately."
	case m.restore != "":
		err = loadMetadata(ctx, s.Tree(m.restore), m.file)
		msg = "Restored metadata. Run -check and verify file contents before resuming writes."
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
		msg = "Restored missing head. Run -check before resuming writes."
	case m.refs != "":
		ids, e := s.Tree(m.refs).ArchiveDependencies(ctx)
		if e != nil {
			return e
		}
		for _, id := range ids {
			if _, e = fmt.Fprintln(out, id); e != nil {
				return e
			}
		}
		return nil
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

type metadataWriter interface {
	BackupMetadata(context.Context, io.Writer) error
}
type metadataRestorer interface {
	RestoreMetadata(context.Context, io.ReaderAt, int64) error
}

func saveMetadata(ctx context.Context, source metadataWriter, name string) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = source.BackupMetadata(ctx, f)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		_ = os.Remove(name)
	}
	return err
}

func loadMetadata(ctx context.Context, target metadataRestorer, name string) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return target.RestoreMetadata(ctx, f, info.Size())
}
