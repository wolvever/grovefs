package server

import (
	"encoding/binary"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

// Measure both sides of the loopback transfer. Exclude fixture and edit time.
func processCPU(b *testing.B) int64 {
	b.Helper()
	var u syscall.Rusage
	if e := syscall.Getrusage(syscall.RUSAGE_SELF, &u); e != nil {
		b.Fatal(e)
	}
	return u.Utime.Nano() + u.Stime.Nano()
}

func BenchmarkChunkClient(b *testing.B) {
	input := os.Getenv("PACKFS_BENCH_FILE")
	if input == "" {
		b.Skip("set PACKFS_BENCH_FILE to the Codex TAR")
	}
	raw, e := os.ReadFile(input)
	must(b, e)
	if int64(len(raw)) <= packfs.SmallFile || int64(len(raw)) > packfs.MaxChunkFile {
		b.Fatal("input must fit the chunked file size range")
	}
	for _, op := range []string{"First", "Edit"} {
		b.Run(op, func(b *testing.B) {
			s := Server{DB: store.Disk(b.TempDir()), Prefix: "bench", Token: packfs.Token(), Cache: tree.NewCache(64 << 20)}
			h := httptest.NewServer(s)
			defer h.Close()
			dir := b.TempDir()
			name := filepath.Join(dir, "source.tar")
			must(b, os.WriteFile(name, raw, 0600))

			client := func(n int) *packfs.Client {
				c, e := packfs.New(h.URL, s.Token, fmt.Sprintf("/repo%d", n))
				must(b, e)
				return c
			}
			var c *packfs.Client
			opts := packfs.Options{ChunkFiles: true, CacheDir: b.TempDir()}
			if op == "Edit" {
				c = client(0)
				p, e := c.Sync(b.Context(), dir, "/", opts)
				must(b, e)
				opts.Base = p.Revision
			}

			var running, sent int64
			n := 0
			for b.Loop() {
				b.StopTimer()
				n++
				if op == "First" {
					c = client(n)
				} else {
					f, e := os.OpenFile(name, os.O_WRONLY, 0600)
					must(b, e)
					data := make([]byte, 65536)
					for k := range len(data) / 8 {
						binary.LittleEndian.PutUint64(data[k*8:], uint64(k+n*8192)*0x66eb8273b491364f)
					}
					_, e = f.WriteAt(data, int64(104729*n)%int64(len(raw)-len(data)+1))
					must(b, e)
					must(b, f.Close())
				}
				t := processCPU(b)
				b.StartTimer()
				p, e := c.Sync(b.Context(), dir, "/", opts)
				b.StopTimer()
				running += processCPU(b) - t
				must(b, e)
				if (op == "First" && p.Added != 2) || (op == "Edit" && p.Added != 1) || p.Revision == opts.Base {
					b.Fatal(p)
				}
				sent += p.Sent
				if op == "Edit" {
					opts.Base = p.Revision
				}
				b.StartTimer()
			}
			b.ReportMetric(float64(running)/1e6/float64(b.N), "cpu_ms")
			b.ReportMetric(float64(sent)/float64(b.N), "sent")
		})
	}
}
