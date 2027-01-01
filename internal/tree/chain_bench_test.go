package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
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
func chainExport(t *testing.T, tr Tree, id string, want map[string]string) chainCost {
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
	for _, f := range z.File {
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
	return cost
}

// Store fixed-size members so manual compaction combines small packs
// rather than rewriting a single high-overhead tiny archive.
func chainZIP(t *testing.T, want map[string]string, first, last int) []byte {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for i := first; i <= last; i++ {
		name := fmt.Sprintf("file-%04d", i)
		data := bytes.Repeat([]byte(fmt.Sprintf("%04d%04d", i, first)), 128)
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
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
func chainSnapshot(t *testing.T, tr Tree) (Tree, int64, int) {
	m := tr.DB.(*chainMeter)
	clone := chainDB()
	var size int64
	var objects int
	ctx := t.Context()
	ok(t, m.SimStore.Walk(ctx, "", func(key string, _ time.Time) error {
		raw, _ := m.SaveHeadBytes(key)
		if key != chainSource {
			size += int64(len(raw))
			objects++
		}
		return store.Save(ctx, clone.SimStore, key, raw, "")
	}))
	clone.take(0)
	tr.DB, tr.SourceDB, tr.Cache = clone, clone, NewCache(64<<20)
	return tr, size, objects
}

// Compile this test unchanged on each revision. Run one binary at a time
// with PACKFS_CHAIN=baseline or candidate, PACKFS_PAIR and PACKFS_POSITION.
// Edit counters cover only the interval since the previous checkpoint.
func TestReplayChainCost(t *testing.T) {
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
	source := chainZIP(t, want, 0, 1000)
	sum := api.Hash(source)
	ok(t, store.Save(ctx, db, chainSource, source, ""))
	tr := Tree{Root: "bench/" + api.Hash([]byte("/app")), DB: db, SourceDB: db, SourceZIPs: map[string]string{sum: chainSource}, Recoverable: true, Keep: 4096, GroupPages: true, Cache: NewCache(64 << 20)}
	rev, err := tr.LinkZIP(ctx, "0", sum)
	ok(t, err)
	tr.Recoverable = false
	db.take(0)
	from := 0
	var elapsed time.Duration
	for i := 1; i <= 1000; i++ {
		patch := chainZIP(t, want, i, i)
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
		cold := chainExport(t, tr, rev.ID, want)
		if cold.PackGets < 1 || variant == "baseline" && cold.PackGets != int64(i) || variant == "candidate" && cold.PackGets >= int64(i) {
			t.Fatal("unexpected packing mode", variant, i, cold)
		}
		snapshot, size, count := chainSnapshot(t, tr)
		start = time.Now()
		compact, err := snapshot.Compact(ctx, api.PackLimit)
		manual := snapshot.DB.(*chainMeter).take(time.Since(start))
		ok(t, err)
		after := chainExport(t, snapshot, compact.Revision, want)
		if compact.Revision == rev.ID || compact.Repacked == 0 || after.PackGets >= cold.PackGets {
			t.Fatal("manual compaction did not reduce reads", compact, after)
		}
		history, err := snapshot.History(ctx)
		ok(t, err)
		if len(history) != i+2 || history[0].Parent != rev.ID {
			t.Fatal("unexpected history")
		}
		fmt.Println(string(JSON(map[string]any{
			"variant": variant, "pair": pair, "position": position, "sha256": hash, "sourceSHA256": sum,
			"from": from, "edits": i, "edit": edits, "cold": cold, "storedBytes": size, "objects": count,
			"compact": manual, "repacked": compact.Repacked, "after": after, "verified": true,
		})))
		from, elapsed = i, 0
	}
}
