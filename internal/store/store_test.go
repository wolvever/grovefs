package store

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	g "github.com/wolvever/packfs/sdk"
)

func TestWholeCRCMetadata(t *testing.T) {
	// The IEEE CRC32 of "123456789" is 0xcbf43926.
	const sum uint32 = 0xcbf43926
	for _, tc := range []struct {
		name, kind, crc, length string
		ok, bad                 bool
	}{
		{"whole", "FULL_OBJECT", "y/Q5Jg==", "9", true, false},
		{"composite", "COMPOSITE", "y/Q5Jg==", "9", false, false},
		{"no-type", "", "y/Q5Jg==", "9", false, false},
		{"missing", "FULL_OBJECT", "", "9", false, false},
		{"wrong", "FULL_OBJECT", "AAAAAA==", "9", false, true},
		{"size", "FULL_OBJECT", "y/Q5Jg==", "10", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "HEAD" || r.Header.Get("X-Amz-Checksum-Mode") != "ENABLED" {
					t.Error("expected checksum HEAD")
				}
				w.Header().Set("Content-Length", tc.length)
				w.Header().Set("X-Amz-Checksum-Type", tc.kind)
				w.Header().Set("X-Amz-Checksum-Crc32", tc.crc)
			}))
			defer h.Close()
			s := NewS3("example", "us-west-2", h.URL, "test", "test")
			ok, e := s.CheckCRC32(t.Context(), "test", 9, sum)
			if ok != tc.ok || tc.bad && !errors.Is(e, g.Invalid) || !tc.bad && e != nil {
				t.Fatalf("checked=%v error=%v", ok, e)
			}
		})
	}
}
func TestReplaceWhileReading(t *testing.T) {
	db := Disk(t.TempDir())
	const key = "project/head"
	ctx := t.Context()
	payload := make([]byte, 128<<10)
	if e := Save(ctx, db, key, payload, ""); e != nil {
		t.Fatal(e)
	}
	var readers sync.WaitGroup
	defer readers.Wait()
	for range 4 {
		readers.Go(func() {
			for range 12 {
				b, tag, e := Read(ctx, db, key)
				if e != nil || len(b) != len(payload) || tag != g.Hash(b) || bytes.Count(b, b[:1]) != len(b) {
					t.Errorf("incomplete head read: %v", e)
					return
				}
			}
		})
	}
	tag := g.Hash(payload)
	for i := 1; i <= 8; i++ {
		next := bytes.Repeat([]byte{byte(i)}, len(payload))
		if e := Save(ctx, db, key, next, tag); e != nil {
			t.Fatal(e)
		}
		tag = g.Hash(next)
	}
}
