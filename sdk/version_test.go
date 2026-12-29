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
		if r.URL.Path != "/proxy/v2/files/stat" || r.Header.Get("Version") != "v2" {
			t.Errorf("unexpected %s, version %q", r.URL.Path, r.Header.Get("Version"))
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	t.Setenv("PACKFS_API_VERSION", "v1")
	first, err := New(server.URL, Token(), "/")
	if err != nil || first.APIVersion() != "v1" {
		t.Fatal(first, err)
	}
	current, err := From(first.transport, "/proxy/v1/", "/", WithAPIVersion("v2"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = current.Stat(t.Context(), "/", "")
	if !missing(err) || requests.Load() != 1 {
		t.Fatal("unexpected fallback", err, requests.Load())
	}
	old, err := From(first.transport, "/proxy", "/")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PACKFS_API_VERSION", "")
	next, err := From(first.transport, "/proxy", "/")
	if err != nil {
		t.Fatal(err)
	}
	if old.prefix != "/proxy" || next.prefix != "/proxy" || next.APIVersion() != "v2" || old.localKey("cache", ".", "/") == next.localKey("cache", ".", "/") {
		t.Fatal("custom transport shared upload state between versions")
	}
	t.Setenv("PACKFS_API_VERSION", "invalid")
	if _, err = New(server.URL, Token(), "/"); err == nil {
		t.Fatal("accepted invalid environment")
	}
	if _, err = From(first.transport, "", "/", WithAPIVersion("")); err == nil {
		t.Fatal("accepted empty override")
	}
}
