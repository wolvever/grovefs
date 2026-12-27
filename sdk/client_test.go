package grovefs

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	base "github.com/wolvever/base-go/sdk"
)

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
