package packfs

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestSignedCheckout(t *testing.T) {
	var corrupt atomic.Bool
	body := "verified"
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" || r.Header.Get("X-PackFS-Root") != "" {
			t.Error("provider request carried control credentials")
		}
		if corrupt.Load() {
			io.WriteString(w, "damaged!")
			return
		}
		io.WriteString(w, body)
	}))
	defer provider.Close()
	token, rev := Token(), Token()
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Version") != "v2" || r.URL.Path != "/proxy/v2/files/content" || r.URL.Query().Get("revision") != rev ||
			r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-PackFS-Root") != "/scope" {
			t.Error("wrong control route, revision or credentials")
		}
		http.Redirect(w, r, provider.URL+"/signed-target", http.StatusTemporaryRedirect)
	}))
	defer control.Close()
	original, err := New(control.URL, token, "/scope", WithAPIVersion("v1"))
	if err != nil {
		t.Fatal(err)
	}
	client, err := From(original.transport, "/proxy/v1/", "/scope", WithAPIVersion("v2"))
	if err != nil {
		t.Fatal(err)
	}
	// Only this local test provider uses plain HTTP.
	client.allowHTTP = true
	info := File{Path: "/file", Size: int64(len(body)), Digest: Hash([]byte(body))}
	dst := filepath.Join(t.TempDir(), "out")
	out, err := client.CheckoutFile(t.Context(), info, rev, dst, false)
	if err != nil || out.Sent != info.Size || client.prefix != "/proxy/v2" {
		t.Fatal(out, err)
	}
	corrupt.Store(true)
	if _, err := client.CheckoutFile(t.Context(), info, rev, dst, true); err == nil {
		t.Fatal("accepted changed bytes")
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != body {
		t.Fatal("failed checkout replaced verified data", err)
	}
	entries, err := os.ReadDir(filepath.Dir(dst))
	if err != nil || len(entries) != 1 {
		t.Fatal("checkout left temporary data", err)
	}
}
