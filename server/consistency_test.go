package server

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

// A trailing slash marks a directory. Build the expected metadata from
// the input bytes so a wrong listing cannot validate a wrong download.
func assertSnapshot(t *testing.T, ctx context.Context, c *packfs.Client, pin, id string, want map[string]string) {
	t.Helper()
	list, err := c.Walk(ctx, "/", pin)
	must(t, err)
	if list.Revision != id || len(list.Files) != len(want) {
		t.Fatalf("snapshot %s: got %s with %d entries, want %d", id, list.Revision, len(list.Files), len(want))
	}
	for i, item := range list.Files {
		name := item.Path
		if item.Directory {
			name += "/"
		}
		if _, ok := want[name]; !ok || i > 0 && item.Path <= list.Files[i-1].Path {
			t.Fatalf("%s: unexpected entry or order at %s", id, name)
		}
		f := packfs.File{Path: strings.TrimSuffix(name, "/"), Directory: strings.HasSuffix(name, "/")}
		if !f.Directory {
			data := want[name]
			f.Size = int64(len(data))
			f.Digest = fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
			var buf strings.Builder
			must(t, c.Download(ctx, name, id, &buf))
			if buf.String() != data {
				t.Fatalf("%s: wrong bytes at %s", id, name)
			}
		}
		info, rev, err := c.StatWithRevision(ctx, f.Path, pin)
		must(t, err)
		if rev != id || info != f || item != f {
			t.Fatalf("%s: stat %v at %s, listing %v, want %v", id, info, rev, item, f)
		}
	}
}

func TestConcurrentSnapshotConsistency(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	s := Server{DB: store.NewSimStore(43), Token: packfs.Token(), Prefix: "test"}
	roots := [2]string{"/app", "/app/sub"}
	data := [2]string{"A\x00a", "B\x00b"} // Same size as the overwritten file.
	node := func(db store.Store) (clients [2]*packfs.Client) {
		server := s
		server.DB, server.Cache = db, tree.NewCache(1<<20)
		h := httptest.NewServer(server)
		t.Cleanup(h.Close)
		for i, root := range roots {
			c, err := packfs.New(h.URL, s.Token, root)
			must(t, err)
			clients[i] = c
		}
		return
	}
	reader := node(s.DB)
	p := pausedRestore{s.DB, make(chan string), make(chan struct{})}
	resume := sync.OnceFunc(func() { close(p.resume) })
	defer resume()
	writers := [2][2]*packfs.Client{node(p), node(p)}
	change := packfs.RevisionRequest{Operations: []packfs.RevisionOperation{
		{Op: "move", Path: "/dst", From: &packfs.RevisionSource{Path: "/src"}, Overwrite: true},
		{Op: "copy", Path: "/copy", From: &packfs.RevisionSource{Path: "/dst"}},
		{Op: "delete", Path: "/dst", Recursive: true, ContentsOnly: true},
		{Op: "create", Path: "/src"},
	}}
	var base [2]packfs.Revision
	var initial [2]map[string]string
	var rev [2][2]packfs.Revision
	var errs [2][2]error
	var wg sync.WaitGroup
	for i := range roots {
		var err error
		base[i], err = reader[i].Seed(ctx, map[string][]byte{"src/file": []byte(data[i]), "dst/old": []byte("old")})
		must(t, err)
		initial[i] = map[string]string{"/dst/": "", "/dst/old": "old", "/src/": "", "/src/file": data[i]}
		for j := range writers {
			wg.Go(func() { rev[i][j], errs[i][j] = writers[j][i].Publish(ctx, base[i].ID, "same", change) })
		}
	}
	// Stop all four writers after they store their views but before they publish.
	for range 4 {
		select {
		case <-p.ready:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	for i := range roots {
		assertSnapshot(t, ctx, reader[i], "", base[i].ID, initial[i])
	}
	resume()
	wg.Wait()
	cold := node(s.DB)
	for i, root := range roots {
		must(t, errs[i][0])
		must(t, errs[i][1])
		win := rev[i][0]
		if rev[i][1] != win || win.Parent != base[i].ID {
			t.Fatal("inconsistent publication receipts")
		}
		changed := map[string]string{"/copy/": "", "/copy/file": data[i], "/dst/": "", "/src": ""}
		assertSnapshot(t, ctx, reader[i], "", win.ID, changed)
		// Restore the base then edit it and import a file from the winner,
		// all in one transaction. Neither input may change under the edit.
		next, err := reader[i].Publish(ctx, win.ID, "restore", packfs.RevisionRequest{Operations: []packfs.RevisionOperation{
			{Op: "copy", Path: "/", From: &packfs.RevisionSource{Path: "/", Revision: base[i].ID}, Overwrite: true},
			{Op: "move", Path: "/new", From: &packfs.RevisionSource{Path: "/src"}},
			{Op: "copy", Path: "/dst/old", From: &packfs.RevisionSource{Path: "/copy/file", Revision: win.ID}, Overwrite: true},
		}})
		must(t, err)
		again, err := cold[i].Publish(ctx, base[i].ID, "same", change)
		must(t, err)
		_, err = cold[i].Publish(ctx, base[i].ID, "same", packfs.RevisionRequest{Operations: change.Operations[:1]})
		status(t, err, 409)
		_, err = cold[1-i].Stat(ctx, "/dst/old", base[i].ID)
		status(t, err, 404)
		history, err := cold[i].History(ctx)
		must(t, err)
		if again != win || next.Parent != win.ID || !slices.Equal(history, []packfs.Revision{next, win, base[i]}) {
			t.Fatal("lost or duplicated publication", history)
		}
		assertSnapshot(t, ctx, cold[i], base[i].ID, base[i].ID, initial[i])
		assertSnapshot(t, ctx, cold[i], win.ID, win.ID, changed)
		assertSnapshot(t, ctx, cold[i], "", next.ID, map[string]string{"/dst/": "", "/dst/old": data[i], "/new/": "", "/new/file": data[i]})
		// The two endpoints have a same-size replacement. Diff must see it
		// even though the file disappeared in the intermediate revision.
		diff, err := cold[i].Changes(ctx, "/dst", base[i].ID, "")
		must(t, err)
		if diff.Revision != next.ID || len(diff.Removed) != 0 || len(diff.Files) != 1 || diff.Files[0].Path != "/dst/old" || diff.Files[0].Digest != packfs.Hash([]byte(data[i])) {
			t.Fatalf("incorrect change list: %+v", diff)
		}
		must(t, s.Tree(root).CheckContent(ctx))
	}
}
