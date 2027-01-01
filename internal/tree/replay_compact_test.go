package tree

import (
	"archive/zip"
	"bytes"
	"io"
	"io/fs"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestReplayCompactEdit(t *testing.T) {
	for _, mode := range []string{"nested", "mixed", "unchanged", "comment", "restart", "moved", "oversize"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			db := store.NewSimStore(9)
			tr, parent := replayFixture(t, db)
			tr.Cache = NewCache(4 << 20)
			merge := func(base, dir string, data []byte) string {
				r, err := tr.MergeZIP(ctx, dir, base, "patch-"+base, bytes.NewReader(data), api.Hash(data))
				ok(t, err)
				if r.Parent != base {
					t.Fatal("unexpected parent")
				}
				return r.ID
			}
			one, two := "version one", "version two"
			if mode == "oversize" {
				// Repetitive text could fit after compression.
				var noise [960]byte
				rng := rand.NewChaCha8([32]byte{7})
				_, err := rng.Read(noise[:])
				ok(t, err)
				one, two = string(noise[:480]), string(noise[480:])
			}
			a := merge(parent, "/", storedSource(t, one))
			b := merge(a, "/second", storedSource(t, two))
			older, err := tr.Open(ctx, b)
			ok(t, err)
			oldKey := verifyDiskFile(t, older, "/main", []byte(one))
			first := "/main"
			if mode == "moved" {
				first = "/renamed"
				r, err := tr.Publish(ctx, b, "rename", api.RevisionRequest{Operations: []api.RevisionOperation{
					{Op: "move", Path: first, From: &api.RevisionSource{Path: "/main"}},
				}})
				ok(t, err)
				b = r.ID
			}
			var buf bytes.Buffer
			z := zip.NewWriter(&buf)
			header := zip.FileHeader{Name: "新.txt", Method: zip.Deflate}
			header.SetMode(0755)
			w, err := z.CreateHeader(&header)
			ok(t, err)
			_, err = io.WriteString(w, "third")
			ok(t, err)
			dir := "/nested"
			switch mode {
			case "unchanged":
				dir = "/second"
				w, err = z.Create("main")
				ok(t, err)
				_, err = io.WriteString(w, two)
				ok(t, err)
			case "mixed":
				for _, name := range []string{"empty", "dir/"} {
					_, err = z.Create(name)
					ok(t, err)
				}
				h := zip.FileHeader{Name: "link"}
				h.SetMode(0777 | fs.ModeSymlink)
				w, err = z.CreateHeader(&h)
				ok(t, err)
				_, err = io.WriteString(w, "新.txt")
				ok(t, err)
			case "comment":
				ok(t, z.SetComment("keep me"))
			case "restart":
				tr.Cache = NewCache(4 << 20)
			}
			ok(t, z.Close())
			gets, puts := db.Gets, db.Puts
			tip := merge(b, dir, buf.Bytes())
			compacted := mode == "nested" || mode == "moved"
			if compacted && (db.Gets-gets > 1 || db.Puts-puts != 4) {
				t.Fatal("unexpected extra calls", db.Gets-gets, db.Puts-puts)
			}
			puts = db.Puts
			if merge(b, dir, buf.Bytes()) != tip || db.Puts != puts {
				t.Fatal("duplicate publication")
			}
			key := partKey(tip, 0)
			if verifyDiskFile(t, older, "/main", []byte(one)) != oldKey {
				t.Fatal("changed old view")
			}
			want, err := tr.History(ctx)
			ok(t, err)
			for _, age := range []time.Duration{3 * time.Hour, 25 * time.Hour} {
				_, err := tr.Collect(ctx, db.Advance(age))
				ok(t, err)
			}
			tr.Cache = nil
			x, err := tr.Open(ctx, tip)
			ok(t, err)
			k := verifyDiskFile(t, x, first, []byte(one))
			if (k == key) != compacted {
				t.Fatal("unexpected layout", mode, k, key)
			}
			if compacted && verifyDiskFile(t, x, "/second/main", []byte(two)) != key {
				t.Fatal("missed second donor")
			}
			if compacted {
				export, _, err := x.PrepareDirectory("/", false)
				ok(t, err)
				gets = db.Gets
				ok(t, export(io.Discard))
				if db.Gets-gets != 1 {
					t.Fatal("cold pack requests", db.Gets-gets)
				}
			}
			ok(t, tr.CheckContent(ctx))
			restored, replica := replayTarget(t, tr)
			ok(t, restored.Rebuild(ctx, tip, ""))
			got, err := restored.History(ctx)
			ok(t, err)
			if !slices.Equal(got, want) {
				t.Fatal("changed receipts")
			}
			for _, r := range want {
				original, err := tr.Open(ctx, r.ID)
				ok(t, err)
				rebuilt, err := restored.Open(ctx, r.ID)
				ok(t, err)
				before, err := original.Scan("/", "", 0)
				ok(t, err)
				after, err := rebuilt.Scan("/", "", 0)
				ok(t, err)
				if !slices.EqualFunc(before, after, func(a, b Entry) bool { return a.File == b.File }) {
					t.Fatal("replay changed tree", mode, r.ID)
				}
			}
			ok(t, restored.CheckContent(ctx))
			if compacted {
				recovered, err := restored.Open(ctx, tip)
				ok(t, err)
				export, _, err := recovered.PrepareDirectory("/", false)
				ok(t, err)
				gets := replica.Gets
				ok(t, export(io.Discard))
				if replica.Gets-gets != 1 {
					t.Fatal("rebuild lost compaction", replica.Gets-gets)
				}
			}
		})
	}
}
