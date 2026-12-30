package server

import (
	"net/http/httptest"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

func TestRemovedRoutes(t *testing.T) {
	s := Server{Token: "test", DB: store.Disk(t.TempDir()), Prefix: "test"}
	for _, route := range []string{"/api/v2/revisions/4da11b5c66e54b57ba684617a6c4d009/archive", "/api/v1/files", "/api/v1/snapshots", "/api/v2/sync/files", "/api/v2/sync/downloads", "/api/v2/snapshots"} {
		for _, method := range []string{"GET", "POST"} {
			r := httptest.NewRequest(method, route, nil)
			r.Header.Set("X-PackFS-Root", "/")
			r.Header.Set("Authorization", "Bearer test")
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != 404 {
				t.Errorf("%s %s returned %d", method, route, w.Code)
			}
		}
	}
}
