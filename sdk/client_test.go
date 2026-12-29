package packfs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	base "github.com/wolvever/base-go/sdk"
)

func TestCustomChangesLimit(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") == ChangeDeltaMediaType {
			t.Error("streaming bypassed the custom transport limit")
		}
		w.Write([]byte(`{"files":[]}`))
	}))
	defer h.Close()
	api, err := base.NewClient(base.Config{Endpoint: h.URL, MaxBody: 4})
	if err != nil {
		t.Fatal(err)
	}
	c, err := From(api, "/api/v1", "/")
	if err != nil {
		t.Fatal(err)
	}
	f := File{Path: "/f", Digest: Hash(nil), Size: SmallFile + 1}
	o := Options{Pull: true, Revision: Token(), previous: map[string]stamp{f.Path: {Digest: f.Digest}}}
	_, err = c.checkoutChanges(t.Context(), "/", Listing{Revision: Token(), Files: []File{f}}, &o)
	if !errors.Is(err, base.ErrBodyLimit) {
		t.Fatalf("missing custom response limit: %v", err)
	}
}

func TestRetryPart(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		replayable, temporary bool
		want                  int
	}{
		{"replayable", true, true, 2},
		{"stream", false, true, 1},
		{"permanent", true, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts := 0
			err := retryPart(t.Context(), tc.replayable, func() error {
				attempts++
				if !tc.temporary {
					return Invalid
				}
				if attempts == 1 {
					return transient{io.ErrUnexpectedEOF}
				}
				return nil
			})
			if attempts != tc.want || (err == nil) != (tc.want == 2) {
				t.Fatal(attempts, err)
			}
		})
	}
}
func TestSignedDownloadResume(t *testing.T) {
	for _, mode := range []string{"resume", "wrong-tag", "wrong-range", "ignored-range", "short"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				w.Header().Set("ETag", `"one"`)
				if n == 1 {
					w.Header().Set("Content-Length", "6")
					io.WriteString(w, "abc")
					return
				}
				if r.Header.Get("Range") != "bytes=3-" {
					t.Errorf("bad offset %q", r.Header.Get("Range"))
				}
				w.Header().Set("Content-Range", "bytes 3-5/6")
				w.Header().Set("Content-Length", "3")
				switch mode {
				case "wrong-tag":
					w.Header().Set("ETag", `"two"`)
				case "wrong-range":
					w.Header().Set("Content-Range", "bytes 2-4/6")
				case "ignored-range":
					w.WriteHeader(200)
					return
				case "short":
					w.WriteHeader(206)
					return
				}
				w.WriteHeader(206)
				io.WriteString(w, "def")
			}))
			defer h.Close()
			req, e := http.NewRequestWithContext(t.Context(), "GET", h.URL, nil)
			if e != nil {
				t.Fatal(e)
			}
			var dst strings.Builder
			e = readSignedObject(*h.Client(), req, &dst)
			if mode == "resume" {
				if e != nil || dst.String() != "abcdef" || calls.Load() != 2 {
					t.Fatal(e, dst.String(), calls.Load())
				}
			} else if e == nil || dst.String() != "abc" || calls.Load() > 3 {
				t.Fatal(e, dst.String(), calls.Load())
			}
		})
	}
}

// Inspect the request deadline before the transport does any network I/O.
func TestPublicationDeadline(t *testing.T) {
	stop := errors.New("request inspected")
	var observed time.Time
	api, err := base.NewClient(base.Config{
		Endpoint: "https://example.invalid",
		Signer: func(req *http.Request) error {
			observed, _ = req.Context().Deadline()
			return stop
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := From(api, "/api/v1", "/")
	if err != nil {
		t.Fatal(err)
	}
	for _, send := range []func(context.Context, string) (Revision, error){c.Commit, c.Freeze} {
		observed = time.Time{}
		if _, err = send(t.Context(), Token()); !errors.Is(err, stop) || time.Until(observed) < 29*time.Minute || time.Until(observed) > 30*time.Minute {
			t.Fatalf("publication deadline %v: %v", observed, err)
		}
		short := time.Now().Add(10 * time.Second)
		ctx, cancel := context.WithDeadline(t.Context(), short)
		_, err = send(ctx, Token())
		cancel()
		if !errors.Is(err, stop) || !observed.Equal(short) {
			t.Fatalf("caller deadline %v: %v", observed, err)
		}
	}
}
