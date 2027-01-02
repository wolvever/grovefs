package server

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	base "github.com/wolvever/base-go/sdk"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

// bench/parallel.py owns the processes and the disposable shared disk.
func processConfig(t *testing.T) ([]string, int) {
	t.Helper()
	urls := strings.Fields(os.Getenv("PACKFS_NODES"))
	if len(urls) == 0 {
		t.Skip("run through bench/parallel.py")
	}
	for _, u := range urls {
		if !strings.HasPrefix(u, "http://127.0.0.1:") {
			t.Fatal("expected local test servers")
		}
	}
	roots, err := strconv.Atoi(os.Getenv("PACKFS_PARALLEL_ROOTS"))
	if err != nil || roots != 1 && roots != 8 {
		t.Fatal("expected one or eight roots")
	}
	return urls, roots
}

// Use the same eight clients at every node count. Each round starts at
// a barrier, including both readers and writers in the mixed phase.
func TestProcessLoad(t *testing.T) {
	urls, roots := processConfig(t)
	files := map[string][]byte{}
	for _, name := range []string{"index.ts", "types.ts", "utilities.ts"} {
		data, err := os.ReadFile(filepath.Join(os.Getenv("PACKFS_FIXTURE"), name))
		must(t, err)
		files[name] = data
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
	var committed [clients][]processCommit
	var notes [clients]packfs.Revision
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
		committed[i] = []processCommit{{rev, "value", root[i]}}
	})
	if mode := os.Getenv("PACKFS_FIRST_READ"); mode != "" {
		if len(urls) != clients || mode != "fresh" && mode != "reused" {
			t.Fatal("expected eight nodes and fresh or reused connections")
		}
		// The SDK uses the default HTTP transport. Drop the seed connections.
		// One request per host can then use exactly one known idle connection.
		http.DefaultClient.CloseIdleConnections()
		if mode == "reused" {
			parallel("prime", clients, func(i int) {
				// A request without credentials stops before root selection.
				req, err := http.NewRequestWithContext(ctx, http.MethodHead, urls[i], nil)
				if err != nil {
					t.Error(err)
					return
				}
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				if err := res.Body.Close(); err != nil || res.StatusCode != http.StatusUnauthorized {
					t.Errorf("connection warmup: status %d, error %v", res.StatusCode, err)
				}
			})
		}
		var reads [clients]firstRead
		parallel("readCold", clients, func(i int) {
			r := i % roots
			reads[i] = traceFirstRead(t, ctx, reader[i], seed[r], root[r], mode == "reused")
		})
		fmt.Println(string(tree.JSON(map[string]any{"nodes": len(urls), "roots": roots, "phases": phases,
			"connection": mode, "reads": reads, "verified": true})))
		return
	}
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
				committed[r] = append(committed[r], processCommit{rev[i], batch[i].name, value[i]})
				if phase == "write" {
					winner[r] = value[i]
				} else {
					notes[i] = rev[i]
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
	// Leave the original eight-client wave untraced. Measure each later
	// request with the same connection pool, barrier and stale base.
	const waves = 16
	var samples [waves * clients]firstRead
	before := throttledPeriods()
	for wave := range waves {
		parallel("staleTrace", clients, func(i int) {
			q := same[i]
			key := fmt.Sprintf("%s-stale-%d", q.key, wave)
			sample, err := traceExchange(t, ctx, nil, func(ctx context.Context) error {
				_, err := reader[i].MergeZIP(ctx, "/", seed[i%roots], key, bytes.NewReader(q.data), int64(len(q.data)))
				return err
			})
			var conflict *base.APIError
			if !errors.As(err, &conflict) || conflict.StatusCode != http.StatusConflict {
				t.Errorf("traced stale write: %v", err)
			}
			samples[wave*clients+i] = sample
		})
	}
	after := throttledPeriods()
	throttled := int64(-1)
	if before >= 0 && after >= before {
		throttled = after - before
	}
	for i := range clients {
		r := i % roots
		initial(i)
		read(i, "/value", "", winner[r])
		read(i, "/"+distinct[i].name, "", value[i])
		if value[i] == winner[r] {
			retry, err := write(reader[i], same[i], seed[r])
			must(t, err)
			if retry != committed[r][1].rev {
				t.Fatal("duplicate publication")
			}
		}
		retry, err := write(reader[i], distinct[i], notes[i].Parent)
		must(t, err)
		if retry != notes[i] {
			t.Fatal("changed note receipt")
		}
	}
	var bytesStored int64
	var packs, views, checkedHeads, checkedRoots, checkedSnapshots int
	for i := range roots {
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
		must(t, checkProcessHistory(ctx, reader[i], &disk, files, committed[i]))
		checkedSnapshots += len(committed[i])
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
		"staleThrottled": throttled, "staleTail": staleTail(samples[:]), "packs": packs, "views": views, "checkedHeads": checkedHeads,
		"checkedRoots": checkedRoots, "checkedSnapshots": checkedSnapshots, "bytes": bytesStored, "verified": true})))
}

// In a cgroup v2 container, count throttled periods around all 128 calls.
// This includes all processes in the group. It cannot identify a specific call.
func throttledPeriods() int64 {
	data, err := os.ReadFile("/sys/fs/cgroup/cpu.stat")
	if err == nil {
		for line := range strings.SplitSeq(string(data), "\n") {
			if value, ok := strings.CutPrefix(line, "nr_throttled "); ok {
				if n, err := strconv.ParseInt(value, 10, 64); err == nil {
					return n
				}
			}
		}
	}
	return -1
}

// All timestamps are relative to the SDK call. TCP is the duration
// of the connect call alone. The first response byte includes HTTP headers.
type firstRead struct {
	Reused    bool  `json:"reused"`
	TCP       int64 `json:"tcpNS"`
	GotConn   int64 `json:"gotConnNS"`
	FirstByte int64 `json:"firstByteNS"`
	Done      int64 `json:"doneNS"`
}

func traceFirstRead(t *testing.T, ctx context.Context, c *packfs.Client, rev, want string, warm bool) firstRead {
	var b strings.Builder
	read, err := traceExchange(t, ctx, &warm, func(ctx context.Context) error {
		return c.Download(ctx, "/value", rev, &b)
	})
	if err != nil || b.String() != want {
		t.Errorf("unexpected first read %+v, error %v", read, err)
	}
	return read
}

func traceExchange(t testing.TB, ctx context.Context, warm *bool, do func(context.Context) error) (firstRead, error) {
	var dial, connected, acquired, first, attempts atomic.Int64
	var reused atomic.Bool
	var start time.Time
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		ConnectStart: func(_, _ string) { dial.Store(time.Since(start).Nanoseconds()) },
		ConnectDone:  func(_, _ string, _ error) { connected.Store(time.Since(start).Nanoseconds()) },
		GotConn: func(info httptrace.GotConnInfo) {
			acquired.Store(time.Since(start).Nanoseconds())
			reused.Store(info.Reused)
			attempts.Add(1)
		},
		GotFirstResponseByte: func() { first.Store(time.Since(start).Nanoseconds()) },
	})
	start = time.Now()
	err := do(ctx)
	done := time.Since(start).Nanoseconds()
	read := firstRead{reused.Load(), connected.Load() - dial.Load(), acquired.Load(), first.Load(), done}
	if attempts.Load() != 1 || read.GotConn <= 0 || read.FirstByte <= read.GotConn || read.Done < read.FirstByte {
		t.Errorf("unexpected HTTP trace %+v, attempts %d", read, attempts.Load())
	}
	if warm != nil && (read.Reused != *warm || read.GotConn < connected.Load() ||
		*warm && (dial.Load() != 0 || connected.Load() != 0) || !*warm && (dial.Load() <= 0 || read.TCP <= 0)) {
		t.Errorf("unexpected connection %+v, wanted reused=%v", read, *warm)
	}
	return read, err
}

// Summarize nearest ranks per trial. Subtract timestamps before ranking.
// AfterConn includes request transmission, server time and response handling.
func staleTail(samples []firstRead) map[string]int64 {
	n := len(samples)
	out := map[string]int64{"requests": int64(n), "reused": 0}
	for _, s := range samples {
		if s.Reused {
			out["reused"]++
		}
	}
	times := make([]int64, n)
	for name, elapsed := range map[string]func(firstRead) int64{
		"acquire":   func(s firstRead) int64 { return s.GotConn },
		"toByte":    func(s firstRead) int64 { return s.FirstByte - s.GotConn },
		"afterConn": func(s firstRead) int64 { return s.Done - s.GotConn },
		"response":  func(s firstRead) int64 { return s.Done - s.FirstByte },
		"total":     func(s firstRead) int64 { return s.Done },
	} {
		for i, s := range samples {
			times[i] = elapsed(s)
		}
		slices.Sort(times)
		out[name+"P50"], out[name+"P95"] = times[(n-1)/2], times[(95*n-1)/100]
		out[name+"P99"], out[name+"Max"] = times[(99*n-1)/100], times[n-1]
	}
	// Keep the actual stages of the calls at each total latency rank.
	// Break ties in the original wave and client order.
	slices.SortStableFunc(samples, func(a, b firstRead) int { return cmp.Compare(a.Done, b.Done) })
	for rank, s := range map[string]firstRead{"P99": samples[(99*n-1)/100], "Max": samples[n-1]} {
		out["acquireAtTotal"+rank] = s.GotConn
		out["toByteAtTotal"+rank] = s.FirstByte - s.GotConn
		out["responseAtTotal"+rank] = s.Done - s.FirstByte
		out["reusedAtTotal"+rank] = 0
		if s.Reused {
			out["reusedAtTotal"+rank] = 1
		}
	}
	return out
}

func TestStaleTailCalls(t *testing.T) {
	samples := make([]firstRead, 128)
	for i := range samples {
		samples[i] = firstRead{GotConn: 1, FirstByte: 3, Done: 3}
	}
	// The two slowest calls have different bottlenecks. Summing the
	// independent P99s would not reproduce the duration of either call.
	samples[0] = firstRead{GotConn: 1, FirstByte: 6, Done: 7}
	samples[7] = firstRead{Reused: true, GotConn: 2, FirstByte: 4, Done: 5}
	tail := staleTail(samples)
	for rank, want := range map[string][4]int64{"P99": {2, 2, 1, 1}, "Max": {1, 5, 1, 0}} {
		got := [4]int64{tail["acquireAtTotal"+rank], tail["toByteAtTotal"+rank],
			tail["responseAtTotal"+rank], tail["reusedAtTotal"+rank]}
		if got != want || got[0]+got[1]+got[2] != tail["total"+rank] {
			t.Fatalf("%s call %v, want %v", rank, got, want)
		}
	}
}

type processCommit struct {
	rev         packfs.Revision
	name, value string
}

// The fixture fits in retention and has no concurrent collection. Rebuild
// every expected snapshot from the acknowledged writes, outside timed waves.
// A checksum alone cannot show that a writer published the intended bytes.
func checkProcessHistory(ctx context.Context, peer *packfs.Client, disk *tree.Tree, files map[string][]byte, commits []processCommit) error {
	history, err := peer.History(ctx)
	if err != nil {
		return err
	}
	if len(history) != len(commits) {
		return errors.New("unexpected history length")
	}
	want := make(map[string]packfs.File)
	set := func(name string, data []byte) {
		path := "/" + name
		want[path] = packfs.File{Path: path, Size: int64(len(data)), Digest: fmt.Sprintf("%x", sha256.Sum256(data))}
	}
	for name, data := range files {
		set(name, data)
	}
	for i, c := range commits {
		if history[len(history)-1-i] != c.rev {
			return fmt.Errorf("wrong receipt at revision %s", c.rev.ID)
		}
		set(c.name, []byte(c.value))
		pin := c.rev.ID
		if i == len(commits)-1 {
			pin = ""
		}
		list, err := peer.Walk(ctx, "/", pin)
		if err != nil {
			return err
		}
		x, err := disk.Open(ctx, pin)
		if err != nil {
			return err
		}
		rows, err := x.Scan("/", "", 0)
		if err != nil {
			return err
		}
		if list.Revision != c.rev.ID || x.Revision != c.rev || len(list.Files) != len(want) || len(rows) != len(want) {
			return fmt.Errorf("wrong snapshot at revision %s", c.rev.ID)
		}
		// Walk may return a single page in any order. Scan sorts its rows.
		slices.SortFunc(list.Files, func(a, b packfs.File) int { return cmp.Compare(a.Path, b.Path) })
		for j, row := range rows {
			if row.File != want[row.Path] || list.Files[j] != row.File || j > 0 && rows[j-1].Path >= row.Path {
				return fmt.Errorf("wrong entry %s at revision %s", row.Path, c.rev.ID)
			}
		}
	}
	return disk.CheckContent(ctx)
}

// All records and payloads are internally consistent. A later overwrite
// hides an incorrect intermediate value from a check of just the endpoints.
func TestProcessHistory(t *testing.T) {
	ctx := t.Context()
	s, writer, peer := nodes(t, 8)
	var commits []processCommit
	parent := "0"
	for i, value := range []string{"old", "bad", "tip"} {
		rev, err := writer.WriteContent(ctx, "/value", parent, strconv.Itoa(i), false, strings.NewReader(value), int64(len(value)))
		must(t, err)
		commits = append(commits, processCommit{rev, "value", value})
		parent = rev.ID
	}
	disk := s.Tree("/apps/demo")
	must(t, checkProcessHistory(ctx, peer, disk, nil, commits))
	commits[1].value = "new"
	want := "wrong entry /value at revision " + commits[1].rev.ID
	if err := checkProcessHistory(ctx, peer, disk, nil, commits); err == nil || err.Error() != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}
