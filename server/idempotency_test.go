package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func TestIdempotencyHeader(t *testing.T) {
	db := store.NewSimStore(94)
	s := Server{DB: db, Token: packfs.Token(), Prefix: "v2", Keep: 8}
	h := httptest.NewServer(s)
	defer h.Close()
	write := func(want int, tokens ...string) string {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), "PUT", h.URL+"/api/v2/files/content?path=/f", strings.NewReader("data"))
		must(t, err)
		r.Header.Set("Authorization", "Bearer "+s.Token)
		r.Header.Set("X-PackFS-Root", "/")
		for _, key := range tokens {
			r.Header.Add("Idempotency-Key", key)
		}
		resp, err := h.Client().Do(r)
		must(t, err)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("got status %d, want %d", resp.StatusCode, want)
		}
		return resp.Header.Get(v2RevisionHeader)
	}
	write(400, "edit\xff")
	write(400, "edit\xff")
	write(400, "edit", "other")
	if db.Puts != 0 {
		t.Errorf("invalid keys made %d writes", db.Puts)
	}
	if id := write(200, "修改"); id == "" || write(200, "修改") != id {
		t.Fatal("valid UTF-8 key did not resolve to the same revision")
	}
}
