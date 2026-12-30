package server

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func TestSyncRouteIsolation(t *testing.T) {
	s := Server{DB: store.Disk(t.TempDir()), Token: packfs.Token(), Prefix: "routing"}
	request := func(method, path string, body []byte, code int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+s.Token)
		r.Header.Set("X-PackFS-Root", "/")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, w.Code, code, w.Body)
		}
		return w.Body.Bytes()
	}

	const native = "/api/v2/sync/"
	const staged = "/api/v2/uploads/"
	data := []byte("sync")
	file := packfs.File{Path: "/file", Size: int64(len(data)), Digest: packfs.Hash(data)}
	plan := packfs.Upload{Operation: packfs.Operation{Path: file.Path}, Parts: []packfs.Part{
		{Kind: "blob", File: &file, Digest: file.Digest, Size: file.Size},
	}}
	body, err := json.Marshal(plan)
	must(t, err)
	var upload, sync packfs.Ticket
	must(t, json.Unmarshal(request("POST", "/api/v2/uploads", body, 200), &upload))
	must(t, json.Unmarshal(request("POST", native+"uploads", body, 200), &sync))
	request("PUT", staged+sync.ID+"/0", data, 404)
	request("PUT", native+"uploads/"+upload.ID+"/0", data, 404)
	request("POST", native+"uploads/"+upload.ID+"/commit", nil, 404)
	request("PUT", native+"uploads/"+sync.ID+"/0", data, 200)
	var rev packfs.Revision
	must(t, json.Unmarshal(request("POST", native+"uploads/"+sync.ID+"/commit", nil, 200), &rev))
	request("GET", native+"revisions/"+rev.ID, nil, 200)
	for _, route := range []string{native + "downloads", "/api/v2/files/content", "/api/v1/downloads"} {
		if got := request("GET", route+"?path=/file", nil, 200); !bytes.Equal(got, data) {
			t.Fatalf("%s returned %q", route, got)
		}
	}
	request("POST", native+"archives?revision="+rev.ID, nil, 200)
	request("GET", native+"revisions/arc-"+rev.ID, nil, 200)
	request("GET", native+"files?revision=arc-"+rev.ID, nil, 200)
	request("GET", "/api/v2/files?revision=arc-"+rev.ID, nil, 400)
	request("GET", native+"files?path=/&path=/file", nil, 400)
	request("GET", native+"revisions", nil, 404)
	request("GET", native+"snapshots", nil, 404)
	request("PUT", native+"snapshots/old", nil, 404)
	request("POST", native+"files", body, 404)
	request("DELETE", native+"files?path=/file", nil, 404)
}
