package tree

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// A single-file ZIP can consist mostly of its replay receipt. Rewriting
// each of those archives separately would leave the same number of GETs.
func TestCompactTinyReplayBatch(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(12)
	tr, tip := replayFixture(t, db)
	const count = 12
	for i := range count {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		w, err := z.Create(fmt.Sprint(i))
		ok(t, err)
		_, err = w.Write(bytes.Repeat([]byte{byte(i)}, 1024))
		ok(t, err)
		ok(t, z.Close())
		rev, err := tr.MergeZIP(ctx, "/notes", tip, fmt.Sprint(i), bytes.NewReader(b.Bytes()), api.Hash(b.Bytes()))
		ok(t, err)
		tip = rev.ID
	}
	read := func(id string) int64 {
		x, err := tr.Open(ctx, id)
		ok(t, err)
		write, _, err := x.PrepareDirectory("/notes", false)
		ok(t, err)
		gets := db.Gets
		ok(t, write(io.Discard))
		return db.Gets - gets
	}
	before := db.Puts
	out, err := tr.Compact(ctx, api.PackLimit)
	ok(t, err)
	puts := db.Puts - before
	old, latest := read(tip), read(out.Revision)
	t.Logf("inputs=%d puts=%d reads=%d->%d", out.Repacked, puts, old, latest)
	if out.Repacked != count || old != count || latest != 1 || puts != 5 {
		t.Fatal("expected one output pack, page, view, receipt and head")
	}
	ok(t, tr.CheckContent(ctx))
	dst, _ := replayTarget(t, tr)
	ok(t, dst.Rebuild(ctx, out.Revision, ""))
	ok(t, dst.CheckContent(ctx))
	x, err := dst.Open(ctx, out.Revision)
	ok(t, err)
	for i := range count {
		verifyDiskFile(t, x, fmt.Sprintf("/notes/%d", i), bytes.Repeat([]byte{byte(i)}, 1024))
	}
}

func TestReplayPackBudget(t *testing.T) {
	groups := map[string]*packed{"large": {size: 149 << 10, live: 1024}}
	for i := range 4 {
		groups[fmt.Sprint(i)] = &packed{size: 600, live: 100}
	}
	// One small rewrite still fits after the large pack, a pair does not.
	if batchReplayPacks(groups, 150<<10) || !batchReplayPacks(groups, (149<<10)+2400) {
		t.Fatal("batching ignored the other sparse pack")
	}
}

// Copies can share the same stored member. A small input must not be
// expanded into one copy of its payload for each destination.
func TestCompactSharedMember(t *testing.T) {
	ctx := t.Context()
	tr, tip := replayFixture(t, store.NewSimStore(15))
	body := bytes.Repeat([]byte("u"), 1024)
	raw := storedSource(t, string(body))
	seed, err := tr.MergeZIP(ctx, "/", tip, "seed", bytes.NewReader(raw), api.Hash(raw))
	ok(t, err)
	x, err := tr.Open(ctx, seed.ID)
	ok(t, err)
	for i := range 8 {
		ok(t, x.Copy(api.Operation{Path: "/main", To: fmt.Sprintf("/alias%d", i)}, false))
	}
	copied, err := x.Commit("copy", "hash")
	ok(t, err)
	tip = copied.ID
	for i := range 4 {
		data := storedSource(t, "tiny")
		rev, err := tr.MergeZIP(ctx, fmt.Sprintf("/dir%d", i), tip, "", bytes.NewReader(data), api.Hash(data))
		ok(t, err)
		tip = rev.ID
	}
	out, err := tr.Compact(ctx, api.PackLimit)
	ok(t, err)
	latest, err := tr.Open(ctx, out.Revision)
	ok(t, err)
	if out.Repacked != 4 || verifyDiskFile(t, latest, "/alias7", body) != partKey(seed.ID, 0) {
		t.Fatal("expanded shared member", out)
	}
	ok(t, tr.CheckContent(ctx))
}
