package store

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// A provider or a proxy can return the requested length at the wrong offset.
// Test the SDK decoders and the actual store methods against loopback only.
func TestObjectRangeConsistency(t *testing.T) {
	for _, tc := range []struct {
		name, span string
		n          int64
		valid      bool
	}{
		{"bounded", "bytes 2-4/7", 3, true},
		{"suffix", "bytes 2-4/5", -1, true},
		{"shifted", "bytes 1-3/7", 3, false},
		{"past-end", "bytes 2-4/4", 3, false},
		{"signed-position", "bytes +2-4/7", 3, false},
		{"wrong-length", "bytes 2-5/8", 3, false},
		{"short-suffix", "bytes 2-4/7", -1, false},
		{"ignored", "", -1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "3")
				if tc.span != "" {
					w.Header().Set("Content-Range", tc.span)
					w.WriteHeader(http.StatusPartialContent)
				}
				io.WriteString(w, "abc")
			}))
			defer h.Close()
			bos, err := NewBOS("test-bucket", h.URL, "test", "test")
			if err != nil {
				t.Fatal(err)
			}
			for _, db := range []Store{bos, NewS3("test-bucket", "us-west-2", h.URL, "test", "test")} {
				r, _, err := db.Get(t.Context(), "pack", 2, tc.n)
				if r != nil {
					r.Close()
				}
				if tc.valid && err != nil || !tc.valid && !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Errorf("%T invalid range result: %T", db, err)
				}
			}
		})
	}
}

// A proxy can stream a 206 without a Content-Length. Check the decoded
// body against the declared range and reject partial whole-object reads.
func TestObjectResponseFraming(t *testing.T) {
	for _, tc := range []struct {
		name, span, body string
		status           int
		off, n           int64
		valid            bool
	}{
		{"whole", "", "abc", 200, 0, -1, true},
		{"unexpected-partial", "", "abc", 206, 0, -1, false},
		{"entire-range", "bytes 0-2/3", "abc", 206, 0, 3, true},
		{"declared-short", "bytes 0-2/3", "ab", 206, 0, 3, false},
		{"unexpected-whole", "bytes 2-4/7", "abc", 200, 2, 3, false},
		{"bounded", "bytes 2-4/7", "abc", 206, 2, 3, true},
		{"to-end", "bytes 2-4/5", "abc", 206, 2, -1, true},
		{"shifted", "bytes 1-3/7", "abc", 206, 2, 3, false},
		{"short", "bytes 2-4/7", "ab", 206, 2, 3, false},
		{"long", "bytes 2-4/5", "abcd", 206, 2, -1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.span != "" {
					w.Header().Set("Content-Range", tc.span)
				}
				if tc.name == "declared-short" {
					w.Header().Set("Content-Length", "3")
				}
				w.WriteHeader(tc.status)
				w.(http.Flusher).Flush()
				io.WriteString(w, tc.body)
			}))
			defer h.Close()
			bos, err := NewBOS("test-bucket", h.URL, "test", "test")
			if err != nil {
				t.Fatal(err)
			}
			for _, db := range []Store{bos, NewS3("test-bucket", "us-west-2", h.URL, "test", "test")} {
				r, _, err := db.Get(t.Context(), "pack", tc.off, tc.n)
				var data []byte
				if err == nil {
					data, err = io.ReadAll(r)
					if e := r.Close(); err == nil {
						err = e
					}
				}
				if tc.valid && (err != nil || string(data) != tc.body) ||
					!tc.valid && !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Errorf("%T returned %q with %T", db, data, err)
				}
			}
		})
	}
}

// An incomplete listing must not prove a root empty or authorize cleanup.
func TestS3ListingConsistency(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		calls       int32
	}{
		{"wrong-count", "<IsTruncated>false</IsTruncated><KeyCount>1</KeyCount>", 1},
		{"wrong-echo", "<IsTruncated>false</IsTruncated><Prefix>other/</Prefix>", 1},
		{"grouped", "<IsTruncated>false</IsTruncated><CommonPrefixes><Prefix>app/a/</Prefix></CommonPrefixes>", 1},
		{"no-marker", "<IsTruncated>true</IsTruncated>", 1},
		{"no-status", "", 1},
		{"contradiction", "<IsTruncated>false</IsTruncated><NextContinuationToken>more</NextContinuationToken>", 1},
		{"cycle", "<IsTruncated>true</IsTruncated><NextContinuationToken>A</NextContinuationToken>", 3},
		{"repeated", "<IsTruncated>true</IsTruncated><NextContinuationToken>same</NextContinuationToken>", 2},
		{"wrong-prefix", "<IsTruncated>false</IsTruncated><Contents><Key>other/head</Key></Contents>", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var count atomic.Int32
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				payload := tc.reply
				n := count.Add(1)
				if tc.name == "cycle" && n == 2 {
					payload = "<IsTruncated>true</IsTruncated><NextContinuationToken>B</NextContinuationToken>"
				}
				if n > tc.calls {
					payload = "<IsTruncated>false</IsTruncated>"
				}
				io.WriteString(w, "<ListBucketResult>"+payload+"</ListBucketResult>")
			}))
			defer h.Close()
			s := NewS3("test-bucket", "us-west-2", h.URL, "test", "test")
			err := s.Walk(t.Context(), "app/", func(string, time.Time) error { t.Error("unexpected object"); return nil })
			if err == nil || count.Load() != tc.calls {
				t.Errorf("invalid listing accepted or followed after %d requests", count.Load())
			}
		})
	}
}

func TestBOSListingConsistency(t *testing.T) {
	for _, reply := range []string{
		`{"isTruncated":false,"prefix":"other/"}`,
		`{"isTruncated":false,"commonPrefixes":[{"prefix":"app/a/"}]}`,
		`{"isTruncated":false,"contents":[{"key":"other/head"}]}`,
		`{"isTruncated":true}`,
	} {
		h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, reply)
		}))
		bos, err := NewBOS("test-bucket", h.URL, "test", "test")
		if err != nil {
			h.Close()
			t.Fatal(err)
		}
		err = bos.Walk(t.Context(), "app/", func(string, time.Time) error { t.Error("unexpected object"); return nil })
		h.Close()
		if err == nil {
			t.Errorf("accepted inconsistent response %s", reply)
		}
	}
}
