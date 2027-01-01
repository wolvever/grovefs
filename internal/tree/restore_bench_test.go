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
	benchScaledRestore(b, 1024)
}

func BenchmarkRootRestoreScale(b *testing.B) {
	for _, n := range []int{10240, 102400} {
		b.Run(fmt.Sprint(n), func(b *testing.B) { benchScaledRestore(b, n) })
	}
}

func benchScaledRestore(b *testing.B, total int) {
	check := func(err error) {
		if err != nil {
			b.Fatal(err)
		}
	}
	ctx := b.Context()
	db := &recoveryMeter{SimStore: store.NewSimStore(19)}
	tr := Tree{DB: db, Root: "app", Keep: 2, GroupPages: true, Cache: NewCache(8 << 20)}
	var prev api.Revision
	prev.ID = "0"
	var err error
	for offset := 0; offset < total; offset += 1024 {
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		for i := range 1024 {
			w, e := z.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("file%06d", offset+i)})
			check(e)
			_, e = w.Write([]byte("old"))
			check(e)
		}
		check(z.Close())
		prev, err = tr.MergeZIP(ctx, "/", prev.ID, ID(), &buf, api.Hash(buf.Bytes()))
		check(err)
	}
	check(tr.CheckContent(ctx))
	tip, err := tr.WriteContent(ctx, "/file000001", prev.ID, "edit", false, strings.NewReader("new"))
	check(err)
	check(tr.CheckContent(ctx))
	snap, e := tr.Open(ctx, tip.ID)
	check(e)
	if snap.Counts == nil || snap.Counts.Files != total {
		b.Fatal("incomplete fixture")
	}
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
