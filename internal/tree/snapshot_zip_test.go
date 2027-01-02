package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestWriteSnapshot(t *testing.T) {
	ctx := t.Context()
	db, src := store.NewSimStore(46), store.NewSimStore(47)
	tr := Tree{DB: db, Root: "test", GroupPages: true, Keep: 4, SourceDB: src}
	var data bytes.Buffer
	z := zip.NewWriter(&data)
	type member struct {
		mode fs.FileMode
		data string
	}
	want := make(map[string]member)
	add := func(name string, mode fs.FileMode, body string, method uint16) {
		h := zip.FileHeader{Name: name, Method: method}
		h.SetMode(mode)
		w, err := z.CreateHeader(&h)
		ok(t, err)
		_, err = io.WriteString(w, body)
		ok(t, err)
		want[name] = member{mode, body}
	}
	add("dir/", fs.ModeDir|0755, "", zip.Store)
	add("empty", 0644, "", zip.Store)
	add("启动.sh", 0755, "run", zip.Deflate)
	add("link", fs.ModeSymlink|0777, "启动.sh", zip.Store)
	for i := range pageSize + 1 {
		add(fmt.Sprintf("f%d", i), 0644, fmt.Sprint(i), uint16(i%2)*zip.Deflate)
	}
	ok(t, z.Close())
	key, sum := "source_code/projects/app.zip", api.Hash(data.Bytes())
	ok(t, store.Save(ctx, src, key, data.Bytes(), ""))
	tr.SourceZIPs = map[string]string{sum: key}
	first, err := tr.LinkZIP(ctx, "0", sum)
	ok(t, err)
	second, err := tr.WriteContent(ctx, "/f1", first.ID, "edit", false, strings.NewReader("new"))
	ok(t, err)
	want["f1"] = member{0644, "new"}

	var prior []byte
	for _, cache := range []*Cache{nil, NewCache(1 << 20)} {
		tr.Cache = cache
		x, err := tr.Open(ctx, second.ID)
		ok(t, err)
		if len(x.Pages) < 2 {
			t.Fatal("expected multiple metadata pages")
		}
		before := src.Gets
		var buf bytes.Buffer
		ok(t, x.WriteSnapshot(&buf))
		if src.Gets-before != 1 {
			t.Fatal("expected one read of the linked archive")
		}
		if prior != nil && !bytes.Equal(buf.Bytes(), prior) {
			t.Fatal("different snapshot bytes for the same revision")
		}
		prior = buf.Bytes()
	}
	r, err := zip.NewReader(bytes.NewReader(prior), int64(len(prior)))
	ok(t, err)
	for _, f := range r.File {
		expected, exists := want[f.Name]
		if !exists || expected.mode != f.Mode() {
			t.Fatalf("unexpected member %q %v", f.Name, f.Mode())
		}
		in, err := f.Open()
		ok(t, err)
		got, err := io.ReadAll(in)
		ok(t, err)
		ok(t, in.Close())
		if string(got) != expected.data {
			t.Fatal(f.Name)
		}
		delete(want, f.Name)
	}
	if len(want) != 0 {
		t.Fatal("incomplete snapshot")
	}

	// Import as an ordinary pack and re-export with one range per page.
	probe := &contentProbe{Store: db}
	copyTree := Tree{DB: probe, Root: "copy", Cache: NewCache(1 << 20)}
	imported, err := copyTree.WriteContent(ctx, "/", "0", "restore", true, bytes.NewReader(prior))
	ok(t, err)
	restored, err := copyTree.Open(ctx, imported.ID)
	ok(t, err)
	probe.reads = 0
	ok(t, restored.WriteSnapshot(io.Discard))
	if probe.reads != len(restored.Pages) {
		t.Fatalf("%d reads for %d pages", probe.reads, len(restored.Pages))
	}
	v, err := restored.Lookup("/f2")
	ok(t, err)
	keyCopy := copyTree.Key(v.Data[0].Key)
	pack, tag, err := store.Read(ctx, db, keyCopy)
	ok(t, err)
	pack[v.Data[0].Offset] ^= 1
	ok(t, store.Save(ctx, db, keyCopy, pack, tag))
	if err := restored.WriteSnapshot(io.Discard); err == nil || !strings.Contains(err.Error(), v.Path) {
		t.Fatalf("changed pack member: %v", err)
	}

	// A warm read must not hide a changed linked source on the next release.
	x, err := tr.Open(ctx, second.ID)
	ok(t, err)
	verifyDiskFile(t, x, "/f2", []byte("2"))
	src.DeleteKeyRaw(key)
	ok(t, store.Save(ctx, src, key, make([]byte, data.Len()), ""))
	if x.WriteSnapshot(io.Discard) == nil {
		t.Fatal("exported a changed source")
	}
}

type failedSnapshotSink struct{}

func (failedSnapshotSink) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestWriteSnapshotFailures(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(46)
	tr := Tree{DB: db, Root: "project", Cache: NewCache(1 << 20)}
	x, err := tr.Open(ctx, "")
	ok(t, err)
	var buf bytes.Buffer
	ok(t, x.WriteSnapshot(&buf))
	r, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	ok(t, err)
	if len(r.File) != 0 {
		t.Fatal("expected an empty ZIP")
	}
	if !errors.Is(x.WriteSnapshot(failedSnapshotSink{}), io.ErrClosedPipe) {
		t.Fatal("ignored ZIP close failure")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	x.ctx = canceled
	if !errors.Is(x.WriteSnapshot(io.Discard), context.Canceled) {
		t.Fatal("ignored cancellation")
	}
	rev, err := tr.WriteContent(ctx, "/file", "0", "first", false, strings.NewReader("data"))
	ok(t, err)
	x, err = tr.Open(ctx, rev.ID)
	ok(t, err)
	key := tr.Key(verifyDiskFile(t, x, "/file", []byte("data")))
	tr.DB = closeFaultStore{db, key}
	if !errors.Is(x.WriteSnapshot(io.Discard), store.ErrSimInjected) {
		t.Fatal("ignored close failure")
	}
	tr.DB = db
	for _, bad := range []string{"dat", "date", "data!"} {
		db.DeleteKeyRaw(key)
		ok(t, store.Save(ctx, db, key, []byte(bad), ""))
		if x.WriteSnapshot(io.Discard) == nil {
			t.Fatalf("accepted bad content %q", bad)
		}
	}
}
