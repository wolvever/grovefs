package packfs

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// Repeat the same input bytes to keep the OS page cache warm. The ZIP
// contains different names and goes through normal checksum validation.
func BenchmarkPack(b *testing.B) {
	name := filepath.Join(b.TempDir(), "input")
	data := bytes.Repeat([]byte("fn sample() {} // comment\n"), 256)
	if e := os.WriteFile(name, data, 0600); e != nil {
		b.Fatal(e)
	}
	var batch []item
	for i := range 128 {
		batch = append(batch, item{File: File{Path: fmt.Sprintf("/file%d", i), Size: int64(len(data)), Digest: Hash(data)}, local: name})
	}
	b.SetBytes(int64(len(batch) * len(data)))
	for b.Loop() {
		if _, e := pack("/", batch, io.Discard); e != nil {
			b.Fatal(e)
		}
	}
}

func TestEncodedPackBudget(t *testing.T) {
	name := filepath.Join(t.TempDir(), "source")
	data := bytes.Repeat([]byte("source contents"), 8192)
	if e := os.WriteFile(name, data, 0600); e != nil {
		t.Fatal(e)
	}
	files := []item{{local: name, File: File{Path: "/a", Digest: Hash(data), Size: int64(len(data))}}}
	large := packBuffer{left: 4096}
	p, err := pack("/", files, &large)
	if err != nil || len(large.data) == 0 || Hash(large.data) != p.Digest {
		t.Fatal("encoded content", err)
	}
	exact := packBuffer{left: p.Size}
	small := packBuffer{left: p.Size - 1}
	for _, buf := range []*packBuffer{&exact, &small} {
		q, e := pack("/", files, buf)
		if e != nil || q.Digest != p.Digest {
			t.Fatal("cache changed transfer", e)
		}
	}
	if !bytes.Equal(exact.data, large.data) || small.data != nil {
		t.Fatal("incorrect byte budget")
	}
	if err = os.WriteFile(name, append(data, 'x'), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = pack("/", files, io.Discard); err == nil {
		t.Fatal("file grew during planning")
	}
}
