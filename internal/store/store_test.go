package store

import (
	"bytes"
	"sync"
	"testing"

	g "github.com/wolvever/grovefs/sdk"
)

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
