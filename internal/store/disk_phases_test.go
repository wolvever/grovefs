package store

import (
	"bytes"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// Measure each durability step with fresh data or a new directory entry.
// File preparation, publication and cleanup stay outside the sync timers.
func BenchmarkDiskPhases(b *testing.B) {
	data := bytes.Repeat([]byte("abcdefgh"), 1<<10)
	const head = "root/head"
	for _, tc := range []struct{ name, key string }{
		{"Head", head},
		{"Page", "root/pages/one"},
	} {
		b.Run("FileSync/"+tc.name, func(b *testing.B) {
			dir := b.TempDir()
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				f, err := os.CreateTemp(dir, ".write-")
				if err != nil {
					b.Fatal(err)
				}
				if _, err := f.Write(data); err != nil {
					f.Close()
					b.Fatal(err)
				}
				b.StartTimer()
				if tc.key == head {
					err = f.Sync()
				} else {
					err = syncBeforeFlush(f)
				}
				b.StopTimer()
				if closeErr := f.Close(); err == nil {
					err = closeErr
				}
				if err != nil {
					b.Fatal(err)
				}
				if err := os.Remove(f.Name()); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
		})
		b.Run("ParentSync/"+tc.name, func(b *testing.B) {
			if runtime.GOOS == "windows" {
				b.Skip("syncParents skips directory sync on Windows")
			}
			d := Disk(b.TempDir())
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				w, err := d.Stage(tc.key, data)
				if err != nil {
					b.Fatal(err)
				}
				if w.head {
					err = os.Rename(w.temp, w.path)
				} else {
					err = os.Link(w.temp, w.path)
				}
				if err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				err = syncParents(w.root, w.path)
				b.StopTimer()
				if err != nil {
					b.Fatal(err)
				}
				if !w.head {
					w.Discard()
					if err := os.Remove(w.path); err != nil {
						b.Fatal(err)
					}
				}
				b.StartTimer()
			}
		})
	}
	for _, mode := range []string{"Serial", "Contended"} {
		b.Run("LockHead/"+mode, func(b *testing.B) {
			ctx := b.Context()
			d := Disk(b.TempDir())
			if _, err := CreateHead(ctx, d, head, data); err != nil {
				b.Fatal(err)
			}
			name := d.name(head)
			var wait atomic.Int64
			run := func(next func() bool) {
				var elapsed time.Duration
				for next() {
					start := time.Now()
					l, err := lockHead(ctx, name)
					elapsed += time.Since(start)
					if err != nil {
						b.Error(err)
						return
					}
					if err := l.Unlock(); err != nil {
						b.Error(err)
						return
					}
				}
				wait.Add(int64(elapsed))
			}
			b.ReportAllocs()
			b.ResetTimer()
			if mode == "Serial" {
				run(b.Loop)
			} else {
				// Keep at least two contenders even with GOMAXPROCS=1.
				b.SetParallelism(2)
				b.RunParallel(func(pb *testing.PB) { run(pb.Next) })
			}
			b.StopTimer()
			b.ReportMetric(float64(wait.Load())/float64(b.N), "ns/acquire")
		})
	}
	b.Run("ReadHeadWarm", func(b *testing.B) {
		ctx := b.Context()
		d := Disk(b.TempDir())
		tag, err := CreateHead(ctx, d, head, data)
		if err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.SetBytes(int64(len(data)))
		var got []byte
		var match, digest string
		for b.Loop() {
			got, match, digest, err = ReadHead(ctx, d, head)
			if err != nil {
				b.Fatal(err)
			}
		}
		if !bytes.Equal(got, data) || match != tag || digest != tag {
			b.Fatal("head data or tag changed")
		}
	})
}
