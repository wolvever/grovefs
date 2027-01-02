package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

type releaseProbe struct {
	store.Store
	reads, size int64
}

func (p *releaseProbe) Get(ctx context.Context, key string, start, n int64) (io.ReadCloser, string, error) {
	if strings.Contains(key, "/uploads/") && !blocked(key) {
		p.reads++
		p.size += n
	}
	return p.Store.Get(ctx, key, start, n)
}

// Interleave physical members across four metadata pages. Their ranges
// overlap almost completely even though their path intervals are disjoint.
func snapshotPages(tb testing.TB, layout string) (*Tx, *releaseProbe, int64) {
	tb.Helper()
	var input bytes.Buffer
	z := zip.NewWriter(&input)
	pages := 4
	if layout == "One" {
		pages = 1
	}
	for i := range pages * pageSize {
		j := i
		if layout == "Interleaved" {
			j = i%pages*pageSize + i/pages
		}
		w, err := z.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("f%05d", j), Method: zip.Store})
		if err != nil {
			tb.Fatal(err)
		}
		if _, err := fmt.Fprintf(w, "file %08d", j); err != nil {
			tb.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		tb.Fatal(err)
	}
	size := int64(input.Len())
	probe := &releaseProbe{Store: store.NewSimStore(47)}
	tr := Tree{DB: probe, Root: "app", GroupPages: true}
	rev, err := tr.WriteContent(tb.Context(), "/", "0", "seed", true, bytes.NewReader(input.Bytes()))
	if err != nil {
		tb.Fatal(err)
	}
	x, err := tr.Open(tb.Context(), rev.ID)
	if err != nil || len(x.Pages) != pages {
		tb.Fatal("unexpected page layout", err)
	}
	probe.reads, probe.size = 0, 0
	return x, probe, size
}

func TestReleaseWindows(t *testing.T) {
	for _, layout := range []string{"One", "Ordered", "Interleaved"} {
		x, probe, limit := snapshotPages(t, layout)
		var out bytes.Buffer
		ok(t, x.WriteSnapshot(&out))
		t.Logf("%s reads=%d bytes=%d sha256=%s", layout, probe.reads, probe.size, api.Hash(out.Bytes()))
		if probe.reads != 1 || probe.size > limit {
			t.Error("excess release reads", probe.reads, probe.size)
		}
		// A changed byte anywhere in the combined read must fail.
		v, err := x.Lookup("/f00500")
		ok(t, err)
		s := v.Data[0]
		raw, tag, err := store.Read(t.Context(), probe.Store, x.Key(s.Key))
		ok(t, err)
		raw[s.Offset] ^= 1
		ok(t, store.Save(t.Context(), probe.Store, x.Key(s.Key), raw, tag))
		if err = x.WriteSnapshot(io.Discard); err == nil || !strings.Contains(err.Error(), v.Path) {
			t.Fatal("accepted changed member", err)
		}
	}
}

func BenchmarkReleaseWindows(b *testing.B) {
	for _, layout := range []string{"One", "Ordered", "Interleaved"} {
		b.Run(layout, func(b *testing.B) {
			x, probe, _ := snapshotPages(b, layout)
			for b.Loop() {
				if err := x.WriteSnapshot(io.Discard); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(probe.reads)/float64(b.N), "GET/op")
			b.ReportMetric(float64(probe.size)/float64(b.N), "bodyB/op")
		})
	}
}
