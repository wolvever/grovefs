package server

import (
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

// PACKFS_BENCH=1 runs the full concurrency matrix on separate HTTP servers
// sharing one disk store. Every root deliberately uses the same paths and keys.
func TestDistributedRoots(t *testing.T) {
	nodes, projects := []int{2}, []int{5}
	if os.Getenv("PACKFS_BENCH") == "1" {
		nodes = []int{1, 2, 4, 8}
		projects = []int{1, 5, 10, 25, 50, 100}
	}
	for _, n := range nodes {
		for _, count := range projects {
			if !t.Run(fmt.Sprintf("nodes=%d/projects=%d", n, count), func(t *testing.T) {
				distributedRoots(t, Server{DB: store.Disk(t.TempDir()), Token: packfs.Token(), Prefix: "test"}, n, count)
			}) {
				return
			}
		}
	}
}

func distributedRoots(t *testing.T, s Server, nodes, projects int) {
	ctx := t.Context()
	s.Keep = 2
	urls := make([]string, nodes)
	for i := range urls {
		s.Cache = tree.NewCache(1 << 20)
		h := httptest.NewServer(s)
		t.Cleanup(h.Close)
		urls[i] = h.URL
	}
	write := func(c *packfs.Client, base, key, data string) (packfs.Revision, error) {
		return c.WriteContent(ctx, "/f", base, key, false, strings.NewReader(data), int64(len(data)))
	}
	type project struct {
		root    string
		clients [2]*packfs.Client
		base    packfs.Revision
		next    [2]packfs.Revision
		err     [2]error
	}
	roots := make([]project, projects)
	var wg sync.WaitGroup
	for i := range roots {
		p := &roots[i]
		p.root = fmt.Sprintf("/project/%d", i)
		for j := range p.clients {
			c, err := packfs.New(urls[(i+j)%nodes], s.Token, p.root)
			must(t, err)
			p.clients[j] = c
		}
		wg.Go(func() {
			p.base, p.err[0] = write(p.clients[0], "0", "seed", p.root)
		})
	}
	wg.Wait()
	for _, p := range roots {
		must(t, p.err[0])
	}
	read := func(c *packfs.Client, rev, want string) {
		var buf strings.Builder
		if err := c.Download(ctx, "/f", rev, &buf); err != nil || buf.String() != want {
			t.Errorf("revision %q: want %q, got %q, err %v", rev, want, buf.String(), err)
		}
	}
	keys := [2]string{"a", "b"}
	for i := range roots {
		p := &roots[i]
		for j, c := range p.clients {
			wg.Go(func() { read(c, p.base.ID, p.root) })
			wg.Go(func() {
				p.next[j], p.err[j] = write(c, p.base.ID, keys[j], p.root+keys[j])
			})
		}
	}
	wg.Wait()
	for i, p := range roots {
		w := 0
		if p.err[0] != nil {
			w = 1
		}
		must(t, p.err[w])
		status(t, p.err[1-w], 409)
		other := p.clients[1-w]
		data := p.root + keys[w]
		retry, err := write(other, p.base.ID, keys[w], data)
		must(t, err)
		h, err := other.History(ctx)
		must(t, err)
		if len(h) != 2 || h[0].ID != p.next[w].ID || h[0].ID != retry.ID || h[1].ID != p.base.ID {
			t.Fatalf("%s lost or duplicated a revision", p.root)
		}
		read(other, "", data)
		read(other, p.base.ID, p.root)
		if len(roots) > 1 {
			_, err := other.Revision(ctx, roots[(i+1)%len(roots)].base.ID)
			status(t, err, 404)
		}
	}
}
