package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func TestV2FileContract(t *testing.T) {
	s := Server{DB: store.Disk(t.TempDir()), Token: packfs.Token(), Prefix: "v2", Keep: 8}
	host := httptest.NewServer(s)
	defer host.Close()
	do := func(method, route, token string, body io.Reader, want int, out any, contentType ...string) http.Header {
		t.Helper()
		r, e := http.NewRequestWithContext(t.Context(), method, host.URL+route, body)
		must(t, e)
		r.Header.Set("Authorization", "Bearer "+s.Token)
		r.Header.Set("X-PackFS-Root", "/")
		if len(contentType) > 0 {
			r.Header.Set("Content-Type", contentType[0])
		}
		if token != "" {
			r.Header.Set("Idempotency-Key", token)
		}
		resp, e := host.Client().Do(r)
		must(t, e)
		defer resp.Body.Close()
		raw, e := io.ReadAll(resp.Body)
		must(t, e)
		if resp.StatusCode != want {
			t.Fatalf("%s %s got %d want %d: %s", method, route, resp.StatusCode, want, raw)
		}
		switch v := out.(type) {
		case *[]byte:
			*v = raw
		case nil:
		default:
			must(t, json.Unmarshal(raw, out))
		}
		return resp.Header
	}
	bundle := func(files map[string]string) []byte {
		t.Helper()
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		var names []string
		for k := range files {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			w, e := z.Create(k)
			must(t, e)
			_, e = io.WriteString(w, files[k])
			must(t, e)
		}
		must(t, z.Close())
		return b.Bytes()
	}
	const target = "/api/v2/files/content?path="
	var v1, v2, v3 packfs.Revision
	body := bundle(map[string]string{"a/nested/hidden": "sub", "a.txt": "keep", "index.html": "one", "old.css": "remove"})
	do("PUT", target+"/store&baseRevision=0", "v2-seed", bytes.NewReader(body), 200, &v1, "application/zip")
	hdr := do("GET", "/api/v2/files/stat?path=/store/index.html", "", nil, 200, nil)
	if hdr.Get(v2RevisionHeader) != v1.ID || hdr.Get("ETag") == "" {
		t.Fatal("missing revision or ETag")
	}
	first := "/api/v2/files?path=/store&limit=1"
	var page packfs.Listing
	do("GET", first, "", nil, 200, &page)
	if page.Revision != v1.ID || len(page.Files) != 1 || page.Files[0].Path != "/store/a" || page.Next == "" {
		t.Fatalf("bad first page: %+v", page)
	}
	do("PUT", target+"/store/a-new&baseRevision="+v1.ID, "v2-other", strings.NewReader("new"), 200, &v2)
	cursor := url.QueryEscape(page.Next)
	do("GET", first+"&cursor="+cursor, "", nil, 200, &page)
	if page.Revision != v1.ID || len(page.Files) != 1 || page.Files[0].Path != "/store/a.txt" {
		t.Fatalf("cursor changed head or skipped a sibling: %+v", page)
	}
	do("GET", first+"&cursor="+cursor+"&revision="+v2.ID, "", nil, 400, nil)
	do("GET", first+"&cursor="+cursor+"&recursive=true", "", nil, 400, nil)

	edit := bundle(map[string]string{"index.html": "two"})
	var ticket packfs.Ticket
	plan := packfs.Upload{Operation: packfs.Operation{Path: "/store"}, Parts: []packfs.Part{{Kind: "zip", Digest: packfs.Hash(edit), Size: int64(len(edit))}}}
	do("POST", "/api/v2/uploads", "", bytes.NewReader(treeJSONV2(t, plan)), 200, &ticket)
	do("PUT", "/api/v1/uploads/"+ticket.ID+"/0", "", bytes.NewReader(edit), 404, nil)
	do("PUT", "/api/v2/uploads/"+ticket.ID+"/0", "", bytes.NewReader(edit), 200, nil)
	do("POST", "/api/v1/uploads/"+ticket.ID+"/commit", "", nil, 404, nil)

	req := packfs.RevisionRequest{Operations: []packfs.RevisionOperation{
		{Op: "import", Path: "/store", Mode: "merge", UploadID: ticket.ID},
		{Op: "delete", Path: "/store/missing"},
	}}
	to := "/api/v2/revisions?baseRevision=" + v2.ID
	do("POST", to, "v2-noop", bytes.NewReader(treeJSONV2(t, req)), 404, nil)
	var data []byte
	do("GET", target+"/store/index.html", "", nil, 200, &data)
	if string(data) != "one" {
		t.Fatalf("partial commit: %s", data)
	}
	req.Operations[1].Path = "/store/old.css"
	payload := treeJSONV2(t, req)
	do("POST", "/api/v2/revisions?baseRevision="+v1.ID, "v2-edit", bytes.NewReader(payload), 409, nil)
	header := do("POST", to, "v2-edit", bytes.NewReader(payload), 201, &v3)
	if header.Get("Location") != "/api/v2/revisions/"+v3.ID || v3.Parent != v2.ID {
		t.Fatal("bad publication receipt")
	}
	var replay packfs.Revision
	do("POST", to, "v2-edit", bytes.NewReader(payload), 201, &replay)
	if replay != v3 {
		t.Fatalf("retry published a different revision: %+v != %+v", replay, v3)
	}
	do("GET", "/api/v2/files/content?path=/store/index.html", "", nil, 200, &data)
	if string(data) != "two" {
		t.Fatalf("v1 did not see v2 files: %s", data)
	}
	do("GET", target+"/store/old.css", "", nil, 404, nil)
	changes := "/api/v2/revisions/" + v3.ID + "/changes?from=" + v2.ID + "&path=/store&limit=1"
	page = packfs.Listing{}
	do("GET", changes, "", nil, 200, &page)
	if len(page.Files) != 1 || len(page.Removed) != 0 || page.Next == "" {
		t.Fatalf("bad change page: %+v", page)
	}
	changes += "&cursor=" + url.QueryEscape(page.Next)
	page = packfs.Listing{}
	do("GET", changes, "", nil, 200, &page)
	if len(page.Files) != 0 || len(page.Removed) != 1 || page.Removed[0] != "/store/old.css" || page.Next != "" {
		t.Fatalf("bad removal page: %+v", page)
	}

	restore := packfs.RevisionRequest{Operations: []packfs.RevisionOperation{
		{Op: "copy", Path: "/store", From: &packfs.RevisionSource{Path: "/store", Revision: v1.ID}, Overwrite: true},
	}}
	var restored packfs.Revision
	do("POST", "/api/v2/revisions?baseRevision="+v3.ID, "v2-restore", bytes.NewReader(treeJSONV2(t, restore)), 201, &restored)
	if restored.Parent != v3.ID {
		t.Fatal("restore did not advance the head")
	}
	hdr = do("GET", target+"/store&revision="+restored.ID, "", nil, 200, &data)
	if hdr.Get("Content-Type") != "application/zip" {
		t.Fatal("directory did not return ZIP")
	}
	z, e := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	must(t, e)
	reader, e := z.Open("old.css")
	must(t, e)
	defer reader.Close()
	old, e := io.ReadAll(reader)
	must(t, e)
	if string(old) != "remove" {
		t.Fatal("restore lost a file")
	}
	do("GET", target+"/store/a-new", "", nil, 404, nil)
	header = do("HEAD", target+"/store", "", nil, 200, &data)
	if len(data) != 0 || header.Get("Content-Type") != "application/zip" {
		t.Fatal("directory HEAD must describe ZIP without a body")
	}
	do("GET", target+"/store&format=zip", "", nil, 400, nil)
	do("HEAD", target+"/store&format=direct", "", nil, 400, nil)
	selection := packfs.Selection{Path: "/store", Revision: restored.ID, Paths: []string{"/store/old.css"}}
	dataSelection := treeJSONV2(t, selection)
	do("POST", "/api/v2/files/content?format=zip", "", bytes.NewReader(dataSelection), 400, nil)
	do("POST", "/api/v2/files/content", "", bytes.NewReader(dataSelection), 200, &data)
	do("PUT", target+"/store&format=zip", "", bytes.NewReader(body), 400, nil)
	do("PUT", target+"/store", "", strings.NewReader("broken"), 400, nil, "application/zip")
	do("GET", target+"/store/old.css", "", nil, 200, &data)
	if string(data) != "remove" {
		t.Fatal("bad upload changed tree")
	}
	var stored packfs.Revision
	do("PUT", target+"/code.zip&baseRevision="+restored.ID, "raw-zip", bytes.NewReader(body), 200, &stored, "application/octet-stream")
	header = do("GET", target+"/code.zip", "", nil, 200, &data)
	if header.Get("Content-Type") != "application/octet-stream" || !bytes.Equal(data, body) {
		t.Fatal("raw ZIP file changed")
	}
	header = do("GET", target+"/", "", nil, 200, &data)
	if header.Get("Content-Type") != "application/zip" {
		t.Fatal("expected root ZIP")
	}
	if _, e = zip.NewReader(bytes.NewReader(data), int64(len(data))); e != nil {
		t.Fatal(e)
	}
}

func treeJSONV2(t *testing.T, v any) []byte {
	t.Helper()
	body, e := json.Marshal(v)
	must(t, e)
	return body
}

func TestSmallFileRanges(t *testing.T) {
	s, writer, _ := nodes(t, 2)
	ctx := t.Context()
	data := bytes.Repeat([]byte("abcdefghij"), 100)
	v, err := writer.Seed(ctx, map[string][]byte{"a": data})
	must(t, err)
	_, err = writer.WriteContent(ctx, "/a", v.ID, packfs.Token(), false, bytes.NewBufferString("new"), 3)
	must(t, err)
	get := func(span, validator string, code int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v2/files/content?path=/a&revision="+v.ID, nil)
		req.Header.Set("Authorization", "Bearer "+s.Token)
		req.Header.Set("X-PackFS-Root", "/apps/demo")
		req.Header.Set("Range", span)
		if validator != "" {
			req.Header.Set("If-Range", validator)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != code || rec.Header().Get(v2RevisionHeader) != v.ID {
			t.Fatalf("range %q gave %d, want %d for pinned revision", span, rec.Code, code)
		}
		return rec
	}
	r := get("bytes=1-7", "", 206)
	tag := r.Header().Get("ETag")
	if tag == "" || r.Header().Get("Content-Range") != "bytes 1-7/1000" ||
		r.Header().Get("Content-Length") != "7" || r.Body.String() != "bcdefgh" {
		t.Fatal("incorrect preview")
	}
	if get("bytes=-2", tag, 206).Body.String() != "ij" ||
		get("bytes=997-", tag, 206).Body.String() != "hij" ||
		get("bytes=1000-", "", 416).Header().Get("Content-Range") != "bytes */1000" ||
		get("bytes=-00", tag, 416).Header().Get("Content-Range") != "bytes */1000" {
		t.Fatal("incorrect suffix, resume or unsatisfied range")
	}
	for _, full := range []*httptest.ResponseRecorder{
		get("bytes=1-7", `"old"`, 200), get("bytes=-0", `"old"`, 200),
		get("units=1-3", "", 200), get("bytes=1-2,4-5", "", 200),
	} {
		if !bytes.Equal(full.Body.Bytes(), data) || full.Header().Get("X-PackFS-SHA256") == "" {
			t.Fatal("full response missing data or digest")
		}
	}
}
