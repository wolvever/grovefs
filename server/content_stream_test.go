package server

import (
	"bytes"
	"fmt"
	"github.com/wolvever/packfs/sdk"
	"os"
	"path/filepath"
	"testing"
)

func TestContentSpillAndReuse(t *testing.T) {
	ctx := t.Context()
	tr, c, db, _ := measuredClient(t)
	rev := "0"
	for _, n := range []int{0, 4096, 65536, 65537, 200000} {
		data := bytes.Repeat([]byte("s"), n)
		db.payload.Store(0)
		for range 2 {
			next, err := tr.WriteV2(ctx, "/file", rev, packfs.Token(), false, bytes.NewReader(data))
			must(t, err)
			if next.ID == rev || next.Parent != rev {
				t.Fatal(next)
			}
			rev = next.ID
		}
		if db.payload.Load() != int64(n) {
			t.Fatal(n, db.payload.Load())
		}
		var got bytes.Buffer
		must(t, c.Download(ctx, "/file", rev, false, &got))
		if !bytes.Equal(data, got.Bytes()) {
			t.Fatal(n)
		}
	}
	db.reads.Store(0)
	hist, e := c.History(ctx)
	must(t, e)
	if db.reads.Load() != 1 || len(hist) != 10 {
		t.Fatal(db.reads.Load(), len(hist))
	}
}
func TestMixedCheckout(t *testing.T) {
	ctx := t.Context()
	_, c, _, _ := measuredClient(t)
	files := map[string][]byte{"a": []byte("packed")}
	for i := range 130 {
		files[fmt.Sprint("p", i)] = []byte("packed")
	}
	rev, e := c.Seed(ctx, files)
	must(t, e)
	direct := []byte("direct")
	rev, e = c.WriteContent(ctx, "/b", rev.ID, packfs.Token(), false, bytes.NewReader(direct), int64(len(direct)))
	must(t, e)
	_, e = c.Publish(ctx, rev.ID, packfs.Token(), packfs.RevisionRequest{Operations: []packfs.RevisionOperation{{Op: "create", Path: "/empty"}}})
	must(t, e)
	dst := t.TempDir()
	_, e = c.Sync(ctx, dst, "/", packfs.Options{Pull: true, Workers: 3})
	must(t, e)
	files["b"] = direct
	files["empty"] = nil
	for name, want := range files {
		data, e := os.ReadFile(filepath.Join(dst, name))
		must(t, e)
		if !bytes.Equal(data, want) {
			t.Fatal(name)
		}
	}
}
