package tree

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

const projectZIP = "source_code/projects/{version_id}.zip"

func mappedTree(t *testing.T, automatic bool) (Tree, *store.SimStore, *store.SimStore) {
	t.Helper()
	target, err := NewSnapshotTarget(projectZIP, "packfs/v1", "op-sourcecode", "https://op-sourcecode.cdn.bcebos.com", automatic)
	ok(t, err)
	db, src := store.NewSimStore(43), store.NewSimStore(46)
	return Tree{Root: "packfs/v1/" + api.Hash([]byte("/apps/test")), DB: db, SourceDB: src, Snapshot: target, Cache: NewCache(1 << 20), GroupPages: true}, db, src
}

func TestSnapshotPublication(t *testing.T) {
	ctx := t.Context()
	tr, db, src := mappedTree(t, true)
	write := func(base, token string) (api.Revision, error) {
		return tr.WriteContent(ctx, "/main", base, token, false, strings.NewReader(token))
	}
	// A denied external write must not publish even the first revision.
	src.FailPutRate = 1
	if _, err := write("0", "first"); !errors.Is(err, store.ErrSimInjected) {
		t.Fatal(err)
	}
	src.FailPutRate = 0
	a, err := write("0", "first")
	ok(t, err)
	key := "source_code/projects/" + a.ID + ".zip"
	before, _, err := store.Read(ctx, src, key)
	ok(t, err)
	src.FailPutRate = 1
	if _, err := write(a.ID, "second"); !errors.Is(err, store.ErrSimInjected) {
		t.Fatal(err)
	}
	x, err := tr.Open(ctx, "")
	ok(t, err)
	if x.ID != a.ID {
		t.Fatal("exposed failed edit")
	}
	src.FailPutRate = 0
	src.DropAfterPutRate = 1
	b, err := write(a.ID, "second")
	ok(t, err)
	if src.LostReplies != 1 {
		t.Fatal("missing injected loss")
	}
	puts, external := db.Puts, src.Puts
	retry, err := write(a.ID, "second")
	ok(t, err)
	if retry.ID != b.ID || db.Puts != puts || src.Puts != external {
		t.Fatal("duplicate writes after a lost response")
	}
	src.DropAfterPutRate = 0
	ok(t, src.Delete(ctx, key))
	if _, err := tr.ExportSnapshot(ctx, b.ID, a.ID); err == nil {
		t.Fatal("reused another revision's missing URL")
	}
	receipt, err := tr.ExportSnapshot(ctx, a.ID, "")
	ok(t, err)
	if receipt.Key != key || receipt.SHA256 != api.Hash(before) {
		t.Fatal("different historical export")
	}
	after, _, err := store.Read(ctx, src, key)
	ok(t, err)
	if !bytes.Equal(before, after) {
		t.Fatal("changed bytes")
	}
	ok(t, db.Delete(ctx, tr.Key("views/"+a.ID)))
	if _, err := tr.ExportSnapshot(ctx, a.ID, "v7"); err == nil {
		t.Fatal("hot cache masked a lost view")
	}
}

func TestSnapshotPolicy(t *testing.T) {
	ctx := t.Context()
	tr, db, _ := mappedTree(t, true)
	old := tr
	old.Snapshot = nil
	first, err := old.WriteContent(ctx, "/main", "0", "v1", false, strings.NewReader("one"))
	ok(t, err)
	second, err := tr.WriteContent(ctx, "/main", first.ID, "v4", false, strings.NewReader("two"))
	ok(t, err)
	x, err := tr.Open(ctx, second.ID)
	ok(t, err)
	if x.Head.SnapshotPolicy == "" {
		t.Fatal("automatic policy not pinned")
	}
	raw := encodeHead(x.Head)
	if _, err := decodeHead(raw); !IsMetadataError(err) {
		t.Fatal("accepted checksum-free snapshot policy")
	}
	for _, bad := range [][]byte{
		bytes.Replace(raw, []byte(x.Head.SnapshotPolicy), []byte(""), 1),
		bytes.Replace(raw, []byte(`"formatVersion":4`), []byte(`"formatVersion":1`), 1),
		bytes.Replace(raw, []byte(`"formatVersion":4`), []byte(`"formatVersion":5`), 1),
	} {
		if _, err := decodeHead(checkedRecord("head", bad)); !IsMetadataError(err) {
			t.Fatal("invalid head", err)
		}
	}
	wrong, err := NewSnapshotTarget(projectZIP, "packfs/v1", "other", "", true)
	ok(t, err)
	hybrid, _, _ := mappedTree(t, false)
	puts := db.Puts
	for _, s := range []*SnapshotTarget{nil, wrong, hybrid.Snapshot} {
		peer := tr
		peer.Snapshot = s
		_, read := peer.Open(ctx, first.ID)
		_, write := peer.WriteContent(ctx, "/main", second.ID, "stale", false, strings.NewReader("stale"))
		_, gc := peer.Collect(ctx, time.Now())
		for _, e := range []error{read, write, gc, peer.Check(ctx), peer.BackupMetadata(ctx, io.Discard)} {
			if !IsMetadataError(e) {
				t.Fatal("accepted stale configuration", e)
			}
		}
	}
	if db.Puts != puts {
		t.Fatal("stale node wrote objects")
	}
	var backup bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &backup))
	ok(t, db.Delete(ctx, tr.Key("head")))
	restore := func(tr Tree) error {
		return tr.RestoreMetadata(ctx, bytes.NewReader(backup.Bytes()), int64(backup.Len()))
	}
	if restore(old) == nil {
		t.Fatal("restored with missing configuration")
	}
	ok(t, restore(tr))
	ok(t, tr.CheckContent(ctx))
}

func TestSnapshotReplay(t *testing.T) {
	ctx := t.Context()
	tr, _, src := mappedTree(t, true)
	raw := storedSource(t, "base")
	sum := api.Hash(raw)
	tr.Recoverable = true
	tr.SourceZIPs = map[string]string{sum: "source_code/projects/original.zip"}
	ok(t, store.Save(ctx, src, tr.SourceZIPs[sum], raw, ""))
	a, err := tr.LinkZIP(ctx, "0", sum)
	ok(t, err)
	tr.Recoverable = false
	b, err := tr.WriteContent(ctx, "/new", a.ID, "add", false, strings.NewReader("edit"))
	ok(t, err)
	puts := src.Puts
	dst, db := replayTarget(t, tr)
	wrong, err := NewSnapshotTarget(projectZIP, "packfs/v1", "other", "", true)
	ok(t, err)
	for _, s := range []*SnapshotTarget{nil, wrong} {
		peer := dst
		peer.Snapshot = s
		if peer.Rebuild(ctx, b.ID, "") == nil {
			t.Fatal("lost snapshot policy")
		}
		if _, _, err := store.Read(ctx, db, dst.Key("head")); !errors.Is(err, Missing) {
			t.Fatal("published invalid rebuild", err)
		}
	}
	ok(t, dst.Rebuild(ctx, b.ID, ""))
	ok(t, dst.CheckContent(ctx))
	if src.Puts != puts {
		t.Fatal("recovery wrote to source bucket")
	}
	x, err := dst.Open(ctx, b.ID)
	ok(t, err)
	verifyDiskFile(t, x, "/main", []byte("base"))
	verifyDiskFile(t, x, "/new", []byte("edit"))
	_, err = dst.WriteContent(ctx, "/main", b.ID, "after", false, strings.NewReader("after"))
	ok(t, err)
	if src.Puts != puts+1 {
		t.Fatal("lost automatic export")
	}
}

func TestSnapshotEditCost(t *testing.T) {
	ctx := t.Context()
	type cost struct{ gets, puts, externalGets, externalPuts int64 }
	var linked cost
	for _, mode := range []string{"linked", "hybrid", "snapshot"} {
		tr, db, src := mappedTree(t, mode == "snapshot")
		if mode == "linked" {
			tr.Snapshot = nil
		}
		raw := storedSource(t, "base")
		sum := api.Hash(raw)
		tr.SourceZIPs = map[string]string{sum: "source_code/projects/original.zip"}
		ok(t, store.Save(ctx, src, tr.SourceZIPs[sum], raw, ""))
		a, err := tr.LinkZIP(ctx, "0", sum)
		ok(t, err)
		d := cost{db.Gets, db.Puts, src.Gets, src.Puts}
		tr.Cache = nil
		b, err := tr.WriteContent(ctx, "/new", a.ID, "add", false, strings.NewReader("edit"))
		ok(t, err)
		delta := cost{db.Gets - d.gets, db.Puts - d.puts, src.Gets - d.externalGets, src.Puts - d.externalPuts}
		t.Logf("%s %+v", mode, delta)
		switch mode {
		case "linked":
			linked = delta
		case "hybrid":
			if delta != linked || src.Puts != 1 {
				t.Fatal("extra storage traffic")
			}
			r, err := tr.ExportSnapshot(ctx, b.ID, "v7")
			ok(t, err)
			again, err := tr.ExportSnapshot(ctx, b.ID, "v7")
			ok(t, err)
			if r != again {
				t.Fatal("unstable retry")
			}
			if _, err := tr.ExportSnapshot(ctx, a.ID, "v7"); !errors.Is(err, Conflict) {
				t.Fatal("overwrote business version", err)
			}
		case "snapshot":
			if delta.externalPuts != 1 || delta.externalGets == 0 {
				t.Fatal("missing full export")
			}
		}
	}
}
