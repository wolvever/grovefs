package server

import (
	"bytes"
	"encoding/json"
	"math/rand"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

// PACKFS_REUSE_BENCH=1 go test -v -run TestReuseCost -count=1 ./server
// Each fresh root receives an exact copy and a one-byte edit in one upload.
func TestReuseCost(t *testing.T) {
	if os.Getenv("PACKFS_REUSE_BENCH") != "1" {
		t.Skip("set PACKFS_REUSE_BENCH=1")
	}
	source := t.TempDir()
	data := make([]byte, 8<<20)
	_, err := rand.New(rand.NewSource(71)).Read(data)
	must(t, err)
	changed := bytes.Clone(data)
	changed[len(changed)-1] ^= 1
	files := map[string][]byte{"a": data, "b": data, "c": changed}
	for name, content := range files {
		must(t, os.WriteFile(filepath.Join(source, name), content, 0600))
	}
	modes := []string{"none", "files", "chunks", "both"}
	for round := range 4 {
		for pos := range modes {
			i := (round + pos) % len(modes)
			t.Run(modes[i], func(t *testing.T) {
				root := t.TempDir()
				s := Server{DB: store.Disk(root), Token: packfs.Token(), Prefix: "bench", ReuseChunks: i&2 != 0}
				h := httptest.NewServer(s)
				defer h.Close()
				c, e := packfs.New(h.URL, s.Token, "/project")
				must(t, e)
				start := time.Now()
				plan, e := c.Sync(t.Context(), source, "/", packfs.Options{ReuseFiles: i&1 != 0})
				elapsed := time.Since(start)
				must(t, e)
				if plan.Reused != i&1 || plan.Sent != int64((len(files)-plan.Reused)*len(data)) {
					t.Fatal(plan)
				}
				var stored int64
				must(t, filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
					if err == nil && info.Mode().IsRegular() {
						stored += info.Size()
					}
					return err
				}))
				dest := t.TempDir()
				_, e = c.Sync(t.Context(), dest, "/", packfs.Options{Pull: true, Revision: plan.Revision})
				must(t, e)
				for name, want := range files {
					got, e := os.ReadFile(filepath.Join(dest, name))
					must(t, e)
					if !bytes.Equal(want, got) {
						t.Fatal("checkout mismatch", name)
					}
				}
				row, e := json.Marshal(map[string]any{"mode": modes[i], "round": round + 1, "position": pos + 1, "sync_us": elapsed.Microseconds(), "sent": plan.Sent, "stored": stored, "verified": true})
				must(t, e)
				t.Logf("reuse %s", row)
			})
		}
	}
}
