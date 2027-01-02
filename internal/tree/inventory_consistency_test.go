package tree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

// Keep the listing and the reads independent. Simulate a repeated key
// with a conflicting size on a later page, or one entry with no size.
type inventoryFault struct {
	store.Store
	key       string
	duplicate bool
	unknown   bool
	failClose bool
	probes    int
	off, n    int64
}

func (s *inventoryFault) WalkSizes(ctx context.Context, prefix string, visit func(string, time.Time, int64) error) error {
	return s.Store.(store.SizedWalker).WalkSizes(ctx, prefix, func(k string, stamp time.Time, n int64) error {
		if k == s.key {
			if s.duplicate {
				if err := visit(k, stamp, n); err != nil {
					return err
				}
				n--
			}
			if s.unknown {
				n = -1
			}
		}
		return visit(k, stamp, n)
	})
}

func (s *inventoryFault) Get(ctx context.Context, k string, off, n int64) (io.ReadCloser, string, error) {
	if k == s.key {
		s.probes++
		s.off, s.n = off, n
		if s.failClose {
			return closeFaultStore{s.Store, k}.Get(ctx, k, off, n)
		}
	}
	return s.Store.Get(ctx, k, off, n)
}

func TestInventoryConsistency(t *testing.T) {
	testInventoryConsistency(t, store.Disk(t.TempDir()))
}

func TestMinIOInventoryConsistency(t *testing.T) {
	testInventoryConsistency(t, localMinIO(t))
}

func testInventoryConsistency(t *testing.T, db store.Store) {
	ctx := t.Context()
	tr := Tree{Root: "inventory", DB: db}
	first, err := tr.WriteContent(ctx, "/main", "0", "seed", false, strings.NewReader("live"))
	ok(t, err)
	x, err := tr.Open(ctx, first.ID)
	ok(t, err)
	key := tr.Key(verifyDiskFile(t, x, "/main", []byte("live")))
	var backup bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &backup))
	fault := &inventoryFault{Store: db, key: key}
	tr.DB = fault
	ok(t, tr.Check(ctx))
	if fault.probes != 0 {
		t.Fatal("read payload despite known size")
	}
	head, view := tr.Key("head"), tr.Key("views/"+first.ID)
	before, _, err := store.Read(ctx, db, head)
	ok(t, err)
	fault.duplicate = true
	var partial bytes.Buffer
	if err := tr.BackupMetadata(ctx, &partial); !IsMetadataError(err) || partial.Len() != 0 {
		t.Error("backed up contradictory inventory", err)
	}
	if _, err := tr.Collect(ctx, time.Now()); !IsMetadataError(err) {
		t.Error("collected with contradictory inventory", err)
	}
	after, _, err := store.Read(ctx, db, head)
	ok(t, err)
	if !bytes.Equal(before, after) {
		t.Error("changed head after inconsistent listing")
	}
	ok(t, db.Delete(ctx, head))
	ok(t, db.Delete(ctx, view))
	restore := func() error {
		return tr.RestoreMetadata(ctx, bytes.NewReader(backup.Bytes()), int64(backup.Len()))
	}
	reject := func(reason string) {
		t.Helper()
		if err := restore(); err == nil {
			t.Fatal("restored with", reason)
		}
		for _, k := range []string{view, head} {
			if _, _, err := store.Read(ctx, db, k); !errors.Is(err, store.Missing) {
				t.Fatal("partial restore", k, err)
			}
		}
	}
	reject("duplicate payload")
	fault.duplicate, fault.unknown = false, true
	replace := func(data string) {
		t.Helper()
		ok(t, db.Delete(ctx, key))
		ok(t, store.Save(ctx, db, key, []byte(data), ""))
	}
	replace("liv")
	reject("short payload")
	replace("live!")
	reject("extended payload")
	replace("live")
	fault.failClose = true
	if err := restore(); !errors.Is(err, store.ErrSimInjected) {
		t.Fatal("lost tail close error", err)
	}
	fault.failClose = false
	ok(t, restore())
	fault.probes = 0
	ok(t, tr.Check(ctx))
	if fault.probes != 1 || fault.off != 3 || fault.n != -1 {
		t.Fatal("expected one open tail probe", fault.probes, fault.off, fault.n)
	}
	ok(t, tr.CheckContent(ctx))

	// A referenced subrange can end before the actual end of a pack.
	fault.probes = 0
	tx := Tx{Tree: &tr, ctx: ctx}
	ok(t, tx.inventory(retainedObjects{strings.TrimPrefix(key, tr.Key("")): {n: 2}}, nil))
	if fault.probes != 1 || fault.off != 1 || fault.n != 1 {
		t.Fatal("expected one bounded probe", fault.probes, fault.off, fault.n)
	}
}
