package packfs

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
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
		if _, e := pack(b.Context(), "/", batch, io.Discard); e != nil {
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
	p, err := pack(t.Context(), "/", files, &large)
	if err != nil || len(large.data) == 0 || Hash(large.data) != p.Digest {
		t.Fatal("encoded content", err)
	}
	exact := packBuffer{left: p.Size}
	small := packBuffer{left: p.Size - 1}
	for _, buf := range []*packBuffer{&exact, &small} {
		q, e := pack(t.Context(), "/", files, buf)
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
	if _, err = pack(t.Context(), "/", files, io.Discard); err == nil {
		t.Fatal("file grew during planning")
	}
}

func TestPackOrderAndLimits(t *testing.T) {
	dir := t.TempDir()
	small := bytes.Repeat([]byte("func example() {}\n"), 300)
	large := bytes.Repeat([]byte("a"), SmallFile)
	for name, data := range map[string][]byte{"small": small, "large": large, "empty": nil} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var group []item
	for i := range 145 {
		name, data := "small", small
		switch {
		case i >= 64 && i < 69:
			name, data = "large", large
		case i%7 == 0:
			name, data = "empty", nil
		}
		group = append(group, item{local: filepath.Join(dir, name), File: File{Path: fmt.Sprintf("/src/f%03d", i), Size: int64(len(data)), Digest: Hash(data), Executable: i%2 == 0}})
	}
	var out bytes.Buffer
	first, err := pack(t.Context(), "/src", group, &out)
	if err != nil {
		t.Fatal(err)
	}
	again, err := pack(t.Context(), "/src", group, io.Discard)
	if err != nil || first.Digest != again.Digest || Hash(out.Bytes()) != first.Digest {
		t.Fatal("pack drift", err)
	}
	z, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
	if err != nil || len(z.File) != len(group) {
		t.Fatal("pack entries", err)
	}
	for i, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil || Hash(data) != group[i].Digest || "/src/"+f.Name != group[i].Path || (f.Mode()&0111 != 0) != group[i].Executable {
			t.Fatal(i, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := pack(ctx, "/src", group, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	group[30].Digest = Hash(nil)
	if _, err := pack(t.Context(), "/src", group, io.Discard); err == nil {
		t.Fatal("changed input accepted")
	}
}
