package store

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestSnapshotSpillCloud(t *testing.T) {
	data := bytes.Repeat([]byte("source zip"), 32768)
	sum := md5.Sum(data)
	want := base64.StdEncoding.EncodeToString(sum[:])
	var puts atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || r.Header.Get("If-None-Match") != "*" || r.Header.Get("Content-Type") != "application/zip" {
			t.Error("missing conditional ZIP headers")
		}
		if r.Header.Get("X-Amz-Date") == "" && r.Header.Get("Content-MD5") != want {
			t.Error("BOS lost its body checksum")
		}
		got, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(got, data) {
			t.Error("wrong ZIP bytes")
		}
		puts.Add(1)
		w.Header().Set("ETag", `"opaque"`)
	}))
	defer h.Close()
	bos, err := NewBOS("test-bucket", h.URL, "test", "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for _, db := range []Store{bos, NewS3("test-bucket", "us-west-2", h.URL, "test", "test")} {
		if err := CreateSnapshotFrom(ctx, db, "stream.zip", bytes.NewReader(data), int64(len(data))); err != nil {
			t.Fatalf("%T failed: %T", db, err)
		}
	}
	if puts.Load() != 2 {
		t.Fatal("unexpected request count")
	}
	db := NewSimStore(47)
	db.DropAfterPutRate = 1
	publish := func(p []byte) error {
		return CreateSnapshotFrom(ctx, db, "stream.zip", bytes.NewReader(p), int64(len(p)))
	}
	if err := publish(data); err != nil || db.LostReplies != 1 {
		t.Fatal("lost response", err)
	}
	if err := publish(data); err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err := publish(data); !errors.Is(err, Conflict) {
		t.Fatal("accepted replacement", err)
	}
}
