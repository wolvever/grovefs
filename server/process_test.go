package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	base "github.com/wolvever/base-go/sdk"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

// bench/parallel.py owns the processes and the disposable shared disk.
// Use the same eight clients at every node count. Each round starts at
// a barrier, including both readers and writers in the mixed phase.
func TestProcessLoad(t *testing.T) {
	urls := strings.Fields(os.Getenv("PACKFS_NODES"))
	if len(urls) == 0 {
		t.Skip("run through bench/parallel.py")
	}
	for _, u := range urls {
		if !strings.HasPrefix(u, "http://127.0.0.1:") {
			t.Fatal("expected local test servers")
		}
	}
	files := map[string][]byte{}
	for _, name := range []string{"index.ts", "types.ts", "utilities.ts"} {
		data, err := os.ReadFile(filepath.Join(os.Getenv("PACKFS_FIXTURE"), name))
		must(t, err)
		files[name] = data
	}
	roots, err := strconv.Atoi(os.Getenv("PACKFS_PARALLEL_ROOTS"))
	if err != nil || roots != 1 && roots != 8 {
		t.Fatal("expected one or eight roots")
	}
	processTrial(t, urls, files, roots)
}

func processTrial(t *testing.T, urls []string, files map[string][]byte, roots int) {
	const clients = 8
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	archive := func(name string, data []byte) []byte {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		must(t, err)
		_, err = w.Write(data)
		must(t, err)
		must(t, z.Close())
		return b.Bytes()
	}
	var writer, reader [clients]*packfs.Client
	var root, seed, tip, winner, value [clients]string
	var committed [clients][]string
	for i := range clients {
		r := i % roots
		root[r] = fmt.Sprintf("/parallel-%d/%d", roots, r)
		client := func(j int) *packfs.Client {
			c, err := packfs.New(urls[j%len(urls)], os.Getenv("PACKFS_TOKEN"), root[r])
			must(t, err)
			return c
		}
		writer[i], reader[i] = client(i), client(i+1)
	}
	phases := map[string]int64{}
	parallel := func(phase string, n int, fn func(int)) {
		var ready, done sync.WaitGroup
		start := make(chan struct{})
		ready.Add(n)
		for i := range n {
			done.Go(func() { ready.Done(); <-start; fn(i) })
		}
		ready.Wait()
		now := time.Now()
		close(start)
		done.Wait()
		phases[phase] += time.Since(now).Nanoseconds()
		if t.Failed() {
			t.FailNow()
		}
	}
	parallel("seed", roots, func(i int) {
		data := map[string][]byte{"value": []byte(root[i])}
		for name, b := range files {
			data[name] = b
		}
		rev, err := writer[i].Seed(ctx, data)
		if err != nil {
			t.Error(err)
			return
		}
		seed[i], tip[i] = rev.ID, rev.ID
		committed[i] = []string{rev.ID}
	})
	read := func(i int, name, id, want string) {
		var b strings.Builder
		if err := reader[i].Download(ctx, name, id, &b); err != nil || b.String() != want {
			t.Errorf("reader %d mismatch on %s, err %v", i, name, err)
		}
	}
	initial := func(i int) { read(i, "/value", seed[i%roots], root[i%roots]) }
	parallel("readCold", clients, initial)
	parallel("readWarm", clients, func(i int) {
		for range 32 {
			initial(i)
		}
	})
	type request struct {
		name, key string
		data      []byte
	}
	var same, distinct [clients]request
	for i := range clients {
		value[i] = fmt.Sprintf("%s/write-%d", root[i%roots], i)
		name := fmt.Sprintf("note-%d", i)
		same[i] = request{"value", fmt.Sprintf("write-%d", i), archive("value", []byte(value[i]))}
		distinct[i] = request{name, name, archive(name, []byte(value[i]))}
	}
	write := func(c *packfs.Client, q request, parent string) (packfs.Revision, error) {
		return c.MergeZIP(ctx, "/", parent, q.key, bytes.NewReader(q.data), int64(len(q.data)))
	}
	conflicts := 0
	for _, phase := range []string{"write", "mixed"} {
		todo := make([]int, clients)
		for i := range todo {
			todo[i] = i
		}
		batch := same
		if phase == "mixed" {
			batch = distinct
		}
		for len(todo) > 0 {
			var rev [clients]packfs.Revision
			var errs [clients]error
			n := len(todo)
			if phase == "mixed" {
				n += clients
			}
			parallel(phase, n, func(k int) {
				if k < len(todo) {
					i := todo[k]
					rev[i], errs[i] = write(writer[i], batch[i], tip[i%roots])
					return
				}
				i := k - len(todo)
				for range 4 {
					initial(i)
					read(i, "/value", "", winner[i%roots])
				}
			})
			var lost []int
			wins := 0
			for _, i := range todo {
				r := i % roots
				if errs[i] != nil {
					status(t, errs[i], 409)
					conflicts++
					lost = append(lost, i)
					continue
				}
				if rev[i].Parent != tip[r] || rev[i].ID == "" {
					t.Fatal("invalid parent")
				}
				tip[r] = rev[i].ID
				committed[r] = append(committed[r], tip[r])
				if phase == "write" {
					winner[r] = value[i]
				}
				wins++
			}
			if wins != roots {
				t.Fatal("expected exactly one publication per root")
			}
			if phase == "write" {
				break
			}
			// Only disjoint file edits may be resubmitted at a new base.
			// This fixture knows all writers and owns all eight paths.
			todo, phase = lost, "retry"
		}
	}
	parallel("stale", clients, func(i int) {
		q := same[i]
		q.key += "-stale"
		_, err := write(reader[i], q, seed[i%roots])
		var conflict *base.APIError
		if !errors.As(err, &conflict) || conflict.StatusCode != 409 {
			t.Errorf("stale write: %v", err)
		}
	})
	for i := range clients {
		r := i % roots
		initial(i)
		read(i, "/value", "", winner[r])
		read(i, "/"+distinct[i].name, "", value[i])
		if value[i] == winner[r] {
			retry, err := write(reader[i], same[i], seed[r])
			must(t, err)
			if retry.ID != committed[r][1] {
				t.Fatal("duplicate publication")
			}
		}
	}
	var bytesStored int64
	var packs, views, checkedHeads, checkedRoots int
	for i := range roots {
		h, err := reader[i].History(ctx)
		must(t, err)
		slices.Reverse(committed[i])
		if len(h) != len(committed[i]) {
			t.Fatal("unexpected history length")
		}
		for j, r := range h {
			if r.ID != committed[i][j] {
				t.Fatal("wrong revision order")
			}
		}
		for name, data := range files {
			read(i, "/"+name, tip[i], string(data))
		}
		dir := filepath.Join(os.Getenv("PACKFS_PARALLEL_STORE"), "packfs/v1", packfs.Hash([]byte(root[i])))
		// Check the bytes on disk independently of the server and its caches.
		raw, err := os.ReadFile(filepath.Join(dir, "head"))
		must(t, err)
		var head map[string]json.RawMessage
		must(t, json.Unmarshal(raw, &head))
		if head["checkVersion"] != nil || head["recordSHA256"] != nil {
			body, sum, ok := bytes.Cut(raw, []byte(`,"checkVersion":1,"recordSHA256":"`))
			if !ok || string(sum) != packfs.Hash(append([]byte("head\x00"), body...))+`"}` {
				t.Fatal("invalid head checksum")
			}
			checkedHeads++
		}
		disk := tree.Tree{DB: store.Disk(filepath.Dir(dir)), Root: filepath.Base(dir)}
		must(t, disk.Check(ctx))
		current, err := disk.Open(ctx, "")
		must(t, err)
		if len(current.Pages) == 0 {
			t.Fatal("missing current pages")
		}
		if current.Pages[0].SHA256 != "" {
			checkedRoots++
		}
		must(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			bytesStored += info.Size()
			if d.Name() == "0" {
				packs++
			}
			if filepath.Base(filepath.Dir(path)) == "views" {
				views++
			}
			return nil
		}))
	}
	if t.Failed() {
		t.FailNow()
	}
	fmt.Println(string(tree.JSON(map[string]any{"nodes": len(urls), "roots": roots, "phases": phases, "conflicts": conflicts,
		"packs": packs, "views": views, "checkedHeads": checkedHeads, "checkedRoots": checkedRoots, "bytes": bytesStored, "verified": true})))
}
