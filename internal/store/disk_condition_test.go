package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDiskHeadCondition(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "head")
	if err := checkHead(name, ""); err != nil {
		t.Fatal(err)
	}
	if err := checkHead(name, Hash(nil)); !errors.Is(err, Conflict) {
		t.Fatalf("missing head: %v", err)
	}
	for _, n := range []int{0, 1, 8191, 8192, 8193, 65537} {
		raw := bytes.Repeat([]byte("a"), n)
		if err := os.WriteFile(name, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if err := checkHead(name, Hash(raw)); err != nil {
			t.Fatalf("size %d: %v", n, err)
		}
		for _, tag := range []string{"", Hash(append(raw, 'b'))} {
			if err := checkHead(name, tag); !errors.Is(err, Conflict) {
				t.Fatalf("accepted wrong head at size %d: %v", n, err)
			}
		}
	}
	// Equal lengths and prefixes must not hide a changed final byte.
	raw := append(bytes.Repeat([]byte("a"), 65536), 'z')
	if err := checkHead(name, Hash(raw)); !errors.Is(err, Conflict) {
		t.Fatalf("changed suffix: %v", err)
	}
	if err := checkHead(dir, ""); err == nil || errors.Is(err, Conflict) {
		t.Fatalf("read failure: %v", err)
	}
}

func BenchmarkDiskHeadCondition(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{
		{"Short", 512},
		{"Recent", 6442},
		{"Large", 128 << 10},
	} {
		b.Run(tc.name, func(b *testing.B) {
			raw := bytes.Repeat([]byte("a"), tc.size)
			name := filepath.Join(b.TempDir(), "head")
			if err := os.WriteFile(name, raw, 0600); err != nil {
				b.Fatal(err)
			}
			tag := Hash(raw)
			b.ReportAllocs()
			for b.Loop() {
				if err := checkHead(name, tag); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
