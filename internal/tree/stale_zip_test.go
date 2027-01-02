package tree

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestStaleZIPBody(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(42)
	tr := Tree{DB: db, Root: "project", Cache: NewCache(4 << 20)}
	seed, err := tr.WriteContent(ctx, "/a", "0", "seed", false, bytes.NewReader([]byte("old")))
	ok(t, err)
	raw := storedSource(t, "keep")
	merge := func(token string, body io.Reader, digest string) (api.Revision, error) {
		return tr.MergeZIP(ctx, "/", seed.ID, token, body, digest)
	}
	win, err := merge("win", bytes.NewReader(raw), api.Hash(raw))
	ok(t, err)
	x, err := tr.Open(ctx, win.ID)
	ok(t, err)
	key := verifyDiskFile(t, x, "/main", []byte("keep"))
	changed := storedSource(t, "drop")
	gets, puts := db.Gets, db.Puts
	if _, err := merge("new", bytes.NewReader(changed), api.Hash(raw)); !errors.Is(err, Bad) {
		t.Fatal("stale request ignored bad digest", err)
	}
	for _, size := range []int{10, 64 << 10, 64<<10 + 1} {
		body := io.MultiReader(bytes.NewReader(make([]byte, size)), iotest.ErrReader(io.ErrUnexpectedEOF))
		if _, err := merge("new", body, ""); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal("stale request ignored body failure", size, err)
		}
	}
	if db.Gets != gets || db.Puts != puts {
		t.Fatal("invalid body reached storage")
	}
	for _, token := range []string{"new", "win"} {
		if _, err := merge(token, bytes.NewReader(changed), ""); !errors.Is(err, Conflict) {
			t.Fatal("unexpected conflict result", err)
		}
	}
	got, err := merge("win", bytes.NewReader(raw), api.Hash(raw))
	ok(t, err)
	if got != win || db.Puts != puts || !bytes.Equal(tr.Cache.residentBytes("edit:"+tr.Key(key)), raw) {
		t.Fatal("lost retry or changed cached ZIP")
	}
}

func BenchmarkStaleZIP(b *testing.B) {
	for _, name := range []string{"Tiny", "Large", "Verified"} {
		b.Run(name, func(b *testing.B) {
			ctx := b.Context()
			db := store.NewSimStore(42)
			tr := Tree{DB: db, Root: "project", Cache: NewCache(4 << 20)}
			var buf bytes.Buffer
			z := zip.NewWriter(&buf)
			w, err := z.CreateHeader(&zip.FileHeader{Name: "a", Method: zip.Store})
			if err != nil {
				b.Fatal(err)
			}
			size := 16
			if name != "Tiny" {
				size = 60 << 10
			}
			if _, err = w.Write(make([]byte, size)); err != nil {
				b.Fatal(err)
			}
			if err = z.Close(); err != nil {
				b.Fatal(err)
			}
			digest := ""
			if name == "Verified" {
				digest = api.Hash(buf.Bytes())
			}
			if _, err = tr.MergeZIP(ctx, "/", "0", "seed", bytes.NewReader(buf.Bytes()), digest); err != nil {
				b.Fatal(err)
			}
			gets, puts := db.Gets, db.Puts
			base := ID()
			for b.Loop() {
				if _, err := tr.MergeZIP(ctx, "/", base, "late", bytes.NewReader(buf.Bytes()), digest); !errors.Is(err, Conflict) {
					b.Fatal(err)
				}
			}
			if db.Gets-gets != int64(b.N) || db.Puts != puts {
				b.Fatal("expected one head read per conflict")
			}
		})
	}
}
