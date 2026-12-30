package packfs

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestClientSelection(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/proxy/v2/files/stat" {
			t.Errorf("unexpected %s, version %q", r.URL.Path, r.Header.Get("Version"))
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	first, err := New(server.URL, Token(), "/")
	if err != nil {
		t.Fatal(first, err)
	}
	current, err := From(first.transport, "/proxy/v2/", "/")
	if err != nil {
		t.Fatal(err)
	}
	_, err = current.Stat(t.Context(), "/", "")
	if !missing(err) || requests.Load() != 1 {
		t.Fatal("unexpected fallback", err, requests.Load())
	}
}
