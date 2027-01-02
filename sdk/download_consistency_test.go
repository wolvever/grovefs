package packfs

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"

	base "github.com/wolvever/base-go/sdk"
)

func TestDownloadRevision(t *testing.T) {
	pin, other := Token(), Token()
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, "bytes")
	}))
	defer provider.Close()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Query().Get("path")
		if path != "/legacy" {
			w.Header().Set("X-PackFS-Revision", pin)
		}
		if path == "/" || path == "/zero" || path == "/zero-redirect" {
			w.Header().Set("X-PackFS-Revision", "0")
		}
		if path == "/" {
			w.Header().Set("Content-Type", "application/zip")
		}
		if path == "/duplicate" {
			w.Header().Add("X-PackFS-Revision", other)
		}
		if path == "/partial" {
			w.Header().Set("Content-Range", "bytes 0-4/9")
		}
		if path == "/redirect" || path == "/zero-redirect" {
			w.Header().Set("Location", provider.URL)
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		io.WriteString(w, "bytes")
	}))
	defer h.Close()
	c, err := New(h.URL, Token(), "/project")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		path, rev string
		valid     bool
	}{
		{"/legacy", pin, true}, {"/file", pin, true}, {"/file", "", true}, {"/file", other, false},
		{"/redirect", other, false}, {"/duplicate", pin, false}, {"/partial", pin, false},
		{"/", "", true}, {"/zero", "", false}, {"/zero-redirect", "", false},
	} {
		var sink strings.Builder
		err = c.Download(t.Context(), tt.path, tt.rev, &sink)
		if tt.valid && (err != nil || sink.String() != "bytes") || !tt.valid && (!errors.Is(err, Invalid) || sink.Len() != 0) {
			t.Errorf("%s valid=%t wrote %d bytes, error %v", tt.path, tt.valid, sink.Len(), err)
		}
	}
	if calls.Load() != 0 {
		t.Error("followed a redirect for another revision")
	}
}

type directRoundTrip func(*http.Request) (*http.Response, error)

func (f directRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type directBody struct {
	io.Reader
	closeErr error
}

func (b directBody) Close() error { return b.closeErr }

type interruptedSink struct{}

func (interruptedSink) Write([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

type wrappingSink struct {
	strings.Builder
	flushErr error
}

func (w *wrappingSink) ReadFrom(r io.Reader) (int64, error) {
	n, err := io.Copy(&w.Builder, r)
	if err != nil {
		if w.flushErr != nil {
			return n, errors.Join(err, w.flushErr)
		}
		return n, fmt.Errorf("read: %w", err)
	}
	return n, nil
}

func TestSignedDownloadFraming(t *testing.T) {
	for _, mode := range []string{"chunked", "extra", "short", "partial", "close", "sink", "read-close", "wrapped", "joined-sink", "joined-source", "duplicate-tag", "duplicate-range", "ambiguous-tag", "comma"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			fault := errors.New("close failed")
			client := http.Client{Transport: directRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				h := http.Header{}
				h.Set("ETag", `"one"`)
				if mode == "comma" {
					h.Set("ETag", `"one,two"`)
				}
				if mode == "ambiguous-tag" {
					h.Set("ETag", `"one", "two"`)
				}
				body := directBody{Reader: strings.NewReader("abc")}
				size, code := int64(6), 200
				switch {
				case mode == "partial":
					h.Set("Content-Range", "bytes 0-2/6")
					size = 3
				case mode == "close":
					body.closeErr = fault
					size = 3
				case calls == 1 && mode == "joined-source":
					body.Reader = io.MultiReader(body.Reader, iotest.ErrReader(errors.Join(io.ErrUnexpectedEOF, fault)))
				case calls == 1 && (mode == "sink" || mode == "read-close" || mode == "wrapped" || mode == "joined-sink"):
					if mode == "sink" || mode == "read-close" {
						body.closeErr = fault
					}
					body.Reader = iotest.DataErrReader(io.MultiReader(body.Reader, iotest.ErrReader(io.ErrUnexpectedEOF)))
				case calls > 1:
					code, size = 206, -1
					h.Set("Content-Range", "bytes 3-5/6")
					if mode == "duplicate-tag" {
						h.Add("ETag", `"two"`)
					}
					if mode == "duplicate-range" {
						h.Add("Content-Range", "bytes 2-4/6")
					}
					data := "def"
					if mode == "extra" {
						data += "X"
					}
					if mode == "short" {
						data = "de"
					}
					body.Reader = strings.NewReader(data)
				}
				return &http.Response{StatusCode: code, Header: h, ContentLength: size, Body: body}, nil
			})}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.invalid/object", nil)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "sink" {
				if err := readSignedObject(client, req, interruptedSink{}); !errors.Is(err, io.ErrUnexpectedEOF) || calls != 1 {
					t.Fatal("retried a destination error", err, calls)
				}
				return
			}
			var dst wrappingSink
			if mode == "joined-sink" {
				dst.flushErr = fault
			}
			err = readSignedObject(client, req, &dst)
			if mode == "read-close" || mode == "close" || mode == "joined-sink" || mode == "joined-source" {
				if !errors.Is(err, fault) || calls != 1 || dst.String() != "abc" {
					t.Fatal(dst.String(), err, calls)
				}
			} else if mode == "ambiguous-tag" || mode == "duplicate-tag" || mode == "duplicate-range" {
				if err == nil || dst.String() != "abc" || mode == "ambiguous-tag" && calls != 1 {
					t.Fatal(dst.String(), err, calls)
				}
			} else if mode == "chunked" || mode == "wrapped" || mode == "comma" {
				if err != nil || dst.String() != "abcdef" || calls != 2 {
					t.Fatal(dst.String(), err, calls)
				}
			} else if err == nil || dst.Len() > 6 || mode == "partial" && dst.Len() != 0 {
				t.Fatal(dst.String(), err, calls)
			}
		})
	}
}

// A valid empty ZIP can still have a late transport error. Neither a new
// file nor a replacement should be published before Close succeeds.
func TestCheckoutZIPClose(t *testing.T) {
	fault := errors.New("ZIP close failed")
	id := Token()
	const raw = "PK\x05\x06"
	data := raw + strings.Repeat("\x00", 18)
	h := http.Header{}
	h.Set("Content-Type", "application/zip")
	h.Set("X-PackFS-Revision", id)
	transport := directRoundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: h.Clone(), ContentLength: int64(len(data)),
			Body: directBody{Reader: strings.NewReader(data), closeErr: fault}}, nil
	})
	api, err := base.NewClient(base.Config{Endpoint: "https://example.invalid", HTTPClient: &http.Client{Transport: transport}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := From(api, "", "/project")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "out.zip")
	for _, overwrite := range []bool{false, true} {
		if overwrite {
			if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.CheckoutZIP(t.Context(), "/", path, Options{Revision: id, Overwrite: overwrite}); !errors.Is(err, fault) {
			t.Errorf("wrong checkout result: %v", err)
		}
		got, err := os.ReadFile(path)
		if !overwrite && !os.IsNotExist(err) || overwrite && (err != nil || string(got) != "original") {
			t.Fatal("checkout published on close failure", err)
		}
	}
}
