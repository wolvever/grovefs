package tree

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"math/rand"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestReplayRotatingDonors(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(41)
	tr, tip := replayFixture(t, db)
	writers := [2]Tree{tr, tr}
	for i := range writers {
		writers[i].Cache = NewCache(1 << 20)
	}
	// Each writer sees a stored script, a deflated member and stored noise.
	// Its only donors are its own two verified edits.
	names := []string{"a.sh", "b.sh", "c", "d", "e", "f"}
	rng := rand.New(rand.NewSource(42))
	var inputs [][]byte
	var ids []string
	for i, name := range names {
		body := bytes.Repeat([]byte{name[0]}, 1024)
		h := zip.FileHeader{Name: name}
		switch i / 2 {
		case 0:
			h.SetMode(0755)
		case 1:
			h.Method = zip.Deflate
		case 2:
			_, err := rng.Read(body)
			ok(t, err)
		}
		inputs = append(inputs, body)
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		w, err := z.CreateHeader(&h)
		ok(t, err)
		_, err = w.Write(body)
		ok(t, err)
		ok(t, z.Close())
		merge := func(node Tree) (api.Revision, error) {
			return node.MergeZIP(ctx, "/edits", tip, name, bytes.NewReader(buf.Bytes()), api.Hash(buf.Bytes()))
		}
		node := writers[i%2]
		if i == 4 {
			// Change the head generation after the combined pack is durable.
			stale := node
			stale.DB = &beforeHead{db, func() {
				_, err := tr.Collect(ctx, db.Now())
				ok(t, err)
			}}
			if _, err := merge(stale); !errors.Is(err, Conflict) {
				t.Fatal("expected a stale head", err)
			}
		}
		rev, err := merge(node)
		ok(t, err)
		if rev.Parent != tip {
			t.Fatal("unexpected parent")
		}
		ids = append(ids, rev.ID)
		tip = rev.ID
	}

	for _, age := range []time.Duration{3 * time.Hour, 25 * time.Hour} {
		_, err := tr.Collect(ctx, db.Advance(age))
		ok(t, err)
	}
	if db.ObjectCount(tr.Key("uploads/")) != len(ids)+1 {
		t.Fatal("wrong retained pack count after failed publication")
	}
	dst, _ := replayTarget(t, tr)
	ok(t, dst.Rebuild(ctx, tip, ""))
	for _, root := range []Tree{tr, dst} {
		x, err := root.Open(ctx, tip)
		ok(t, err)
		write, _, err := x.PrepareDirectory("/edits", false)
		ok(t, err)
		storage := root.DB.(*store.SimStore)
		gets := storage.Gets
		ok(t, write(io.Discard))
		if storage.Gets-gets != 2 {
			t.Fatal("expected one cold pack read per writer", storage.Gets-gets)
		}
		for i, name := range names {
			p := "/edits/" + name
			old, err := root.Open(ctx, ids[i])
			ok(t, err)
			if i < 2 {
				v, err := old.Lookup(p)
				ok(t, err)
				if v.Data[0].Method != zip.Deflate || v.Data[0].Length >= 128 {
					t.Fatal("cold edit stored uncompressed", p)
				}
			}
			if verifyDiskFile(t, old, p, inputs[i]) != partKey(ids[i], 0) {
				t.Fatal("historical range moved", p)
			}
			if verifyDiskFile(t, x, p, inputs[i]) != partKey(ids[4+i%2], 0) {
				t.Fatal("wrong donor group", p)
			}
			v, err := x.Lookup(p)
			ok(t, err)
			s := v.Data[0]
			if v.Digest != api.Hash(inputs[i]) || v.Executable != (i < 2) {
				t.Fatal("changed digest or mode", p)
			}
			if i < 4 && (s.Method != zip.Deflate || s.Length >= 128) {
				t.Fatal("expected compact deflated text", p, s.Length)
			}
			if i >= 4 && (s.Method != zip.Store || s.Length != 1024) {
				t.Fatal("expanded incompressible data", p, s.Length)
			}
		}
		ok(t, root.CheckContent(ctx))
	}
}
