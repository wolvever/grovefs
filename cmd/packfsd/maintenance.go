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

	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
)

type maintenance struct {
	check, recoverRoot, backup, restore, file, gc, compact, fromPrefix, baseFile string
	verifyContent                                                                bool
}

func (m *maintenance) register(fs *flag.FlagSet) {
	fs.StringVar(&m.compact, "compact", "", "Merge sparse pages and repack fragmented ZIPs for a root")
	fs.StringVar(&m.check, "check", "", "Check metadata and retained objects for a root without writing")
	fs.BoolVar(&m.verifyContent, "verify-content", false, "Read and verify every retained file with -check")
	fs.StringVar(&m.baseFile, "base-file", "", "Full metadata ZIP for differential backup or restore")
	fs.StringVar(&m.recoverRoot, "restore-head", "", "Restore a missing root head from trusted head JSON on stdin")
	fs.StringVar(&m.backup, "backup-metadata", "", "Save retained metadata for a root to a new ZIP file")
	fs.StringVar(&m.fromPrefix, "from-prefix", "", "Original namespace for an offline metadata move of the same root")
	fs.StringVar(&m.restore, "restore-metadata", "", "Restore missing metadata for a root from a trusted ZIP file")
	fs.StringVar(&m.file, "file", "", "Local ZIP file for metadata backup or restore")
	fs.StringVar(&m.gc, "gc", "", "collect one root and exit")
}
func (m maintenance) validate(args int) error {
	if m.verifyContent && m.check == "" {
		return errors.New("-verify-content requires -check")
	}
	if m.baseFile != "" && m.backup == "" && m.restore == "" {
		return errors.New("-base-file requires -backup-metadata or -restore-metadata")
	}
	if m.fromPrefix != "" && m.restore == "" {
		return errors.New("-from-prefix requires -restore-metadata")
	}
	actions := 0
	for _, root := range []string{m.check, m.recoverRoot, m.backup, m.restore, m.gc, m.compact} {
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
func (m maintenance) readOnly() bool { return m.check != "" || m.backup != "" }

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
	case m.backup != "":
		err = saveMetadata(ctx, s.Tree(m.backup), m.file, base)
		msg = "Saved retained metadata. Keep the referenced payload objects separately."
		if base != nil {
			msg = "Saved differential metadata. Keep the full base and referenced payload objects."
		}
	case m.restore != "":
		err = loadMetadata(ctx, s.Tree(m.restore), m.file, m.fromPrefix, base)
		msg = "Restored metadata. Run -check with -verify-content before resuming writes."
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

func saveMetadata(ctx context.Context, source *tree.Tree, name string, base *io.SectionReader) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = source.BackupMetadataSince(ctx, f, base)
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

func loadMetadata(ctx context.Context, target *tree.Tree, name, fromPrefix string, base *io.SectionReader) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return target.RestoreMetadataWithBase(ctx, f, info.Size(), fromPrefix, base)
}
