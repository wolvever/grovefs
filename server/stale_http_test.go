package server

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
)

func staleHTTP(t testing.TB) func() *httptest.ResponseRecorder {
	s := Server{DB: store.NewSimStore(42), Token: "test", Prefix: "test", Cache: tree.NewCache(4 << 20)}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, err := z.CreateHeader(&zip.FileHeader{Name: "a", Method: zip.Store})
	must(t, err)
	_, err = w.Write([]byte("token"))
	must(t, err)
	must(t, z.Close())
	_, err = s.Tree("/app").MergeZIP(t.Context(), "/", "0", "seed", bytes.NewReader(buf.Bytes()), "")
	must(t, err)
	r := httptest.NewRequest(http.MethodPatch, "/api/v2/files/content?path=%2F&baseRevision="+tree.ID(), bytes.NewReader(buf.Bytes()))
	r.Header.Set("Authorization", "Bearer "+s.Token)
	r.Header.Set("X-PackFS-Root", "/app")
	r.Header.Set("Idempotency-Key", "late")
	r.Header.Set("Content-Type", "application/zip")
	return func() *httptest.ResponseRecorder {
		r.Body = io.NopCloser(bytes.NewReader(buf.Bytes()))
		resp := httptest.NewRecorder()
		s.ServeHTTP(resp, r)
		return resp
	}
}

func TestStaleHTTP(t *testing.T) {
	r := staleHTTP(t)()
	const want = "{\"code\":\"Conflict\",\"message\":\"revision or path conflict\"}\n"
	if r.Code != http.StatusConflict || r.Header().Get("Content-Type") != "application/json" || r.Body.String() != want {
		t.Fatal("unexpected response", r.Code, r.Body.String())
	}
}

// Measure only the HTTP handler, without transport and dial time.
func BenchmarkStaleHTTP(b *testing.B) {
	run := staleHTTP(b)
	for b.Loop() {
		if run().Code != http.StatusConflict {
			b.Fatal("expected conflict")
		}
	}
}
