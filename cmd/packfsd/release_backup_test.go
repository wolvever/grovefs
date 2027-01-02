package main

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/server"
)

func TestReleaseBackupCommand(t *testing.T) {
	const root = "/app"
	ctx := t.Context()
	dir := t.TempDir()
	db := store.Disk(dir)
	s := server.Server{DB: db, Prefix: "test"}
	run := func(args ...string) error {
		t.Helper()
		var m maintenance
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		m.register(fs)
		if err := fs.Parse(append([]string{"-releases-only"}, args...)); err != nil {
			return err
		}
		if err := m.validate(fs.NArg()); err != nil {
			return err
		}
		if m.readOnly() != (m.backup != "") {
			t.Fatal("wrong operation mode")
		}
		return m.run(ctx, s, nil, io.Discard)
	}
	base, delta := filepath.Join(t.TempDir(), "full.zip"), filepath.Join(t.TempDir(), "change.zip")
	for _, args := range [][]string{
		{"-check", root},
		{"-restore-metadata", root, "-file", base, "-from-prefix", "other"},
		{"-backup-metadata", root, "-backup-dir", t.TempDir()},
		{"-backup-metadata", root},
		{"-backup-metadata", root, "-file", base},
	} {
		if run(args...) == nil {
			t.Fatal("accepted invalid flags or missing claims", args)
		}
	}
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatal("left failed archive", err)
	}
	tr := s.Tree(root)
	target, err := tree.NewSnapshotTarget("projects/{version_id}.zip", s.Prefix, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	tr.Snapshot, tr.SourceDB = target, db
	r, err := tr.WriteContent(ctx, "/f", "0", "token", false, strings.NewReader("content"))
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range []string{"a", "b"} {
		if _, err := tr.ExportSnapshot(ctx, r.ID, v); err != nil {
			t.Fatal(err)
		}
		args := []string{"-backup-metadata", root, "-file", base}
		if i == 1 {
			args = []string{"-backup-metadata", root, "-file", delta, "-base-file", base}
		}
		if err := run(args...); err != nil {
			t.Fatal(err)
		}
		if run(args...) == nil {
			t.Fatal("overwrote archive")
		}
	}
	// Simulate complete loss of the private reservation directory on disk.
	if err := os.RemoveAll(filepath.Join(dir, s.Prefix, "releases")); err != nil {
		t.Fatal(err)
	}
	if err := run("-restore-metadata", root, "-file", delta, "-base-file", base); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"a", "b"} {
		if _, err := tr.VerifySnapshot(ctx, r.ID, v); err != nil {
			t.Fatal(err)
		}
	}
}
