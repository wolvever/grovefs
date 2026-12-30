package store

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type completionHTTP func(*http.Request) (*http.Response, error)

func (f completionHTTP) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestS3CompletionProof(t *testing.T) {
	for _, tc := range []struct {
		name, kind, crc       string
		custom, verified, bad bool
	}{
		{"full", "FULL_OBJECT", "y/Q5Jg==", false, true, false},
		{"missing", "FULL_OBJECT", "", false, false, false},
		{"wrong", "FULL_OBJECT", "AAAAAA==", false, false, true},
		{"composite", "COMPOSITE", "y/Q5Jg==", false, false, false},
		{"custom", "FULL_OBJECT", "y/Q5Jg==", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := ""
			if tc.custom {
				endpoint = "https://store.example.com"
			}
			db := NewS3("test-bucket", "us-west-2", endpoint, "test", "test")
			opts := db.Client.Options()
			opts.HTTPClient = completionHTTP(func(r *http.Request) (*http.Response, error) {
				if r.Method != "POST" || r.Header.Get("X-Amz-Mp-Object-Size") != "9" ||
					r.Header.Get("X-Amz-Checksum-Type") != "FULL_OBJECT" || r.Header.Get("X-Amz-Checksum-Crc32") != "y/Q5Jg==" {
					t.Error("missing size or full-object CRC32")
				}
				body := "<CompleteMultipartUploadResult><ChecksumType>" + tc.kind + "</ChecksumType><ChecksumCRC32>" + tc.crc + "</ChecksumCRC32></CompleteMultipartUploadResult>"
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			db.Client = s3.New(opts)
			ok, err := db.CompleteCRC32(t.Context(), "key", "id", []UploadPart{{Size: 9, ETag: "etag"}}, 9, 0xcbf43926)
			if ok != tc.verified || errors.Is(err, Invalid) != tc.bad || !tc.bad && err != nil {
				t.Fatalf("verified=%t err=%v", ok, err)
			}
		})
	}
}

func TestMultipartInventoryETags(t *testing.T) {
	for _, tc := range []struct {
		name, mime, inventory, result, copied string
	}{
		{"S3", "application/xml", `<ListPartsResult>
			<Part><PartNumber>1</PartNumber><Size>5242880</Size><ETag>"prefix"</ETag></Part>
			<Part><PartNumber>2</PartNumber><Size>1</Size><ETag>"tail"</ETag></Part>
			</ListPartsResult>`, `<CompleteMultipartUploadResult><ETag>"final"</ETag></CompleteMultipartUploadResult>`, "prefix"},
		{"BOS", "application/json", `{"parts":[
			{"partNumber":1,"size":5242880,"eTag":"prefix"},
			{"partNumber":2,"size":1,"eTag":"tail"}]}`, `{"eTag":"final"}`, `"prefix"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var completed atomic.Int32
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.mime)
				switch r.Method {
				case "GET":
					io.WriteString(w, tc.inventory)
				case "POST":
					completed.Add(1)
					io.Copy(io.Discard, r.Body)
					io.WriteString(w, tc.result)
				default:
					t.Errorf("unexpected method %s", r.Method)
				}
			}))
			defer h.Close()
			var m Multipart
			if tc.name == "BOS" {
				var err error
				m, err = NewBOS("test-bucket", h.URL, "test", "test")
				if err != nil {
					t.Fatal(err)
				}
			} else {
				m = NewS3("test-bucket", "us-west-2", h.URL, "test", "test")
			}

			// An omitted tail receipt must not discard the copied prefix receipt.
			parts := []UploadPart{{Size: 5 << 20}, {Size: 1}}
			for _, bad := range []string{"other", `"prefix`, `prefix"`, `""prefix""`} {
				parts[0].ETag = bad
				if err := m.Complete(t.Context(), "key", "id", parts); !errors.Is(err, Invalid) || completed.Load() != 0 {
					t.Fatalf("mismatched ETag %q: error=%v completions=%d", bad, err, completed.Load())
				}
			}
			parts[0].ETag = tc.copied
			if err := m.Complete(t.Context(), "key", "id", parts); err != nil || completed.Load() != 1 {
				t.Fatalf("matching ETag: error=%v completions=%d", err, completed.Load())
			}
		})
	}
}
