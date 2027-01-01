package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestParallelMemberReads(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(96)
	tr := Tree{DB: db, Root: "project", Cache: NewCache(1 << 20)}
	var patch bytes.Buffer
	z := zip.NewWriter(&patch)
	for i, method := range []uint16{zip.Store, zip.Deflate} {
		name := string("ab"[i])
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		ok(t, err)
		_, err = io.WriteString(w, name)
		ok(t, err)
	}
	ok(t, z.Close())
	rev, err := tr.MergeZIP(ctx, "/", "0", "", &patch, api.Hash(patch.Bytes()))
	ok(t, err)
	for _, mode := range []string{"writer", "full", "cold"} {
		node := tr
		if mode != "writer" {
			node.Cache = NewCache(1 << 20)
		}
		x, err := node.Open(ctx, rev.ID)
		ok(t, err)
		rows, err := x.Scan("/", "", 2)
		ok(t, err)
		if len(rows) != 2 || rows[0].Data[0].Method != zip.Store || rows[1].Data[0].Method != zip.Deflate {
			t.Fatal("expected one stored and one compressed member")
		}
		if mode == "full" {
			_, err = x.cached(rows[0].Data[0].Key, 0, -1)
			ok(t, err)
		}
		before := db.Gets
		var wg sync.WaitGroup
		for i := range 8 {
			v := rows[i%2]
			wg.Go(func() {
				var out bytes.Buffer
				err := x.File(&out, v)
				if err != nil || out.String() != v.Path[1:] {
					t.Errorf("%s file %s: %q, %v", mode, v.Path, out.Bytes(), err)
				}
			})
			wg.Go(func() {
				r, err := x.SmallReader(v)
				if err != nil {
					t.Error(err)
					return
				}
				b, err := r.ReadByte()
				if err != nil || b != v.Path[1] {
					t.Errorf("%s range %s: %d, %v", mode, v.Path, b, err)
				}
			})
		}
		wg.Wait()
		want := int64(0)
		if mode == "cold" {
			want = 2
		}
		if got := db.Gets - before; got != want {
			t.Errorf("%s got %d payload GETs, want %d", mode, got, want)
		}
		if mode == "writer" {
			bad := rows[0]
			bad.Digest = rows[1].Digest
			if _, err := x.SmallReader(bad); err == nil {
				t.Fatal("accepted wrong file digest")
			}
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			x.ctx = canceled
			if _, err := x.SmallReader(bad); !errors.Is(err, context.Canceled) {
				t.Fatal("ignored cancellation", err)
			}
		}
	}
}
