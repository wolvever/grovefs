package store

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"testing"
)

type canceledStream struct {
	cancel context.CancelFunc
	reads  int
}

func (s *canceledStream) Read(p []byte) (int, error) {
	s.reads++
	if s.reads > 1 {
		return 0, errors.New("read after cancellation")
	}
	s.cancel()
	p[0] = 'a'
	return 1, nil
}

func TestDiskCancelDuringCopy(t *testing.T) {
	d := Disk(t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := &canceledStream{cancel: cancel}
	err := d.Put(ctx, "root/part", r, 2, "")
	if !errors.Is(err, context.Canceled) || r.reads != 1 {
		t.Fatalf("reads=%d err=%v", r.reads, err)
	}
	files, err := os.ReadDir(d.name("root"))
	if err != nil || len(files) != 0 {
		t.Fatalf("unexpected files %v, err=%v", files, err)
	}
}

func TestDiskReaderLength(t *testing.T) {
	d := Disk(t.TempDir())
	ctx := t.Context()
	for _, key := range []string{"root/view", "root/head"} {
		for _, size := range []int64{2, 4, 3} {
			r := bytes.NewReader([]byte("skipabc"))
			if _, err := r.Seek(4, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			err := d.Put(ctx, key, r, size, "")
			if size != 3 {
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("declared %d: %v", size, err)
				}
				if _, err := os.Stat(d.name(key)); !errors.Is(err, Missing) {
					t.Fatal("invalid length published", err)
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			got, _, err := Read(ctx, d, key)
			if err != nil || string(got) != "abc" {
				t.Fatal("incorrect remaining bytes", err)
			}
		}
	}
}

// Include file sync. Verify the last private file outside the timed loop.
func BenchmarkDiskStage(b *testing.B) {
	for _, test := range []struct {
		name string
		size int
	}{{"Metadata", 8 << 10}, {"Pack", 256 << 10}} {
		b.Run(test.name, func(b *testing.B) {
			d := Disk(b.TempDir())
			data := bytes.Repeat([]byte("abcdefgh"), test.size/8)
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			var w *DiskWrite
			for b.Loop() {
				w.Discard()
				var err error
				w, err = d.Stage("root/object", data)
				if err != nil {
					b.Fatal(err)
				}
			}
			defer w.Discard()
			got, err := os.ReadFile(w.temp)
			if err != nil || !bytes.Equal(got, data) {
				b.Fatal("staged data mismatch", err)
			}
		})
	}
}
