package main

import (
	"archive/zip"
	"bytes"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/server"
)

func TestMaintenanceCommands(t *testing.T) {
	ctx := t.Context()
	s := server.Server{DB: store.Disk(t.TempDir()), Prefix: "test"}
	tr := s.Tree("/demo")
	rev, e := tr.WriteContent(ctx, "/file", "0", "create", false, strings.NewReader("data"))
	if e != nil {
		t.Fatal(e)
	}
	file := filepath.Join(t.TempDir(), "meta.zip")
	run := func(args ...string) error {
		var m maintenance
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		m.register(fs)
		if err := fs.Parse(args); err != nil {
			return err
		}
		if err := m.validate(fs.NArg()); err != nil {
			return err
		}
		return m.run(ctx, s, strings.NewReader(""), io.Discard)
	}
	if run("-check", "/demo", "-from-prefix", "old/v1") == nil {
		t.Fatal("accepted a source prefix outside a metadata restore")
	}
	if e = run("-backup-metadata", "/demo", "-file", file); e != nil {
		t.Fatal(e)
	}
	for _, args := range [][]string{{"-backup-metadata", "/demo", "-file", file}, {"-backup-metadata", "/demo"}, {"-restore-metadata", "/demo", "-file", file, "-gc", "/demo"}, {"-file", file}, {"-gc", "/demo", "-compact", "/other"}} {
		if run(args...) == nil {
			t.Fatal("unexpected success", args)
		}
	}
	for _, args := range [][]string{{"-verify-content"}, {"-check", "/demo", "-base-file", file}, {"-backup-metadata", "/demo", "-file", file + ".bad", "-verify-content"}} {
		if run(args...) == nil {
			t.Fatal("unexpected success", args)
		}
	}
	delta := file + ".delta"
	if e = run("-backup-metadata", "/demo", "-file", delta, "-base-file", file); e != nil {
		t.Fatal(e)
	}
	if e = tr.DB.Delete(ctx, tr.Key("head")); e != nil {
		t.Fatal(e)
	}
	if e = run("-restore-metadata", "/demo", "-file", file); e != nil {
		t.Fatal(e)
	}
	if e = tr.DB.Delete(ctx, tr.Key("head")); e != nil {
		t.Fatal(e)
	}
	if run("-restore-metadata", "/demo", "-file", delta) == nil {
		t.Fatal("restored without required base")
	}
	if e = run("-restore-metadata", "/demo", "-file", delta, "-base-file", file); e != nil {
		t.Fatal(e)
	}
	if e = run("-check", "/demo", "-verify-content"); e != nil {
		t.Fatal(e)
	}
	if e = run("-check", "/demo"); e != nil {
		t.Fatal(e)
	}
	x, e := tr.Open(ctx, "")
	if e != nil || x.ID != rev.ID {
		t.Fatal(x, e)
	}
	bad := file + ".bad"
	if run("-backup-metadata", "/absent", "-file", bad) == nil {
		t.Fatal("backed up absent root")
	}
	if _, e = os.Stat(bad); !os.IsNotExist(e) {
		t.Fatal("partial backup left behind")
	}
}

func TestReplayLatestCommand(t *testing.T) {
	ctx := t.Context()
	var z bytes.Buffer
	if err := zip.NewWriter(&z).Close(); err != nil {
		t.Fatal(err)
	}
	sum := api.Hash(z.Bytes())
	db := store.NewSimStore(4)
	s := server.Server{DB: db, Prefix: "old", SourceDB: db, SourceZIPs: map[string]map[string]string{"/demo": {sum: "legacy.zip"}}}
	if err := store.Save(ctx, db, "legacy.zip", z.Bytes(), ""); err != nil {
		t.Fatal(err)
	}
	src := s.Tree("/demo")
	src.Recoverable = true
	first, err := src.LinkZIP(ctx, "0", sum)
	if err != nil {
		t.Fatal(err)
	}
	src.Recoverable = false
	link, err := src.LinkZIP(ctx, first.ID, sum)
	if err != nil {
		t.Fatal(err)
	}
	tip, err := src.Publish(ctx, link.ID, "mkdir", api.RevisionRequest{Operations: []api.RevisionOperation{{Op: "mkdir", Path: "/dir"}}})
	if err != nil {
		t.Fatal(err)
	}
	s.Prefix = "new"
	dst := s.Tree("/demo")
	for _, id := range []string{first.ID, link.ID, tip.ID} {
		key := "uploads/" + id + "/0"
		raw, _, err := store.Read(ctx, db, src.Key(key))
		if err != nil {
			t.Fatal(err)
		}
		if err = store.Save(ctx, db, dst.Key(key), raw, ""); err != nil {
			t.Fatal(err)
		}
	}
	var m maintenance
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	m.register(fs)
	if err := fs.Parse([]string{"-replay", "/demo", "-revision", tip.ID, "-base", "latest"}); err != nil {
		t.Fatal(err)
	}
	if err := m.validate(fs.NArg()); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := m.run(ctx, s, nil, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "2 revisions from "+link.ID+" through "+tip.ID) {
		t.Fatal(out.String())
	}
}
