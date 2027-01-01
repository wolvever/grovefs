package server

import (
	"bytes"
	"context"
	"io"
	"maps"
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

// Pause cold readers after they resolve the revision and its file offsets.
// Other nodes can advance the same head before the first payload byte arrives.
type pausedPayloads struct {
	store.Store
	ready, resume chan struct{}
}

func (d pausedPayloads) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if strings.Contains(key, "/uploads/") {
		select {
		case d.ready <- struct{}{}:
			<-d.resume
		case <-d.resume:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	return d.Store.Get(ctx, key, off, n)
}

func TestParallelSnapshotPublication(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := store.Disk(t.TempDir())
	token := packfs.Token()
	node := func(storage store.Store) string {
		h := httptest.NewServer(Server{DB: storage, Cache: tree.NewCache(1 << 20), Token: token, Prefix: "test"})
		t.Cleanup(h.Close)
		return h.URL
	}
	paused := pausedPayloads{db, make(chan struct{}), make(chan struct{})}
	resume := sync.OnceFunc(func() { close(paused.resume) })
	urls := []string{node(db), node(db), node(paused)}
	type project struct {
		root        string
		path        [2]string
		client      [3]*packfs.Client
		first, base packfs.Revision
		next        [2]packfs.Revision
		err         [2]error
	}
	projects := []*project{
		{root: "/same", path: [2]string{"/a", "/a"}},
		{root: "/disjoint", path: [2]string{"/a", "/b"}},
	}
	write := func(c *packfs.Client, path, base, key, data string) (packfs.Revision, error) {
		return c.WriteContent(ctx, path, base, key, false, strings.NewReader(data), int64(len(data)))
	}
	var reads, writes sync.WaitGroup
	defer reads.Wait()
	defer resume()
	for _, p := range projects {
		for i, url := range urls {
			c, err := packfs.New(url, token, p.root)
			must(t, err)
			p.client[i] = c
		}
		var err error
		p.first, err = write(p.client[0], "/a", "0", "first", p.root)
		must(t, err)
		p.base, err = write(p.client[1], "/a", p.first.ID, "base", p.root+"base")
		must(t, err)
		for rev, want := range map[string]string{p.first.ID: p.root, "": p.root + "base"} {
			reads.Go(func() {
				var dst strings.Builder
				if err := p.client[2].Download(ctx, "/a", rev, &dst); err != nil || dst.String() != want {
					t.Errorf("%s revision %q: expected %q, got %q, err %v", p.root, rev, want, dst.String(), err)
				}
			})
		}
	}
	for range 2 * len(projects) {
		select {
		case <-paused.ready:
		case <-ctx.Done():
			t.Fatal("readers did not reach the payloads")
		}
	}

	keys := [2]string{"red", "blue"}
	for _, p := range projects {
		for i, key := range keys {
			writes.Go(func() {
				p.next[i], p.err[i] = write(p.client[i], p.path[i], p.base.ID, key, p.root+key)
			})
		}
	}
	writes.Wait()
	resume()
	reads.Wait()

	for _, p := range projects {
		w := 0
		if p.err[0] != nil {
			w = 1
		}
		must(t, p.err[w])
		status(t, p.err[1-w], 409)
		reader := p.client[2]
		check := func(rev string, want map[string]string) {
			t.Helper()
			var buf bytes.Buffer
			must(t, reader.Download(ctx, "/", rev, &buf))
			if got := cloudMembers(t, buf.Bytes()); !maps.Equal(got, want) {
				t.Fatalf("%s %q: got %v, want %v", p.root, rev, got, want)
			}
		}
		hash := func(s string) string { return packfs.Hash([]byte(p.root + s)) }
		want := map[string]string{"a": hash("base")}
		want[p.path[w][1:]] = hash(keys[w])
		check("", want)
		tip := p.next[w]
		expected := []packfs.Revision{p.first, p.base, tip}
		if p.path[0] != p.path[1] {
			// A disjoint edit still needs the new base. Only reapply it explicitly.
			i := 1 - w
			next, err := write(p.client[i], p.path[i], tip.ID, "retry", p.root+keys[i])
			must(t, err)
			check(tip.ID, want)
			want[p.path[i][1:]] = hash(keys[i])
			expected = append(expected, next)
		}
		retry, err := write(reader, p.path[w], p.base.ID, keys[w], p.root+keys[w])
		must(t, err)
		h, err := reader.History(ctx)
		must(t, err)
		slices.Reverse(h)
		if retry != tip || !slices.Equal(h, expected) {
			t.Fatalf("%s lost or duplicated a revision: %v", p.root, h)
		}
		check("", want)
		check(p.first.ID, map[string]string{"a": hash("")})
		check(p.base.ID, map[string]string{"a": hash("base")})
	}
}
