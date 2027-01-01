package tree

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// Alternate two retained snapshots. Each full restore publishes one
// revision. Count metadata reads and prefix walks separately from payloads.
func BenchmarkRootRestore(b *testing.B) {
	check := func(err error) {
		if err != nil {
			b.Fatal(err)
		}
	}
	ctx := b.Context()
	db := &recoveryMeter{SimStore: store.NewSimStore(19)}
	tr := Tree{DB: db, Root: "app", Keep: 2, GroupPages: true, Cache: NewCache(8 << 20)}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for i := range 1024 {
		w, err := z.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("file%04d", i)})
		check(err)
		_, err = w.Write([]byte("old"))
		check(err)
	}
	check(z.Close())
	prev, err := tr.MergeZIP(ctx, "/", "0", "seed", &buf, api.Hash(buf.Bytes()))
	check(err)
	tip, err := tr.WriteContent(ctx, "/file0001", prev.ID, "edit", false, strings.NewReader("new"))
	check(err)
	check(tr.CheckContent(ctx))
	db.Gets, db.Puts = 0, 0
	db.read.Store(0)
	db.lists.Store(0)
	for b.Loop() {
		req := api.RevisionRequest{Operations: []api.RevisionOperation{
			{Op: "copy", Path: "/", From: &api.RevisionSource{Path: "/", Revision: prev.ID}, Overwrite: true},
		}}
		next, err := tr.Publish(ctx, tip.ID, ID(), req)
		check(err)
		if next.Parent != tip.ID {
			b.Fatal("lost restore parent")
		}
		prev, tip = tip, next
	}
	b.ReportMetric(float64(db.Gets)/float64(b.N), "GET/op")
	b.ReportMetric(float64(db.Puts)/float64(b.N), "PUT/op")
	b.ReportMetric(float64(db.read.Load())/float64(b.N), "read-B/op")
	b.ReportMetric(float64(db.lists.Load())/float64(b.N), "LIST/op")
	check(tr.CheckContent(ctx))
}
