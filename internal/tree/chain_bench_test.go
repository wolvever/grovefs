package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

const chainSource = "source_code/projects/app/v1.zip"

type chainMeter struct {
	*recoveryMeter
	packs, sources atomic.Int64
}

func (m *chainMeter) Get(ctx context.Context, k string, off, n int64) (io.ReadCloser, string, error) {
	if strings.Contains(k, "/uploads/") {
		m.packs.Add(1)
	}
	if k == chainSource {
		m.sources.Add(1)
	}
	return m.recoveryMeter.Get(ctx, k, off, n)
}

type chainCost struct {
	NS         int64 `json:"ns"`
	Gets       int64 `json:"gets"`
	PackGets   int64 `json:"packGets"`
	SourceGets int64 `json:"sourceGets"`
	Puts       int64 `json:"puts"`
	Lists      int64 `json:"lists"`
	Read       int64 `json:"readBytes"`
	Written    int64 `json:"writtenBytes"`
}

func (m *chainMeter) take(elapsed time.Duration) chainCost {
	c := chainCost{elapsed.Nanoseconds(), m.Gets, m.packs.Swap(0), m.sources.Swap(0), m.Puts, m.lists.Swap(0), m.read.Swap(0), m.written.Swap(0)}
	m.Gets, m.Puts = 0, 0
	return c
}

// Open a pinned revision in a new process cache. Verify every exported
// member independently, after the timer and store counters have stopped.
func chainExport(t *testing.T, tr Tree, id string, want map[string]string) (chainCost, int) {
	t.Helper()
	tr.Cache = NewCache(64 << 20)
	var b bytes.Buffer
	start := time.Now()
	x, err := tr.Open(t.Context(), id)
	ok(t, err)
	write, _, err := x.PrepareDirectory("/", false)
	ok(t, err)
	ok(t, write(&b))
	cost := tr.DB.(*chainMeter).take(time.Since(start))
	if cost.Puts != 0 || cost.Lists != 0 || cost.SourceGets != 1 || !x.Head.Replay {
		t.Fatal("unexpected cold export", cost)
	}
	z, err := zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	ok(t, err)
	seen := make(map[string]bool)
	// The linked ZIP is stored. WriteZIP preserves each segment's method.
	deflated := 0
	for _, f := range z.File {
		if f.Method == zip.Deflate {
			deflated++
		}
		r, err := f.Open()
		ok(t, err)
		data, err := io.ReadAll(r)
		ok(t, err)
		ok(t, r.Close())
		if seen[f.Name] || api.Hash(data) != want[f.Name] {
			t.Fatal("duplicate or damaged export", f.Name)
		}
		seen[f.Name] = true
	}
	if len(seen) != len(want) {
		t.Fatal("incomplete export")
	}
	return cost, deflated
}

// The linked source and default edits use fixed-size stored members.
// The controls change only the incremental ZIPs.
func chainZIP(t *testing.T, want map[string]string, first, last int, workload string, files [][]byte) []byte {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for i := first; i <= last; i++ {
		name := fmt.Sprintf("file-%04d", i)
		data := bytes.Repeat([]byte(fmt.Sprintf("%04d%04d", i, first)), 128)
		method := uint16(zip.Store)
		switch workload {
		case "client-go":
			data = files[i-1]
		case "hot":
			name = "file-0001"
		case "random":
			r := rand.NewChaCha8([32]byte{byte(i), byte(i >> 8)})
			_, err := r.Read(data)
			ok(t, err)
		case "deflate":
			method = zip.Deflate
		}
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		ok(t, err)
		_, err = w.Write(data)
		ok(t, err)
		want[name] = api.Hash(data)
	}
	ok(t, z.Close())
	return buf.Bytes()
}

func chainDB() *chainMeter {
	return &chainMeter{recoveryMeter: &recoveryMeter{SimStore: store.NewSimStore(47)}}
}

// Clone the store outside timing so manual maintenance cannot change the
// writer's cache, retained history or next edit. Count private objects only.
func chainSnapshot(t *testing.T, tr Tree, manual bool) (Tree, int64, int64, int) {
	m := tr.DB.(*chainMeter)
	var clone *chainMeter
	if manual {
		clone = chainDB()
	}
	var size, uploads int64
	var objects int
	ctx := t.Context()
	ok(t, m.SimStore.Walk(ctx, "", func(key string, _ time.Time) error {
		raw, _ := m.SaveHeadBytes(key)
		if key != chainSource {
			size += int64(len(raw))
			objects++
			if strings.Contains(key, "/uploads/") {
				uploads += int64(len(raw))
			}
		}
		if !manual {
			return nil
		}
		return store.Save(ctx, clone.SimStore, key, raw, "")
	}))
	if manual {
		clone.take(0)
		tr.DB, tr.SourceDB, tr.Cache = clone, clone, NewCache(64<<20)
	}
	return tr, size, uploads, objects
}

// Compile this test unchanged on each revision. Run one binary at a time
// with PACKFS_CHAIN=baseline or candidate, PACKFS_PAIR and PACKFS_POSITION.
// Edit counters cover only the interval since the previous checkpoint.
func TestReplayChainCost(t *testing.T) {
	runChain(t, "", 1)
}

// Switch writers between commits. Each writer keeps only its own cache.
// Restart discards it on every edit. Other controls reuse one writer.
func TestWriterRotationCost(t *testing.T) {
	workload := os.Getenv("PACKFS_WRITERS")
	writers := 1
	switch workload {
	case "":
		t.Skip("opt in with PACKFS_WRITERS")
	case "1", "2", "4", "8":
		writers, _ = strconv.Atoi(workload)
	case "restart", "hot", "random", "deflate", "client-go":
	default:
		t.Fatal("unknown writer workload")
	}
	runChain(t, workload, writers)
}

func runChain(t *testing.T, workload string, writers int) {
	variant := os.Getenv("PACKFS_CHAIN")
	if variant == "" {
		t.Skip("opt in with PACKFS_CHAIN")
	}
	pair, err := strconv.Atoi(os.Getenv("PACKFS_PAIR"))
	ok(t, err)
	position, err := strconv.Atoi(os.Getenv("PACKFS_POSITION"))
	ok(t, err)
	if variant != "baseline" && variant != "candidate" || pair < 1 || position < 0 || position > 1 {
		t.Fatal("invalid trial")
	}
	exe, err := os.Executable()
	ok(t, err)
	binary, err := os.ReadFile(exe)
	ok(t, err)
	hash := api.Hash(binary)

	ctx := t.Context()
	db := chainDB()
	want := make(map[string]string)
	var files [][]byte
	if workload == "client-go" {
		ok(t, json.NewDecoder(os.Stdin).Decode(&files))
		if len(files) != 1000 {
			t.Fatal("expected 1000 source files")
		}
	}
	source := chainZIP(t, want, 0, 1000, "", nil)
	sum := api.Hash(source)
	ok(t, store.Save(ctx, db, chainSource, source, ""))
	tr := Tree{Root: "bench/" + api.Hash([]byte("/app")), DB: db, SourceDB: db, SourceZIPs: map[string]string{sum: chainSource}, Recoverable: true, Keep: 4096, GroupPages: true, Cache: NewCache(64 << 20)}
	rev, err := tr.LinkZIP(ctx, "0", sum)
	ok(t, err)
	tr.Recoverable = false
	db.take(0)
	cache := make([]*Cache, writers)
	cache[0] = tr.Cache
	for i := 1; i < writers; i++ {
		cache[i] = NewCache(64 << 20)
	}
	input := sha256.New()
	inputBytes := 0
	from := 0
	var elapsed time.Duration
	for i := 1; i <= 1000; i++ {
		tr.Cache = cache[(i-1)%writers]
		if workload == "restart" {
			tr.Cache = NewCache(64 << 20)
		}
		patch := chainZIP(t, want, i, i, workload, files)
		if workload != "" {
			input.Write(patch)
			inputBytes += len(patch)
		}
		parent := rev.ID
		token := strconv.Itoa(i)
		digest := api.Hash(patch)
		start := time.Now()
		rev, err = tr.MergeZIP(ctx, "/", parent, token, bytes.NewReader(patch), digest)
		elapsed += time.Since(start)
		ok(t, err)
		if rev.Parent != parent || rev.ID == parent {
			t.Fatal("wrong parent", i)
		}
		if i != 100 && i != 500 && i != 1000 {
			continue
		}
		edits := db.take(elapsed)
		if edits.PackGets != 0 || edits.SourceGets != 0 || edits.Lists != 0 {
			t.Fatal("unexpected edit reads", edits)
		}
		cold, deflated := chainExport(t, tr, rev.ID, want)
		unpacked := workload == "restart" || workload == "" && variant == "baseline"
		if cold.PackGets < 1 || cold.PackGets > int64(i) || (cold.PackGets == int64(i)) != unpacked ||
			workload == "hot" && cold.PackGets != 1 {
			t.Fatal("unexpected packing mode", variant, workload, i, cold)
		}
		manualCheck := workload == "" || workload == "1" || workload == "deflate" || workload == "restart"
		snapshot, size, uploads, count := chainSnapshot(t, tr, manualCheck)
		row := map[string]any{
			"variant": variant, "pair": pair, "position": position, "sha256": hash, "sourceSHA256": sum,
			"from": from, "edits": i, "edit": edits, "cold": cold, "storedBytes": size, "objects": count, "verified": true,
		}
		if workload != "" {
			row["workload"], row["deflated"] = workload, deflated
			row["uploadBytes"], row["metadataBytes"] = uploads, size-uploads
			row["inputBytes"], row["patchesSHA256"] = inputBytes, fmt.Sprintf("%x", input.Sum(nil))
		}
		if manualCheck {
			start = time.Now()
			compact, err := snapshot.Compact(ctx, api.PackLimit)
			manual := snapshot.DB.(*chainMeter).take(time.Since(start))
			ok(t, err)
			after, _ := chainExport(t, snapshot, compact.Revision, want)
			if compact.Revision == rev.ID || compact.Repacked == 0 || after.PackGets > cold.PackGets || variant == "candidate" && after.PackGets != 1 {
				t.Fatal("manual compaction did not reduce reads", compact, after)
			}
			history, err := snapshot.History(ctx)
			ok(t, err)
			if len(history) != i+2 || history[0].Parent != rev.ID {
				t.Fatal("unexpected history")
			}
			row["compact"], row["repacked"], row["after"] = manual, compact.Repacked, after
		}
		fmt.Println(string(JSON(row)))
		from, elapsed = i, 0
	}
}
