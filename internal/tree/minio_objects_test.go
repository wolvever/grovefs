package tree

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/wolvever/packfs/internal/store"
)

// Read through a separate transport immediately after each acknowledged
// mutation. Keep the loopback dialer and disable SDK retries.
func TestMinIOObjectConsistency(t *testing.T) {
	ctx := t.Context()
	writer := localMinIO(t)
	reader := otherMinIOClient(t, writer)

	const prefix = "源码 +%/app/"
	const key = prefix + "a ?#%2F&=🚲"
	const neighbor = prefix + "a /b"
	const outside = "源码 +%/app2/a"
	for _, k := range []string{neighbor, outside} {
		ok(t, store.Save(ctx, writer, k, []byte(k), ""))
	}
	head := &s3.HeadObjectInput{Bucket: &reader.Bucket, Key: aws.String(key)}
	list := func(present bool) {
		t.Helper()
		want := []string{neighbor}
		if present {
			want = append(want, key)
		}
		var got []string
		ok(t, reader.Walk(ctx, prefix, func(k string, _ time.Time) error { got = append(got, k); return nil }))
		if !slices.Equal(got, want) {
			t.Fatalf("LIST got %q, want %q", got, want)
		}
		// Force a continuation token with just two keys. No mutations
		// occur between pages. A live LIST is not a snapshot.
		pages := s3.NewListObjectsV2Paginator(reader.Client, &s3.ListObjectsV2Input{
			Bucket: &reader.Bucket, Prefix: aws.String(prefix), MaxKeys: aws.Int32(1),
		})
		for _, k := range want {
			if !pages.HasMorePages() {
				t.Fatal("missing LIST page")
			}
			page, err := pages.NextPage(ctx)
			ok(t, err)
			if len(page.Contents) != 1 || aws.ToString(page.Contents[0].Key) != k {
				t.Fatal("wrong paged LIST key")
			}
		}
		if pages.HasMorePages() {
			t.Fatal("unexpected LIST continuation")
		}
	}
	check := func(want, tag string) {
		t.Helper()
		info, err := reader.Client.HeadObject(ctx, head)
		ok(t, err)
		if tag == "" || aws.ToString(info.ETag) != tag || aws.ToInt64(info.ContentLength) != int64(len(want)) {
			t.Fatal("stale HEAD")
		}
		for _, span := range [][2]int64{{0, -1}, {1, 3}, {2, -1}} {
			off, n := span[0], span[1]
			r, etag, err := reader.Get(ctx, key, off, n)
			ok(t, err)
			data, err := io.ReadAll(r)
			ok(t, r.Close())
			ok(t, err)
			part := want[off:]
			if n > 0 {
				part = part[:n]
			}
			if string(data) != part || etag != tag {
				t.Fatalf("wrong GET bytes or tag at %v", span)
			}
		}
		list(true)
	}
	put := func(data, match string) string {
		t.Helper()
		tag, err := writer.PutTagged(ctx, key, strings.NewReader(data), int64(len(data)), match)
		ok(t, err)
		check(data, tag)
		return tag
	}
	old := put("012345", "")
	if err := store.Save(ctx, reader, key, []byte("duplicate"), ""); !errors.Is(err, store.Conflict) {
		t.Fatal("create replaced existing object")
	}
	current := put("slot-B", old)
	if err := store.Save(ctx, reader, key, []byte("late"), old); !errors.Is(err, store.Conflict) {
		t.Fatal("stale If-Match succeeded")
	}
	check("slot-B", current)
	ok(t, writer.Delete(ctx, key))
	_, err := reader.Client.HeadObject(ctx, head)
	if apiErr, found := errors.AsType[smithy.APIError](err); !found || apiErr.ErrorCode() != "NotFound" {
		t.Fatal("expected HEAD to report a missing object")
	}
	if _, _, err := store.Read(ctx, reader, key); !errors.Is(err, store.Missing) {
		t.Fatal("deleted object still visible to GET")
	}
	list(false)
	if err := store.Save(ctx, reader, key, []byte("revive"), current); !errors.Is(err, store.Conflict) && !errors.Is(err, store.Missing) {
		t.Fatal("If-Match recreated deleted object")
	}
	recreated := put("abcdef", "")
	if err := store.Save(ctx, reader, key, []byte("old generation"), current); !errors.Is(err, store.Conflict) {
		t.Fatal("previous ETag replaced recreated object")
	}
	check("abcdef", recreated)
	for _, k := range []string{neighbor, outside} {
		data, _, err := store.Read(ctx, reader, k)
		ok(t, err)
		if string(data) != k {
			t.Fatal("neighbor was changed")
		}
	}
}

func otherMinIOClient(t *testing.T, writer *store.S3) *store.S3 {
	t.Helper()
	opts := writer.Client.Options()
	opts.RetryMaxAttempts = 1
	writer.Client = s3.New(opts)
	client := opts.HTTPClient.(*http.Client)
	transport := client.Transport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	opts.HTTPClient = &http.Client{Timeout: client.Timeout, Transport: transport}
	return &store.S3{Bucket: writer.Bucket, Client: s3.New(opts)}

}

// Switch writers after each acknowledgment. An open transaction must keep
// its old listing and bytes even when a peer advances the same root.
func TestMinIORevisionOrder(t *testing.T) {
	ctx := t.Context()
	db := localMinIO(t)
	a := Tree{Root: "app", DB: db, Cache: NewCache(1 << 20)}
	b := Tree{Root: a.Root, DB: otherMinIOClient(t, db), Cache: NewCache(1 << 20)}
	write := func(node Tree, path, base, key, data string) string {
		t.Helper()
		r, err := node.WriteContent(ctx, path, base, key, false, strings.NewReader(data))
		ok(t, err)
		if r.Parent != base {
			t.Fatal("wrong causal parent")
		}
		return r.ID
	}
	first := write(a, "/a", "0", "one", "before")
	second := write(b, "/c", first, "two", "third")
	pin, err := a.Open(ctx, "")
	ok(t, err)
	rows, err := pin.Scan("/", "", 1)
	ok(t, err)
	if pin.ID != second || len(rows) != 1 || rows[0].Path != "/a" {
		t.Fatal("missing acknowledged update")
	}
	key := a.Key("head")
	old, _, err := store.Read(ctx, db, key)
	ok(t, err)
	third := write(a, "/b", second, "three", "middle")
	tip := write(b, "/a", third, "four", "after!")
	if write(a, "/a", third, "four", "after!") != tip {
		t.Fatal("retry advanced the tip")
	}
	if _, err := a.WriteContent(ctx, "/c", second, "late", false, strings.NewReader("late")); !errors.Is(err, store.Conflict) {
		t.Fatal("accepted stale writer", err)
	}
	next, err := pin.Scan("/", rows[0].Path, 1)
	ok(t, err)
	if len(next) != 1 || next[0].Path != "/c" {
		t.Fatal("page crossed revisions")
	}
	verifyDiskFile(t, pin, "/a", []byte("before"))
	for _, reader := range []Tree{a, b, {Root: a.Root, DB: db}} {
		x, err := reader.Open(ctx, "")
		ok(t, err)
		list, err := x.Scan("/", "", 0)
		ok(t, err)
		if x.ID != tip || len(list) != 3 || list[1].Path != "/b" {
			t.Fatal("stale root")
		}
		verifyDiskFile(t, x, "/a", []byte("after!"))
		verifyDiskFile(t, x, "/b", []byte("middle"))
		verifyDiskFile(t, x, "/c", []byte("third"))
	}
	// A valid older head is detectable with an independent checkpoint.
	var backup bytes.Buffer
	ok(t, a.BackupMetadata(ctx, &backup))
	archive := func() *io.SectionReader {
		return io.NewSectionReader(bytes.NewReader(backup.Bytes()), 0, int64(backup.Len()))
	}
	cp, same, err := b.Checkpoint(ctx, archive(), nil)
	ok(t, err)
	if !same {
		t.Fatal("changed checkpoint")
	}
	raw, tag, err := store.Read(ctx, db, key)
	ok(t, err)
	ok(t, store.Save(ctx, db, key, old, tag))
	if _, _, err := b.Checkpoint(ctx, archive(), nil); err == nil {
		t.Fatal("accepted rollback")
	}
	if err := a.CheckAgainst(ctx, cp, true); err == nil {
		t.Fatal("old head verified as current")
	}
	seen, tag, err := store.Read(ctx, db, key)
	ok(t, err)
	if !bytes.Equal(seen, old) {
		t.Fatal("validation wrote the head")
	}
	ok(t, store.Save(ctx, db, key, raw, tag))
	ok(t, b.CheckAgainst(ctx, cp, true))
}
