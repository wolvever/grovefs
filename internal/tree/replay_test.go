package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestReplayRequestCost(t *testing.T) {
	ctx := t.Context()
	var plain [4][2]int64
	for _, on := range []bool{false, true} {
		db, src := store.NewSimStore(2), store.NewSimStore(3)
		data := storedSource(t, "initial")
		sum := api.Hash(data)
		ok(t, store.Save(ctx, src, "existing.zip", data, ""))
		tr := Tree{DB: db, Root: "test/app", SourceDB: src, SourceZIPs: map[string]string{sum: "existing.zip"}, Recoverable: on}
		var gets, puts int64
		record := func(index int, label string, extra int64) {
			g, p := db.Gets+src.Gets, db.Puts
			got := [2]int64{g - gets, p - puts}
			gets, puts = g, p
			t.Logf("recoverable=%v operation=%s gets=%d puts=%d", on, label, got[0], got[1])
			if !on {
				plain[index] = got
				return
			}
			want := plain[index]
			want[1] += extra
			if got != want {
				t.Fatal(label, got, "want", want)
			}
		}
		linked, err := tr.LinkZIP(ctx, "0", sum)
		ok(t, err)
		record(0, "link", 1)
		tr.Recoverable = false
		patch := storedSource(t, "updated")
		edit, err := tr.MergeZIP(ctx, "/", linked.ID, "patch", bytes.NewReader(patch), api.Hash(patch))
		ok(t, err)
		record(1, "edit", 0)
		x, err := tr.Open(ctx, edit.ID)
		ok(t, err)
		key := verifyDiskFile(t, x, "/main", []byte("updated"))
		if (key == partKey(edit.ID, 0)) != on || x.Head.Replay != on {
			t.Fatal("wrong variant")
		}
		record(2, "read", 0)
		_, err = tr.Publish(ctx, edit.ID, "remove", api.RevisionRequest{Operations: []api.RevisionOperation{{Op: "delete", Path: "/main"}}})
		ok(t, err)
		record(3, "delete", 1)
		if src.Puts != 1 {
			t.Fatal("modified source")
		}
		if !on {
			tr.Recoverable = true
			if _, err = tr.LinkZIP(ctx, "0", sum); !errors.Is(err, Conflict) {
				t.Fatal("converted old history", err)
			}
		}
	}
}

func TestReplayUnusualZIP(t *testing.T) {
	ctx := t.Context()
	tr, base := replayFixture(t, store.NewSimStore(11))
	raw := storedSource(t, "new")
	if _, err := tr.MergeZIP(ctx, "/", base, "\xff", bytes.NewReader(raw), ""); !errors.Is(err, Bad) {
		t.Fatal("non-UTF8 receipt", err)
	}
	for i, b := range [][]byte{append([]byte(replayMagic), raw...), append(append([]byte(nil), raw...), []byte("note")...)} {
		if i == 1 {
			b[len(raw)-2] = 4
		}
		tip, err := tr.MergeZIP(ctx, "/child", base, "", bytes.NewReader(b), api.Hash(b))
		ok(t, err)
		ok(t, tr.CheckContent(ctx))
		dst, _ := replayTarget(t, tr)
		ok(t, dst.Rebuild(ctx, tip.ID, ""))
		x, err := dst.Open(ctx, tip.ID)
		ok(t, err)
		verifyDiskFile(t, x, "/child/main", []byte("new"))
		base = tip.ID
	}
}

func TestReplayEmptySource(t *testing.T) {
	ctx := t.Context()
	tr, base := replayFixture(t, store.NewSimStore(11))
	var raw bytes.Buffer
	z := zip.NewWriter(&raw)
	ok(t, z.Close())
	sum := api.Hash(raw.Bytes())
	tr.SourceZIPs[sum] = "empty.zip"
	ok(t, store.Save(ctx, tr.SourceDB, "empty.zip", raw.Bytes(), ""))
	_, err := tr.LinkZIP(ctx, base, sum)
	ok(t, err)
	ok(t, tr.CheckContent(ctx))
	ok(t, tr.SourceDB.Delete(ctx, "empty.zip"))
	if tr.CheckContent(ctx) == nil {
		t.Fatal("missing full ZIP was not detected")
	}
}

func TestReplayGCAndConflictingWriter(t *testing.T) {
	ctx := t.Context()
	tr, base := replayFixture(t, store.NewSimStore(11))
	losing, err := tr.Open(ctx, base)
	ok(t, err)
	ok(t, losing.Remove("/main", false, false))
	tip, err := tr.Publish(ctx, base, "batch", api.RevisionRequest{Operations: []api.RevisionOperation{
		{Op: "move", Path: "/dst/main", From: &api.RevisionSource{Path: "/main"}},
		{Op: "delete", Path: "/dst", Recursive: true, ContentsOnly: true},
		{Op: "copy", Path: "/", From: &api.RevisionSource{Path: "/", Revision: base}, Overwrite: true},
	}})
	ok(t, err)
	if _, err = losing.Commit("lost", "hash"); !errors.Is(err, Conflict) {
		t.Fatal(err)
	}
	verify := func() {
		dst, db := replayTarget(t, tr)
		ok(t, dst.Rebuild(ctx, tip.ID, ""))
		x, err := dst.Open(ctx, "")
		ok(t, err)
		if len(x.Head.History) != 2 || x.ID != tip.ID || x.Head.History[0].Token != "batch" {
			t.Fatal("wrong history")
		}
		verifyDiskFile(t, x, "/main", []byte("base"))
		dst.Root = "test/" + api.Hash([]byte("other"))
		raw, _ := db.SaveHeadBytes(tr.Key(partKey(tip.ID, 0)))
		ok(t, store.Save(ctx, db, dst.Key(partKey(tip.ID, 0)), raw, ""))
		if _, err = dst.readReplay(ctx, tip.ID); !errors.Is(err, errMetadata) {
			t.Fatal("accepted another root", err)
		}
	}
	verify()
	for _, now := range []time.Time{time.Now().Add(365 * 24 * time.Hour), time.Now().Add(366*24*time.Hour + time.Minute)} {
		_, err = tr.Collect(ctx, now)
		ok(t, err)
	}
	ok(t, tr.CheckContent(ctx))
	verify()
}

func TestReplayHeadDamage(t *testing.T) {
	ctx := t.Context()
	tr, base := replayFixture(t, store.NewSimStore(28))
	for i := 0; i < 2; i++ {
		r, err := tr.WriteContent(ctx, "/file", base, "", false, bytes.NewReader([]byte{byte(i)}))
		ok(t, err)
		base = r.ID
	}
	x, err := tr.Open(ctx, "")
	ok(t, err)
	raw := encodeHead(x.Head)
	gap := x.Head
	gap.History = []Receipt{x.Head.History[0], x.Head.History[2]}
	for _, bad := range [][]byte{bytes.Replace(raw, []byte(`"formatVersion":3`), []byte(`"formatVersion":2`), 1), encodeHead(gap)} {
		_, tag, err := store.Read(ctx, tr.DB, tr.Key("head"))
		ok(t, err)
		ok(t, store.Save(ctx, tr.DB, tr.Key("head"), bad, tag))
		if tr.CheckContent(ctx) == nil {
			t.Fatal("damaged replay head accepted")
		}
		if _, err := tr.Collect(ctx, time.Now()); err == nil {
			t.Fatal("GC ran on damaged history")
		}
	}
}

// Force the ordinary link to win while the other request reads its source.
type raceLink struct {
	store.Store
	publish func()
}

func (d raceLink) Get(ctx context.Context, key string, start, n int64) (io.ReadCloser, string, error) {
	d.publish()
	return d.Store.Get(ctx, key, start, n)
}
func TestReplayLinkRace(t *testing.T) {
	ctx := t.Context()
	data := storedSource(t, "original")
	sum := api.Hash(data)
	ordinary := Tree{Root: "test/race", DB: store.NewSimStore(1), SourceDB: store.NewSimStore(2), SourceZIPs: map[string]string{sum: "base.zip"}}
	ok(t, store.Save(ctx, ordinary.SourceDB, "base.zip", data, ""))
	replay := ordinary
	replay.Recoverable = true
	replay.SourceDB = raceLink{ordinary.SourceDB, func() { _, err := ordinary.LinkZIP(ctx, "0", sum); ok(t, err) }}
	if _, err := replay.LinkZIP(ctx, "0", sum); !errors.Is(err, Conflict) {
		t.Fatal("used another mode's receipt", err)
	}
}
