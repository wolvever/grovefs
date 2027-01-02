package store

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
)

func TestCreateHeadUsesOpaqueTag(t *testing.T) {
	for _, tc := range []struct {
		name, tag, current string
		wantGets           int32
		conflict           bool
	}{
		{"receipt", `"opaque"`, "empty", 0, false},
		{"missing-tag", "", "empty", 1, false},
		{"head-advanced", "", "raced", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gets, puts atomic.Int32
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case "PUT":
					puts.Add(1)
					if r.Header.Get("If-None-Match") != "*" {
						t.Error("unconditional create")
					}
					io.Copy(io.Discard, r.Body)
					if tc.tag != "" {
						w.Header().Set("ETag", tc.tag)
					}
				case "GET":
					gets.Add(1)
					w.Header().Set("ETag", `"opaque"`)
					io.WriteString(w, tc.current)
				default:
					t.Errorf("unexpected request %s", r.Method)
				}
			}))
			defer h.Close()
			s := NewS3("bucket", "us-west-2", h.URL, "test", "test")
			tag, err := CreateHead(t.Context(), s, "head", []byte("empty"))
			if puts.Load() != 1 || gets.Load() != tc.wantGets || errors.Is(err, Conflict) != tc.conflict || !tc.conflict && (err != nil || tag != `"opaque"`) {
				t.Fatalf("tag=%q err=%v GET=%d PUT=%d", tag, err, gets.Load(), puts.Load())
			}
		})
	}
}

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
			if ok != tc.ok || tc.bad && !errors.Is(e, Invalid) || !tc.bad && e != nil {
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
				if e != nil || len(b) != len(payload) || tag != Hash(b) || bytes.Count(b, b[:1]) != len(b) {
					t.Errorf("incomplete head read: %v", e)
					return
				}
			}
		})
	}
	tag := Hash(payload)
	for i := 1; i <= 8; i++ {
		next := bytes.Repeat([]byte{byte(i)}, len(payload))
		if e := Save(ctx, db, key, next, tag); e != nil {
			t.Fatal(e)
		}
		tag = Hash(next)
	}
}

func TestBOSCopyRangeAndScheme(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || r.Header.Get("x-bce-copy-source-range") != "bytes=2-11" {
			t.Errorf("unexpected BOS copy request %s range %q", r.Method, r.Header.Get("x-bce-copy-source-range"))
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"eTag":"etag-1"}`)
	}))
	defer h.Close()

	httpBOS, err := NewBOS("test-bucket", h.URL, "ak", "sk")
	if err != nil {
		t.Fatal(err)
	}
	target, err := httpBOS.Sign(t.Context(), "k", 10)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(target.URL, "http://") {
		t.Fatalf("expected http:// scheme preserved, got %q", target.URL)
	}
	getTarget, err := httpBOS.SignGet(t.Context(), "k")
	if err != nil || !strings.HasPrefix(getTarget.URL, "http://") {
		t.Fatalf("expected http:// SignGet, got %q err=%v", getTarget.URL, err)
	}
	httpsBOS, err := NewBOS("test-bucket", "https://bj.bcebos.com", "ak", "sk")
	if err != nil {
		t.Fatal(err)
	}
	httpsTarget, err := httpsBOS.Sign(t.Context(), "k", 10)
	if err != nil || !strings.HasPrefix(httpsTarget.URL, "https://") {
		t.Fatalf("expected https:// Sign, got %q err=%v", httpsTarget.URL, err)
	}
	if bosSignedHeader("https://example.com/k?if-none-match=1&authorization=bce-auth-v1/ak/ts/60/host/sig", "if-none-match") {
		t.Fatal("substring match should not count as signed header")
	}
	if !bosSignedHeader("https://example.com/k?authorization=bce-auth-v1/ak/ts/60/host;if-none-match/sig", "if-none-match") {
		t.Fatal("expected signed header to match")
	}

	tag, err := httpBOS.CopyPart(t.Context(), "k", "u1", 1, Part{Key: "src", Off: 2, Size: 10})
	if err != nil || tag != "etag-1" {
		t.Fatalf("BOS part receipt %q: %v", tag, err)
	}
}

func TestS3OptionsChecksumAndBatchDelete(t *testing.T) {
	var sawAlgo, sawToken string
	var deleteBatches atomic.Int32
	var deletedTotal atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PUT":
			sawAlgo = r.Header.Get("X-Amz-Sdk-Checksum-Algorithm")
			sawToken = r.Header.Get("X-Amz-Security-Token")
			io.Copy(io.Discard, r.Body)
			w.Header().Set("ETag", `"e1"`)
		case "POST":
			if r.URL.Query().Has("delete") {
				b, _ := io.ReadAll(r.Body)
				var req struct {
					Objects []struct {
						Key string `xml:"Key"`
					} `xml:"Object"`
				}
				if err := xml.Unmarshal(b, &req); err != nil {
					t.Errorf("invalid delete xml: %v", err)
				}
				deleteBatches.Add(1)
				deletedTotal.Add(int32(len(req.Objects)))
				w.Header().Set("Content-Type", "application/xml")
				io.WriteString(w, `<DeleteResult></DeleteResult>`)
				return
			}
		}
	}))
	defer h.Close()

	s, err := NewS3WithOptions(t.Context(), S3Options{
		Bucket:       "b",
		Region:       "us-west-2",
		Endpoint:     h.URL,
		AccessKey:    "ak",
		SecretKey:    "sk",
		SessionToken: "st1",
		Checksum:     "crc32c",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := Save(t.Context(), s, "k", []byte("hello"), ""); err != nil {
		t.Fatal(err)
	}
	if sawAlgo != "CRC32C" || sawToken != "st1" {
		t.Fatalf("algo=%q token=%q", sawAlgo, sawToken)
	}
	keys := make([]string, 1250)
	for i := range keys {
		keys[i] = fmt.Sprintf("k/%d", i)
	}
	n, err := s.DeleteBatch(t.Context(), keys)
	if err != nil || n != 1250 || deleteBatches.Load() != 2 || deletedTotal.Load() != 1250 {
		t.Fatalf("n=%d err=%v batches=%d total=%d", n, err, deleteBatches.Load(), deletedTotal.Load())
	}
}

func TestMissingCopyReceiptAndIdempotentDelete(t *testing.T) {
	ctx := t.Context()
	// 1. Disk idempotent delete on missing key.
	db := Disk(t.TempDir())
	if err := db.Delete(ctx, "nonexistent/key"); err != nil {
		t.Fatalf("Disk.Delete missing key: %v", err)
	}

	// 2. A missing copy receipt must stop the multipart upload.
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PUT":
			if r.Header.Get("x-amz-copy-source-range") != "bytes=0-9" {
				t.Error("incorrect S3 copy range")
			}
			w.Header().Set("Content-Type", "application/xml")
			io.WriteString(w, `<CopyPartResult></CopyPartResult>`)
		case "DELETE":
			w.WriteHeader(404)
			io.WriteString(w, `<Error><Code>NoSuchKey</Code></Error>`)
		}
	}))
	defer h.Close()

	s := NewS3("b", "us-west-2", h.URL, "ak", "sk")
	if _, err := s.CopyPart(ctx, "k", "u1", 1, Part{Key: "src", Size: 10}); !errors.Is(err, Invalid) {
		t.Fatalf("expected Invalid on empty copy receipt, got %v", err)
	}
	if err := s.Delete(ctx, "missing"); err != nil {
		t.Fatalf("S3.Delete missing key: %v", err)
	}

	// 3. BOS cancelled context returns immediately on non-context SDK methods.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	b, err := NewBOS("test-bucket", h.URL, "ak", "sk")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Delete(cancelled, "k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

type headBody struct {
	io.Reader
	err error
}

func (r headBody) Close() error { return r.err }

func TestHeadReadBuffer(t *testing.T) {
	var buf bytes.Buffer
	for _, db := range []Store{NewSimStore(45), Disk(t.TempDir())} {
		for i, want := range [][]byte{bytes.Repeat([]byte("v"), 8192), []byte("next")} {
			key := fmt.Sprintf("%d/head", i)
			if err := Save(t.Context(), db, key, want, ""); err != nil {
				t.Fatal(err)
			}
			b, tag, sum, err := ReadHeadInto(t.Context(), db, key, &buf)
			if err != nil || tag == "" || sum != Hash(want) || !bytes.Equal(b, want) {
				t.Fatalf("wrong head from %T: %v", db, err)
			}
		}
	}
	readErr, closeErr := errors.New("read"), errors.New("close")
	for _, want := range []error{readErr, closeErr} {
		var r io.Reader = strings.NewReader("complete")
		if want == readErr {
			r = io.MultiReader(r, iotest.ErrReader(readErr))
		}
		if _, err := readHeadBody(headBody{r, closeErr}, &buf); !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
}
