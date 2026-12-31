package server

import (
	"archive/zip"
	"bytes"
	"fmt"
	"math/rand/v2"
	"testing"
)

// BenchmarkReplaceZIP exercises a bulk overwrite of an existing disk root.
// Its eight MiB payload must span multiple metadata pages.
func BenchmarkReplaceZIP(b *testing.B) {
	const files = 2048
	_, c, reader := nodes(b, 2)
	ctx := b.Context()
	var archives [2]bytes.Buffer
	var sample [2][]byte
	rng := rand.New(rand.NewPCG(19, 71))
	for i := range archives {
		w := zip.NewWriter(&archives[i])
		for j := range files {
			body := make([]byte, 4096)
			for k := range body {
				body[k] = byte(rng.Uint32())
			}
			f, err := w.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("%04d.bin", j), Method: zip.Store})
			must(b, err)
			_, err = f.Write(body)
			must(b, err)
			if j == files-1 {
				sample[i] = body
			}
		}
		must(b, w.Close())
	}
	write := func(i int, base string) string {
		zipData := archives[i].Bytes()
		rev, err := c.WriteContent(ctx, "/app", base, "", true, bytes.NewReader(zipData), int64(len(zipData)))
		must(b, err)
		if rev.Parent != base || rev.ID == base {
			b.Fatal("unexpected revision")
		}
		return rev.ID
	}
	base := write(0, "0")
	for n := 1; b.Loop(); n++ {
		i := n % 2
		base = write(i, base)
		b.StopTimer()
		var got bytes.Buffer
		must(b, reader.Download(ctx, "/app/2047.bin", base, &got))
		if !bytes.Equal(got.Bytes(), sample[i]) {
			b.Fatal("wrong data in last page")
		}
		b.StartTimer()
	}
}
