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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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

func TestS3ComposeParallelAndAbort(t *testing.T) {
	for _, failPart := range []int{0, 2} {
		t.Run(fmt.Sprintf("fail-%d", failPart), func(t *testing.T) {
			var inFlight, maxInFlight atomic.Int32
			var aborted atomic.Bool
			var mu sync.Mutex
			seenParts := map[int][]byte{}
			var completedXML string

			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				switch r.Method {
				case "POST":
					if q.Has("uploads") {
						if r.Header.Get("X-Amz-Server-Side-Encryption") != "aws:kms" {
							t.Errorf("missing SSE header: %q", r.Header.Get("X-Amz-Server-Side-Encryption"))
						}
						if r.Header.Get("X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id") != "kms-key-1" {
							t.Errorf("missing KMS key header")
						}
						w.Header().Set("Content-Type", "application/xml")
						io.WriteString(w, `<InitiateMultipartUploadResult><Bucket>b</Bucket><Key>k</Key><UploadId>u1</UploadId></InitiateMultipartUploadResult>`)
						return
					}
					b, _ := io.ReadAll(r.Body)
					completedXML = string(b)
					w.Header().Set("Content-Type", "application/xml")
					io.WriteString(w, `<CompleteMultipartUploadResult><Bucket>b</Bucket><Key>k</Key><ETag>"done"</ETag></CompleteMultipartUploadResult>`)
				case "PUT":
					pn, _ := strconv.Atoi(q.Get("partNumber"))
					cur := inFlight.Add(1)
					for {
						prev := maxInFlight.Load()
						if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
							break
						}
					}
					defer inFlight.Add(-1)
					time.Sleep(25 * time.Millisecond)
					if pn == failPart {
						w.WriteHeader(400)
						return
					}
					if r.Header.Get("X-Amz-Copy-Source") != "" {
						w.Header().Set("Content-Type", "application/xml")
						fmt.Fprintf(w, `<CopyPartResult><ETag>"etag-%d"</ETag></CopyPartResult>`, pn)
						return
					}
					body, _ := io.ReadAll(r.Body)
					mu.Lock()
					seenParts[pn] = body
					mu.Unlock()
					w.Header().Set("ETag", fmt.Sprintf(`"etag-%d"`, pn))
				case "DELETE":
					aborted.Store(true)
					w.WriteHeader(204)
				}
			}))
			defer h.Close()

			s, err := NewS3WithOptions(t.Context(), S3Options{
				Bucket:       "b",
				Region:       "us-west-2",
				Endpoint:     h.URL,
				AccessKey:    "ak",
				SecretKey:    "sk",
				SessionToken: "tok",
				SSE:          "aws:kms",
				KMSKeyID:     "kms-key-1",
			})
			if err != nil {
				t.Fatal(err)
			}
			literal := []byte("ABCDEFGH")
			parts := []Part{
				{Off: 0, Size: 2},
				{Key: "src", Off: 0, Size: 10},
				{Off: 2, Size: 3},
				{Key: "src", Off: 10, Size: 10},
				{Off: 5, Size: 3},
			}
			err = s.Compose(t.Context(), "k", bytes.NewReader(literal), parts)
			if failPart != 0 {
				if err == nil {
					t.Fatal("expected error")
				}
				if !aborted.Load() {
					t.Fatal("expected multipart abort on error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if maxInFlight.Load() < 2 {
				t.Fatalf("expected parallel Compose, maxInFlight=%d", maxInFlight.Load())
			}
			if !bytes.Equal(seenParts[1], []byte("AB")) || !bytes.Equal(seenParts[3], []byte("CDE")) || !bytes.Equal(seenParts[5], []byte("FGH")) {
				t.Fatalf("unexpected literal parts: %v", seenParts)
			}
			var parsed struct {
				Parts []struct {
					PartNumber int    `xml:"PartNumber"`
					ETag       string `xml:"ETag"`
				} `xml:"Part"`
			}
			if err := xml.Unmarshal([]byte(completedXML), &parsed); err != nil {
				t.Fatal(err)
			}
			if len(parsed.Parts) != len(parts) {
				t.Fatalf("parts=%d want=%d", len(parsed.Parts), len(parts))
			}
			for i, p := range parsed.Parts {
				wantTag := fmt.Sprintf(`"etag-%d"`, i+1)
				if p.PartNumber != i+1 || p.ETag != wantTag {
					t.Fatalf("part %d: got (%d, %q) want (%d, %q)", i, p.PartNumber, p.ETag, i+1, wantTag)
				}
			}
		})
	}
}

func TestBOSComposeParallelAndScheme(t *testing.T) {
	var inFlight, maxInFlight atomic.Int32
	var mu sync.Mutex
	seenParts := map[int][]byte{}
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.Method {
		case "POST":
			if q.Has("uploads") {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"bucket":"b","key":"k","uploadId":"u1"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"bucket":"b","key":"k","eTag":"done"}`)
		case "PUT":
			pn, _ := strconv.Atoi(q.Get("partNumber"))
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)
			time.Sleep(25 * time.Millisecond)
			if r.Header.Get("x-bce-copy-source") != "" {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"eTag":"etag-%d"}`, pn)
				return
			}
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			seenParts[pn] = body
			mu.Unlock()
			w.Header().Set("ETag", fmt.Sprintf(`"etag-%d"`, pn))
		}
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

	literal := []byte("0123456789")
	parts := []Part{
		{Off: 0, Size: 3},
		{Key: "src", Off: 0, Size: 10},
		{Off: 3, Size: 4},
		{Off: 7, Size: 3},
	}
	if err := httpBOS.Compose(t.Context(), "k", bytes.NewReader(literal), parts); err != nil {
		t.Fatal(err)
	}
	if maxInFlight.Load() < 2 {
		t.Fatalf("expected parallel BOS Compose, maxInFlight=%d", maxInFlight.Load())
	}
	if !bytes.Equal(seenParts[1], []byte("012")) || !bytes.Equal(seenParts[3], []byte("3456")) || !bytes.Equal(seenParts[4], []byte("789")) {
		t.Fatalf("unexpected BOS literal parts: %v", seenParts)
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

func TestComposeNilCopyResultAndIdempotentDelete(t *testing.T) {
	ctx := t.Context()
	// 1. Disk idempotent delete on missing key.
	db := Disk(t.TempDir())
	if err := db.Delete(ctx, "nonexistent/key"); err != nil {
		t.Fatalf("Disk.Delete missing key: %v", err)
	}

	// 2. S3 Compose rejects empty CopyPartResult without panic and aborts upload.
	var aborted atomic.Bool
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "POST":
			w.Header().Set("Content-Type", "application/xml")
			io.WriteString(w, `<InitiateMultipartUploadResult><Bucket>b</Bucket><Key>k</Key><UploadId>u1</UploadId></InitiateMultipartUploadResult>`)
		case "PUT":
			w.Header().Set("Content-Type", "application/xml")
			io.WriteString(w, `<CopyPartResult></CopyPartResult>`)
		case "DELETE":
			if r.URL.Query().Has("uploadId") {
				aborted.Store(true)
				w.WriteHeader(204)
				return
			}
			w.WriteHeader(404)
			io.WriteString(w, `<Error><Code>NoSuchKey</Code></Error>`)
		}
	}))
	defer h.Close()

	s := NewS3("b", "us-west-2", h.URL, "ak", "sk")
	err := s.Compose(ctx, "k", bytes.NewReader(nil), []Part{{Key: "src", Off: 0, Size: 10}})
	if !errors.Is(err, Invalid) || !aborted.Load() {
		t.Fatalf("expected Invalid and abort on empty CopyPartResult, got err=%v aborted=%v", err, aborted.Load())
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
