package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/server"
)

func TestAutomaticBackup(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(1)
	s := server.Server{DB: db, Prefix: "test"}
	tr := s.Tree("/demo")
	dir := t.TempDir()
	latest, full := filepath.Join(dir, "latest.zip"), filepath.Join(dir, "full.zip")
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	backup := maintenance{backup: "/demo"}
	restore := maintenance{restore: "/demo"}
	check := maintenance{check: "/demo", verifyContent: true}
	run := func(m maintenance) error {
		_, err := m.automatic(ctx, s, dir)
		return err
	}
	head := "0"
	write := func(msg string) {
		t.Helper()
		r, err := tr.WriteContent(ctx, "/file", head, msg, false, strings.NewReader(msg))
		ok(err)
		head = r.ID
	}
	read := func(file string) []byte {
		b, err := os.ReadFile(file)
		ok(err)
		return b
	}
	write("A")
	first := head
	old, _, err := store.Read(ctx, db, tr.Key("head"))
	ok(err)
	ok(run(backup))
	base := read(latest)
	gets, puts := db.Gets, db.Puts
	ok(run(backup))
	if db.Gets != gets+1 || db.Puts != puts || !bytes.Equal(base, read(latest)) {
		t.Fatal("rewrote unchanged checkpoint or read past the head")
	}
	// Simulate a crash between the first hard link and a fresh archive.
	ok(os.Link(latest, full))
	write("B")
	ok(run(check))
	ok(run(backup))
	if !bytes.Equal(base, read(full)) {
		t.Fatal("lost the immutable base")
	}
	// A valid but empty replacement view passes structural checks. It
	// must not overwrite the only differential that still has B's files.
	second := head
	previous := read(latest)
	write("C")
	key := tr.Key("views/" + second)
	view, tag, err := store.Read(ctx, db, key)
	ok(err)
	empty := fmt.Appendf(nil, `{"formatVersion":2,"revision":"%s","pages":[]}`, second)
	ok(store.Save(ctx, db, key, empty, tag))
	ok(tr.CheckContent(ctx))
	if run(check) == nil {
		t.Fatal("accepted view changed since the checkpoint")
	}
	if run(backup) == nil || !bytes.Equal(previous, read(latest)) {
		t.Fatal("replaced a known good differential with changed metadata")
	}
	ok(db.Delete(ctx, key))
	ok(store.Save(ctx, db, key, view, ""))
	// A checkpoint can survive even if the history after it was spliced.
	liveHead, tag, err := store.Read(ctx, db, tr.Key("head"))
	ok(err)
	broken := bytes.Replace(liveHead, []byte(`"revision":"`+first+`"`), []byte(`"revision":"`+head+`"`), 1)
	if bytes.Equal(liveHead, broken) {
		t.Fatal("missing older receipt")
	}
	ok(store.Save(ctx, db, tr.Key("head"), broken, tag))
	if run(backup) == nil || !bytes.Equal(previous, read(latest)) {
		t.Fatal("ignored invalid history behind checkpoint")
	}
	ok(db.Delete(ctx, tr.Key("head")))
	ok(store.Save(ctx, db, tr.Key("head"), liveHead, ""))
	ok(run(backup))
	newest := head
	delta := read(latest)
	// A structurally valid older head can pass a regular check.
	ok(db.Delete(ctx, tr.Key("head")))
	ok(store.Save(ctx, db, tr.Key("head"), old, ""))
	ok(tr.CheckContent(ctx))
	if run(check) == nil || run(backup) == nil || !errors.Is(run(restore), store.Conflict) {
		t.Fatal("accepted rollback")
	}
	head = first
	write("fork")
	if run(check) == nil || run(backup) == nil || !bytes.Equal(delta, read(latest)) {
		t.Fatal("advanced onto another branch")
	}
	ok(db.Delete(ctx, tr.Key("head")))
	ok(db.Delete(ctx, tr.Key("views/"+newest)))
	if run(backup) == nil || run(check) == nil {
		t.Fatal("accepted missing head")
	}
	ok(run(restore))
	ok(run(restore))
	ok(run(check))
	tx, err := tr.Open(ctx, "")
	ok(err)
	if tx.ID != newest {
		t.Fatal("restored wrong head")
	}
	ok(os.Remove(full))
	if run(check) == nil || run(backup) == nil || run(restore) == nil {
		t.Fatal("accepted a differential without its base")
	}
	ok(os.WriteFile(full, base, 0600))
	ok(os.WriteFile(latest, delta[:len(delta)/2], 0600))
	if run(check) == nil || run(backup) == nil || run(restore) == nil {
		t.Fatal("accepted a damaged differential")
	}
	ok(os.Remove(latest))
	if run(backup) == nil || run(restore) == nil {
		t.Fatal("fell back to a stale full backup")
	}
}

func TestAutomaticBackupHistory(t *testing.T) {
	ctx := t.Context()
	// Keep more than 40 receipts to force the first one into a history block.
	db := store.NewSimStore(1)
	s := server.Server{DB: db, Prefix: "test", Keep: 41}
	tr := s.Tree("/demo")
	dir := t.TempDir()
	m := maintenance{backup: "/demo"}
	id := "0"
	for i := range 42 {
		r, err := tr.WriteContent(ctx, "/f", id, fmt.Sprint(i), false, strings.NewReader("data"))
		if err != nil {
			t.Fatal(err)
		}
		id = r.ID
		switch i {
		case 0:
			if _, err := m.automatic(ctx, s, dir); err != nil {
				t.Fatal(err)
			}
		case 38:
			before := db.Gets
			f, err := os.Open(filepath.Join(dir, "latest.zip"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			info, err := f.Stat()
			if err != nil {
				t.Fatal(err)
			}
			base := io.NewSectionReader(f, 0, info.Size())
			checkpoint, same, err := tr.Checkpoint(ctx, base, nil)
			if err != nil || same || db.Gets <= before+1 {
				t.Fatal("failed to find an old checkpoint in a history block", err)
			}
			checkpoint.HeadDigest += "changed"
			if err := tr.BackupMetadataAt(ctx, io.Discard, base, checkpoint); !errors.Is(err, store.Conflict) {
				t.Fatal("accepted a concurrent head change", err)
			}
		}
	}
	if _, err := m.automatic(ctx, s, dir); err == nil {
		t.Fatal("advanced after the checkpoint expired")
	}
}

func TestAutomaticBackupLocation(t *testing.T) {
	ctx := t.Context()
	s := server.Server{DB: store.Disk(t.TempDir()), Prefix: "test"}
	m := maintenance{backup: "/demo"}
	if _, err := s.Tree("/demo").WriteContent(ctx, "/f", "0", "one", false, strings.NewReader("data")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.automatic(ctx, s, string(s.DB.(store.Disk))); err == nil {
		t.Fatal("wrote a backup in the disk store")
	}
	dir := t.TempDir()
	if _, err := m.automatic(ctx, s, dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "latest.zip")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.automatic(ctx, s, dir); err == nil {
		t.Fatal("started over after losing the first full archive")
	}
}
