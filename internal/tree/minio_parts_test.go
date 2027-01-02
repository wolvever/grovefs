package tree

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

// Use independent clients against the loopback store. An unfinished
// upload must stay out of ordinary reads and object listings.
func TestMinIOMultipartConsistency(t *testing.T) {
	ctx := t.Context()
	writer := localMinIO(t)
	reader := otherMinIOClient(t, writer)
	client := writer.Client.Options().HTTPClient.(*http.Client)
	const key = "workspace/data"
	hidden := func() {
		t.Helper()
		if _, _, err := store.Read(ctx, reader, key); !errors.Is(err, store.Missing) {
			t.Fatal("unfinished upload readable", err)
		}
		ok(t, reader.Walk(ctx, key, func(string, time.Time) error { return errors.New("unfinished upload listed") }))
	}
	upload := func(id string, part int, data []byte) store.UploadPart {
		t.Helper()
		signed, err := writer.SignPart(ctx, key, id, part, int64(len(data)))
		if err != nil {
			t.Fatal("cannot sign part")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, signed.URL, bytes.NewReader(data))
		if err != nil {
			t.Fatal("invalid signed part")
		}
		for k, v := range signed.Headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal("cannot send part")
		}
		ok(t, resp.Body.Close())
		tag := resp.Header.Get("ETag")
		if resp.StatusCode != http.StatusOK || tag == "" {
			t.Fatal("missing part receipt", resp.StatusCode)
		}
		return store.UploadPart{ETag: tag, Size: int64(len(data))}
	}

	id, err := writer.Start(ctx, key)
	ok(t, err)
	old := upload(id, 1, []byte("old"))
	hidden()
	ok(t, reader.Abort(ctx, key, id))
	hidden()

	next, err := reader.Start(ctx, key)
	ok(t, err)
	if next == id {
		t.Fatal("reused aborted upload")
	}
	stale := upload(next, 2, []byte("bad"))
	parts := []store.UploadPart{{Size: 5 << 20}, stale}
	if !errors.Is(writer.Complete(ctx, key, next, parts), store.Invalid) {
		t.Fatal("accepted missing first part")
	}
	hidden()
	// Copy from inside a larger object. Neither sentinel byte may leak.
	data := bytes.Repeat([]byte("abcd"), 5<<18)
	src := append([]byte{'['}, data...)
	src = append(src, ']')
	const source = "source/object"
	ok(t, store.Save(ctx, writer, source, src, ""))
	parts[0].ETag, err = reader.CopyPart(ctx, key, next, 1, store.Part{Key: source, Off: 1, Size: int64(len(data))})
	ok(t, err)
	tail := []byte("new")
	fresh := upload(next, 2, tail)
	if fresh.ETag == stale.ETag {
		t.Fatal("replacement kept old ETag")
	}
	if err = reader.Complete(ctx, key, next, parts); !errors.Is(err, store.Invalid) {
		t.Fatal("accepted replaced part", err)
	}
	// Listing fallback must respect a known receipt for the other part.
	listed := []store.UploadPart{{Size: parts[0].Size}, stale}
	if err = writer.Complete(ctx, key, next, listed); !errors.Is(err, store.Invalid) {
		t.Fatal("listing replaced a known receipt", err)
	}
	if err = writer.Complete(ctx, key, id, []store.UploadPart{old}); !errors.Is(err, store.Missing) {
		t.Fatal("expected an aborted upload to be absent", err)
	}
	// A late completion must not replace a published object.
	late, err := writer.Start(ctx, key)
	ok(t, err)
	other := upload(late, 1, []byte("late"))
	hidden()
	parts[1] = fresh
	ok(t, writer.Complete(ctx, key, next, parts))
	if err = reader.Complete(ctx, key, late, []store.UploadPart{other}); !errors.Is(err, store.Conflict) {
		t.Fatal("late completion did not conflict", err)
	}
	ok(t, writer.Abort(ctx, key, late))
	want := append(data, tail...)
	got, _, err := store.Read(ctx, reader, key)
	ok(t, err)
	if len(got) != len(want) || sha256.Sum256(got) != sha256.Sum256(want) {
		t.Fatal("wrong completed object")
	}
	offset := int64(len(data) - 2)
	r, _, err := reader.Get(ctx, key, offset, 4)
	ok(t, err)
	span, err := io.ReadAll(r)
	ok(t, finishRead(r, err))
	if !bytes.Equal(span, want[offset:offset+4]) {
		t.Fatal("wrong cross-part range")
	}
	count := 0
	ok(t, reader.WalkSizes(ctx, key, func(k string, _ time.Time, n int64) error {
		if k != key || n != int64(len(want)) {
			return errors.New("wrong completed listing")
		}
		count++
		return nil
	}))
	if count != 1 {
		t.Fatal("expected one completed object")
	}
}

// Both upload IDs are complete before either client can publish. Aborting
// the loser must not affect the winner at the same destination.
func TestMinIOConcurrentCompletion(t *testing.T) {
	ctx := t.Context()
	a := localMinIO(t)
	nodes := []*store.S3{a, otherMinIOClient(t, a)}
	const key = "workspace/winner"
	var ids [2]string
	var parts [2]store.UploadPart
	values := []string{"left", "right"}
	for i, data := range values {
		ok(t, store.Save(ctx, a, data, []byte(data), ""))
		var err error
		ids[i], err = nodes[i].Start(ctx, key)
		ok(t, err)
		part := store.Part{Key: data, Size: int64(len(data))}
		parts[i].Size = part.Size
		parts[i].ETag, err = nodes[i].CopyPart(ctx, key, ids[i], 1, part)
		ok(t, err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	var results [2]error
	for i, node := range nodes {
		wg.Go(func() {
			<-start
			results[i] = node.Complete(ctx, key, ids[i], []store.UploadPart{parts[i]})
		})
	}
	close(start)
	wg.Wait()
	win := 0
	if results[0] != nil {
		win = 1
	}
	if results[win] != nil || !errors.Is(results[1-win], store.Conflict) {
		t.Fatalf("expected one completion and one conflict, got %v", results)
	}
	ok(t, nodes[1-win].Abort(ctx, key, ids[1-win]))
	for _, node := range nodes {
		got, _, err := store.Read(ctx, node, key)
		ok(t, err)
		if string(got) != values[win] {
			t.Fatal("the acknowledged upload did not survive abort of the other upload")
		}
	}
}
