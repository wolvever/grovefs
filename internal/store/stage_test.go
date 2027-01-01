package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDiskStage(t *testing.T) {
	ctx := t.Context()
	d := Disk(t.TempDir())
	for _, key := range []string{"root/head", "root/view"} {
		w, err := d.Stage(key, []byte("pending"))
		if err != nil {
			t.Fatal(err)
		}
		err = d.Walk(ctx, "root", func(k string, _ time.Time) error {
			if k == key || filepath.Base(k) != "head" {
				t.Errorf("pending object visible: %s", k)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if err := w.Publish(canceled, ""); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if err := Save(ctx, d, key, []byte("winner"), ""); err != nil {
			t.Fatal(err)
		}
		if err := w.Publish(ctx, ""); !errors.Is(err, Conflict) {
			t.Fatal(err)
		}
		w.Discard()
		b, err := os.ReadFile(d.name(key))
		if err != nil || string(b) != "winner" {
			t.Fatal(string(b), err)
		}
	}
	if files, err := filepath.Glob(d.name("root/.write-*")); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}

func TestStagedHeadRechecksTag(t *testing.T) {
	ctx := t.Context()
	d := Disk(t.TempDir())
	const key = "root/head"
	base := []byte("base")
	if err := Save(ctx, d, key, base, ""); err != nil {
		t.Fatal(err)
	}
	w, err := d.Stage(key, []byte("stale"))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Discard()
	if err := Save(ctx, d, key, []byte("new"), Hash(base)); err != nil {
		t.Fatal(err)
	}
	if err := w.Publish(ctx, Hash(base)); !errors.Is(err, Conflict) {
		t.Fatal(err)
	}
	b, _, err := Read(ctx, d, key)
	if err != nil || string(b) != "new" {
		t.Fatal(string(b), err)
	}
}

func TestCanceledDiskPutSkipsPayload(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	d := Disk(t.TempDir())
	src := strings.NewReader("payload")
	if err := d.Put(ctx, "root/content", src, 7, ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if src.Len() != 7 {
		t.Fatal("read canceled payload")
	}
}

func TestHeadUpdateIsolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	d := Disk(t.TempDir())
	const key = "one/head"
	first := []byte("first")
	tag := Hash(first)
	if err := Save(ctx, d, key, first, ""); err != nil {
		t.Fatal(err)
	}
	update, err := d.BeginHeadUpdate(ctx, key, tag)
	if err != nil {
		t.Fatal(err)
	}
	defer update.Close()
	// Waiting for one root must not block other roots.
	wait, stop := context.WithTimeout(ctx, 25*time.Millisecond)
	defer stop()
	if _, err = d.BeginHeadUpdate(wait, key, tag); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait: %v", err)
	}
	if err = Save(ctx, d, "two/head", first, ""); err != nil {
		t.Fatal(err)
	}
	other, err := d.Stage("two/head", []byte("wrong"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Discard()
	if err = update.Publish(ctx, other); !errors.Is(err, Invalid) {
		t.Fatalf("wrong root: %v", err)
	}
	staged, err := d.Stage(key, []byte("replacement"))
	if err != nil {
		t.Fatal(err)
	}
	defer staged.Discard()
	if err = update.Publish(wait, staged); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled: %v", err)
	}
	// Even changes outside PackFS while the lock is held invalidate the write.
	for _, remove := range []bool{false, true} {
		if remove {
			err = os.Remove(d.name(key))
		} else {
			err = os.WriteFile(d.name(key), []byte("damaged"), 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err = update.Publish(ctx, staged); !errors.Is(err, Conflict) {
			t.Fatalf("overwrote missing or damaged head: %v", err)
		}
	}
}
