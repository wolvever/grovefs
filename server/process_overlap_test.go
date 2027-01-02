package server

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

type observedValue struct {
	id, digest, data string
}

func expectedValue(id, data string) observedValue {
	return observedValue{id, fmt.Sprintf("%x", sha256.Sum256([]byte(data))), data}
}

// A GET concurrent with one conditional PUT may see either complete value.
// A new GET after the acknowledgment must see the new one.
func (v observedValue) valid(old, next observedValue, overlap bool) bool {
	return v == next || overlap && v == old
}

func TestOverlapOrder(t *testing.T) {
	old, next := expectedValue("a", "old"), expectedValue("b", "new")
	if !old.valid(old, next, true) || !next.valid(old, next, true) || !next.valid(old, next, false) || old.valid(old, next, false) {
		t.Fatal("incorrect read interval")
	}
	for _, v := range []observedValue{
		{next.id, old.digest, old.data},
		{next.id, old.digest, next.data},
		{next.id, next.digest, old.data},
		expectedValue(next.id, "other root"),
	} {
		if v.valid(old, next, true) {
			t.Fatal("accepted a mismatched snapshot")
		}
	}
}

func currentValue(t *testing.T, ctx context.Context, endpoint, token, root string) observedValue {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/api/v2/files/content?path=/value", nil)
	must(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-PackFS-Root", root)
	res, err := http.DefaultTransport.RoundTrip(req)
	must(t, err)
	data, err := io.ReadAll(res.Body)
	must(t, res.Body.Close())
	must(t, err)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("unexpected GET status %d", res.StatusCode)
	}
	return observedValue{res.Header.Get(v2RevisionHeader), res.Header.Get("X-PackFS-SHA256"), string(data)}
}

// Withhold the final PUT byte until the unpinned GET has a connection.
// The client calls overlap even if the server serializes the two operations.
func readDuringPut(t *testing.T, ctx context.Context, writer *packfs.Client, endpoint, token, root, parent, key, data string) (packfs.Revision, observedValue) {
	t.Helper()
	r, w := io.Pipe()
	var rev packfs.Revision
	var err error
	var wg sync.WaitGroup
	wg.Go(func() {
		defer r.Close()
		rev, err = writer.WriteContent(ctx, "/value", parent, key, false, r, int64(len(data)))
	})
	defer wg.Wait()
	defer w.Close()
	_, e := io.WriteString(w, data[:len(data)-1])
	must(t, e)
	release := sync.OnceFunc(func() {
		_, _ = io.WriteString(w, data[len(data)-1:])
		w.Close()
	})
	read := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { release() }})
	got := currentValue(t, read, endpoint, token, root)
	wg.Wait()
	must(t, err)
	return rev, got
}

const overlapWrites = 8

func overlapRoot(t *testing.T, urls []string, token string, i int) int {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	root := fmt.Sprintf("/overlap/%d", i)
	clients := make([]*packfs.Client, len(urls))
	for j, u := range urls {
		c, err := packfs.New(u, token, root)
		must(t, err)
		clients[j] = c
	}
	// Same length, same paths and same retry keys across independent roots.
	value := func(n int) string { return strings.Repeat(fmt.Sprintf("%d:%d\n", i, n), 2048) }
	first := value(0)
	seed, err := clients[i%len(urls)].WriteContent(ctx, "/value", "0", "seed", false, strings.NewReader(first), int64(len(first)))
	must(t, err)
	history := []packfs.Revision{seed}
	old := expectedValue(seed.ID, first)
	oldReads := 0
	for n := 1; n <= overlapWrites; n++ {
		writer, peer := clients[(i+n)%len(urls)], (i+n+1)%len(urls)
		data, key := value(n), strconv.Itoa(n)
		rev, got := readDuringPut(t, ctx, writer, urls[peer], token, root, old.id, key, data)
		next := expectedValue(rev.ID, data)
		if rev.Parent != old.id || rev.ID == old.id || !got.valid(old, next, true) {
			t.Fatalf("invalid concurrent read or receipt at write %d", n)
		}
		if got == old {
			oldReads++
		}
		if !currentValue(t, ctx, urls[peer], token, root).valid(old, next, false) {
			t.Fatalf("wrong current bytes after write %d", n)
		}
		again, err := clients[peer].WriteContent(ctx, "/value", old.id, key, false, strings.NewReader(data), int64(len(data)))
		must(t, err)
		if again != rev {
			t.Fatalf("wrong receipt on retry %d", n)
		}
		history = append(history, rev)
		old = next
	}
	for j, rev := range history {
		assertSnapshot(t, ctx, clients[(i+j+1)%len(urls)], rev.ID, rev.ID, map[string]string{"/value": value(j)})
	}
	slices.Reverse(history)
	actual, err := clients[i%len(urls)].History(ctx)
	must(t, err)
	if !slices.Equal(actual, history) {
		t.Fatal("wrong history after retries")
	}
	return oldReads
}

func TestProcessOverlap(t *testing.T) {
	urls, roots := processConfig(t)
	old := make([]int, roots)
	t.Run("roots", func(t *testing.T) {
		for i := range roots {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				old[i] = overlapRoot(t, urls, os.Getenv("PACKFS_TOKEN"), i)
			})
		}
	})
	if t.Failed() {
		return
	}
	oldReads := 0
	for _, count := range old {
		oldReads += count
	}
	n := roots * overlapWrites
	fmt.Println(string(tree.JSON(map[string]any{"nodes": len(urls), "roots": roots, "writes": n, "snapshots": roots + n,
		"overlaps": n, "retries": n, "oldReads": oldReads, "newReads": n - oldReads, "verified": true})))
}
