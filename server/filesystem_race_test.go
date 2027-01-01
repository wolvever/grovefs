package server

import (
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

func TestDirectoryMoveConflict(t *testing.T) {
	for _, rival := range []string{"overwrite", "delete"} {
		t.Run(rival, func(t *testing.T) {
			ctx := t.Context()
			s := Server{DB: store.Disk(t.TempDir()), Token: packfs.Token(), Prefix: "test", Keep: 2}
			node := func() (*packfs.Client, func()) {
				s.Cache = tree.NewCache(1 << 20)
				h := httptest.NewServer(s)
				t.Cleanup(h.Close)
				c, err := packfs.New(h.URL, s.Token, "/app")
				must(t, err)
				return c, h.Close
			}
			a, stopA := node()
			b, stopB := node()
			base, err := a.Seed(ctx, map[string][]byte{
				"src/a": []byte("a"), "src/sub/b": []byte("b"), "src2": []byte("keep"),
			})
			must(t, err)
			// Hold a cursor across the competing writes and a cold restart.
			first, err := b.List(ctx, "/", base.ID, "", 2)
			must(t, err)
			if first.Next == "" {
				t.Fatal("expected a second page")
			}
			apply := func(c *packfs.Client, op string) (packfs.Revision, error) {
				if op == "overwrite" {
					return c.WriteContent(ctx, "/src/a", base.ID, op, false, strings.NewReader("new"), 3)
				}
				change := packfs.Operation{Path: "/src", Base: base.ID, Token: op}
				if op == "move" {
					change.To = "/dst"
				} else {
					change.Recursive = true
				}
				return c.Apply(ctx, op, change)
			}
			var wg sync.WaitGroup
			var move, other packfs.Revision
			var moveErr, otherErr error
			start := make(chan struct{})
			wg.Go(func() { <-start; move, moveErr = apply(a, "move") })
			wg.Go(func() { <-start; other, otherErr = apply(b, rival) })
			close(start)
			during, err := a.Walk(ctx, "/", "")
			wg.Wait()
			must(t, err)
			winner, tip := "move", move
			if moveErr != nil {
				status(t, moveErr, 409)
				must(t, otherErr)
				winner, tip = rival, other
			} else {
				status(t, otherErr, 409)
			}
			stopA()
			stopB()
			cold, _ := node()
			again, err := apply(cold, winner)
			must(t, err)
			history, err := cold.History(ctx)
			must(t, err)
			if again != tip || tip.Parent != base.ID || !slices.Equal(history, []packfs.Revision{tip, base}) {
				t.Fatal("lost or duplicated publication", history)
			}
			last, err := cold.List(ctx, "/", base.ID, first.Next, 10)
			must(t, err)
			old, err := cold.Walk(ctx, "/", base.ID)
			must(t, err)
			if last.Next != "" || !slices.Equal(append(first.Files, last.Files...), old.Files) {
				t.Fatal("pinned listing changed across publication")
			}
			current, err := cold.Walk(ctx, "/", "")
			must(t, err)
			if current.Revision != tip.ID || !(during.Revision == base.ID && slices.Equal(during.Files, old.Files) ||
				during.Revision == tip.ID && slices.Equal(during.Files, current.Files)) {
				t.Fatal("reader saw a partial tree")
			}
			check := func(listing packfs.Listing, want map[string]string) {
				t.Helper()
				got := map[string]string{}
				for _, f := range listing.Files {
					var buf strings.Builder
					if !f.Directory {
						must(t, cold.Download(ctx, f.Path, listing.Revision, &buf))
					}
					got[f.Path] = buf.String()
				}
				if len(listing.Files) != len(want) || !maps.Equal(got, want) {
					t.Fatalf("got %v, want %v", got, want)
				}
			}
			want := map[string]string{"/src": "", "/src/a": "a", "/src/sub": "", "/src/sub/b": "b", "/src2": "keep"}
			check(old, want)
			switch winner {
			case "move":
				want = map[string]string{"/dst": "", "/dst/a": "a", "/dst/sub": "", "/dst/sub/b": "b", "/src2": "keep"}
			case "overwrite":
				want["/src/a"] = "new"
			case "delete":
				want = map[string]string{"/src2": "keep"}
			}
			check(current, want)
			must(t, s.Tree("/app").CheckContent(ctx))
		})
	}
}
