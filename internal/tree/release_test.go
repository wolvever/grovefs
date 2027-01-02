package tree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestReleaseLegacy(t *testing.T) {
	ctx := t.Context()
	a, db, src := mappedTree(t, false)
	b := a
	b.Root = "packfs/v1/" + api.Hash([]byte("/other"))
	one, err := a.WriteContent(ctx, "/file", "0", "one", false, strings.NewReader("first"))
	ok(t, err)
	two, err := b.WriteContent(ctx, "/file", "0", "two", false, strings.NewReader("second"))
	ok(t, err)
	// As in the earlier implementation, leave just a complete external ZIP.
	tx, err := a.Open(ctx, one.ID)
	ok(t, err)
	var zip bytes.Buffer
	ok(t, tx.WriteSnapshot(&zip))
	key, err := a.Snapshot.key("legacy")
	ok(t, err)
	ok(t, store.CreateSnapshot(ctx, src, key, zip.Bytes()))
	if _, err := a.VerifySnapshot(ctx, one.ID, "legacy"); !errors.Is(err, Missing) {
		t.Fatal("accepted an unclaimed business version", err)
	}
	if _, err := b.ExportSnapshot(ctx, two.ID, "legacy"); !errors.Is(err, Conflict) || db.ObjectCount("packfs/v1/releases/") != 0 {
		t.Fatal("reserved another root's existing ZIP", err)
	}
	r, err := a.ExportSnapshot(ctx, one.ID, "legacy")
	ok(t, err)
	ok(t, src.Delete(ctx, key))
	same, err := b.WriteContent(ctx, "/file", two.ID, "same", false, strings.NewReader("first"))
	ok(t, err)
	if _, err := b.ExportSnapshot(ctx, same.ID, "legacy"); !errors.Is(err, Conflict) || src.ObjectCount(key) != 0 {
		t.Fatal("identical content cannot transfer ownership", err)
	}
	again, err := a.ExportSnapshot(ctx, one.ID, "legacy")
	ok(t, err)
	if r != again {
		t.Fatal("changed legacy receipt")
	}
}

func TestReleaseFaults(t *testing.T) {
	ctx := t.Context()
	tr, db, src := mappedTree(t, false)
	r, err := tr.WriteContent(ctx, "/f", "0", "one", false, strings.NewReader("ok"))
	ok(t, err)
	key, err := tr.Snapshot.key("r1")
	ok(t, err)
	const prefix = "packfs/v1/releases/"
	name := prefix + api.Hash([]byte(tr.Snapshot.namespace+"\x00"+key))
	publish := func() error { _, err := tr.ExportSnapshot(ctx, r.ID, "r1"); return err }
	verify := func() error { _, err := tr.VerifySnapshot(ctx, r.ID, "r1"); return err }
	src.FailGetRate = 1
	if publish() == nil || db.ObjectCount(prefix) != 0 {
		t.Fatal("treated a failed GET as absence")
	}
	src.FailGetRate = 0
	db.FailPutRate = 1
	if publish() == nil || src.Puts != 0 {
		t.Fatal("published without a claim")
	}
	db.FailPutRate = 0
	db.DropAfterPutRate = 1
	src.FailPutRate = 1
	if publish() == nil || db.LostReplies != 1 || verify() == nil {
		t.Fatal("reservation alone confirmed a release")
	}
	db.DropAfterPutRate = 0
	src.FailPutRate = 0
	src.DropAfterPutRate = 1
	ok(t, publish())
	if src.LostReplies != 1 {
		t.Fatal("expected lost ZIP reply")
	}
	src.DropAfterPutRate = 0
	ok(t, verify())
	raw, tag, err := store.Read(ctx, db, name)
	ok(t, err)
	ok(t, store.Save(ctx, db, name, append(raw, 'x'), tag))
	puts := db.Puts + src.Puts
	if verify() == nil || publish() == nil || db.Puts+src.Puts != puts {
		t.Fatal("accepted or rewrote damaged claim")
	}
	db.DeleteKeyRaw(name)
	if verify() == nil {
		t.Fatal("inferred ownership from ZIP")
	}
	db.DeleteKeyRaw(tr.Key("head"))
	if verify() == nil || publish() == nil || db.Puts+src.Puts != puts || src.ObjectCount(key) != 1 {
		t.Fatal("accepted missing metadata or modified an external ZIP")
	}
}

type releaseRead struct {
	store.Store
	onOpen func()
}

func (s releaseRead) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	r, tag, err := s.Store.Get(ctx, key, off, n)
	if err != nil {
		return nil, tag, err
	}
	if s.onOpen == nil {
		return failedViewBody{r}, tag, nil
	}
	s.onOpen()
	return r, tag, nil
}

func TestReleaseConcurrentCheck(t *testing.T) {
	ctx := t.Context()
	tr, _, src := mappedTree(t, true)
	before := tr
	before.Snapshot = nil
	r, err := before.WriteContent(ctx, "/f", "0", "seed", false, strings.NewReader("old"))
	ok(t, err)
	if _, err = tr.ExportSnapshot(ctx, r.ID, ""); !errors.Is(err, Conflict) || src.Puts != 0 {
		t.Fatal("unconfirmed automatic policy", err)
	}
	a, err := tr.WriteContent(ctx, "/f", r.ID, "one", false, strings.NewReader("current"))
	ok(t, err)
	peer := tr
	peer.SourceDB = releaseRead{src, nil}
	if _, err = peer.VerifySnapshot(ctx, a.ID, ""); !errors.Is(err, store.ErrSimInjected) {
		t.Fatal("lost close error", err)
	}
	peer.SourceDB = releaseRead{src, func() {
		_, err := tr.WriteContent(ctx, "/f", a.ID, "two", false, strings.NewReader("advanced"))
		ok(t, err)
	}}
	if _, err = peer.VerifySnapshot(ctx, a.ID, ""); !errors.Is(err, Conflict) {
		t.Fatal("ignored changed head", err)
	}
	_, err = tr.VerifySnapshot(ctx, a.ID, "")
	ok(t, err)
}

func TestReleaseSymlink(t *testing.T) {
	ctx := t.Context()
	for _, dir := range []bool{false, true} {
		tr, _, _ := mappedTree(t, false)
		root := t.TempDir()
		tr.SourceDB = store.Disk(root)
		r, err := tr.WriteContent(ctx, "/f", "0", "one", false, strings.NewReader("ok"))
		ok(t, err)
		res, err := tr.ExportSnapshot(ctx, r.ID, "release")
		ok(t, err)
		_, err = tr.VerifySnapshot(ctx, r.ID, "release")
		ok(t, err)
		path := filepath.Join(root, res.Key)
		if dir {
			path = filepath.Dir(path)
		}
		ok(t, os.Rename(path, path+".saved"))
		if err := os.Symlink(filepath.Base(path)+".saved", path); err != nil {
			if errors.Is(err, os.ErrPermission) {
				t.Skip("needs symlink support")
			}
			t.Fatal(err)
		}
		if _, err := tr.VerifySnapshot(ctx, r.ID, "release"); !errors.Is(err, store.Invalid) {
			t.Fatal("followed link", dir, err)
		}
	}
}

// Build one window per page. Overlaps must preserve visit order, and
// neither a small file nor a sparse pack justifies a large extra read.
func TestReleaseReadBounds(t *testing.T) {
	x, probe, _ := snapshotPages(t, "One")
	v, err := x.Lookup("/f00000")
	ok(t, err)
	key := v.Data[0].Key
	data, _, err := store.Read(t.Context(), probe.Store, x.Key(key))
	ok(t, err)
	for _, tc := range []struct {
		off                  []int64
		length, reads, total int64
	}{
		{[]int64{80, 64, 16, 24, 40}, 64, 2, 128 + 64},
		{[]int64{40, 112}, 64, 1, 136},
		{[]int64{40, 113}, 64, 2, 128},
		{[]int64{32, 32 + 8192 + 513}, 8192, 2, 16384},
	} {
		var windows checkedWindows
		probe.reads, probe.size = 0, 0
		i := 0
		visit := func(v Entry, raw []byte) error {
			start := tc.off[i]
			if v.Data[0].Offset != start || !bytes.Equal(data[start:start+tc.length], raw) {
				t.Fatal("wrong member range", i)
			}
			i++
			return nil
		}
		for _, off := range tc.off {
			v.Data = []Segment{{Key: key, Offset: off, Length: tc.length}}
			ok(t, windows.add(x, []Entry{v}, visit))
		}
		ok(t, windows.flush(x, visit))
		if probe.reads != tc.reads || probe.size != tc.total || i != len(tc.off) {
			t.Fatal("unexpected range amplification", tc, probe.reads, probe.size, i)
		}
	}
}
