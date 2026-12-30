package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

// Set PACKFS_TEST_API=v1 or v2 in TestCloud. PACKFS_TEST_API_DIR contains
// before.zip and changes.zip, both with relative regular files. Keep each
// member below SmallFile so both versions can accept the same input.
// Set PACKFS_TEST_MULTIPART=1 to test signed upload and download as well.
func cloudAPI(t *testing.T, s Server, m *cloudStore, version string) {
	if version != "v1" && version != "v2" {
		t.Fatal("PACKFS_TEST_API must be v1 or v2")
	}
	c := &cloudHTTP{t: t, token: s.Token, version: version, m: m, head: "0"}
	c.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.client.Timeout = 2 * time.Minute
	s.Cache = tree.NewCache(64 << 20)
	// Use identical server-side transfers for ZIPs. Only the multipart trial
	// below enables the provider's signed endpoints.
	proxy := s
	proxy.DB = struct{ store.Store }{m}
	server := httptest.NewServer(proxy)
	defer server.Close()
	c.base = server.URL + "/api/" + version + "/"
	c.directory()
	if os.Getenv("PACKFS_TEST_MULTIPART") != "" {
		s.DB = trackedHTTPStore{m}
		direct := httptest.NewServer(s)
		defer direct.Close()
		c.base = direct.URL + "/api/" + version + "/"
		c.multipart()
	}
}

type cloudHTTP struct {
	t                                *testing.T
	client                           http.Client
	base, version, token, head       string
	m                                *cloudStore
	phase                            string
	start                            time.Time
	requests, sent, received, direct int
}

func (c *cloudHTTP) begin(op string) {
	c.phase, c.start = op, time.Now()
	c.requests, c.sent, c.received, c.direct = 0, 0, 0, 0
}

func (c *cloudHTTP) finish() {
	c.t.Logf("CLOUDHTTP %s", tree.JSON(map[string]any{
		"operation": c.phase, "version": c.version, "ms": float64(time.Since(c.start).Microseconds()) / 1000,
		"httpRequests": c.requests, "httpRequestBytes": c.sent, "httpResponseBytes": c.received,
		"providerRequests": c.direct, "get": c.m.gets.Swap(0), "put": c.m.puts.Swap(0),
		"read": c.m.in.Swap(0), "sent": c.m.out.Swap(0),
	}))
}

// Never follow a redirect with the API's bearer token. Keep provider
// URLs, headers and error bodies out of logs even when a transfer fails.
func (c *cloudHTTP) request(method, route string, payload []byte, target *packfs.Target, out any) http.Header {
	c.t.Helper()
	endpoint := c.base + route
	if target != nil {
		u, err := url.Parse(target.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			c.t.Fatal("invalid signed target")
		}
		endpoint = target.URL
		c.direct++
	}
	req, err := http.NewRequestWithContext(c.t.Context(), method, endpoint, bytes.NewReader(payload))
	if err != nil {
		c.t.Fatal("request construction")
	}
	if target == nil {
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("X-PackFS-Root", "/api-trial")
		if method == "POST" {
			req.Header.Set("Content-Type", "application/json")
		}
	} else {
		for k, v := range target.Headers {
			req.Header.Set(k, v)
		}
	}
	c.requests++
	c.sent += len(payload)
	res, err := c.client.Do(req)
	if err != nil {
		c.t.Fatalf("%s request failed %T", c.phase, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		c.t.Fatalf("%s response failed %T", c.phase, err)
	}
	c.received += len(raw)
	if res.StatusCode == http.StatusTemporaryRedirect && target == nil && route != "" && out == nil && method == "GET" {
		return res.Header
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		c.t.Fatalf("%s %s status %d", c.phase, method, res.StatusCode)
	}
	switch dst := out.(type) {
	case nil:
	case *[]byte:
		*dst = raw
	default:
		if json.Unmarshal(raw, dst) != nil {
			c.t.Fatalf("%s invalid response", c.phase)
		}
	}
	return res.Header
}

func (c *cloudHTTP) publish(method, route string, body []byte) {
	c.t.Helper()
	var rev packfs.Revision
	c.request(method, route, body, nil, &rev)
	if rev.ID == "" || rev.Parent != c.head || rev.ID == c.head {
		c.t.Fatalf("%s publication mismatch", c.phase)
	}
	c.head = rev.ID
}

func (c *cloudHTTP) commit(op packfs.RevisionOperation) {
	c.publish("POST", "revisions?baseRevision="+url.QueryEscape(c.head), tree.JSON(packfs.RevisionRequest{Operations: []packfs.RevisionOperation{op}}))
}

func (c *cloudHTTP) transfer(path string, data []byte, mpu bool) {
	plan := packfs.Upload{Operation: packfs.Operation{Path: path}}
	if c.version == "v1" {
		plan.Base = c.head
	}
	parts := [][]byte{data}
	if mpu {
		parts = [][]byte{data[:5<<20], data[5<<20:]}
		file := &packfs.File{Path: path, Size: int64(len(data)), Digest: packfs.Hash(data)}
		for _, b := range parts {
			plan.Parts = append(plan.Parts, packfs.Part{Kind: "blob", Size: int64(len(b)), Digest: packfs.Hash(b), File: file})
		}
	} else {
		plan.Parts = []packfs.Part{{Kind: "zip", Size: int64(len(data)), Digest: packfs.Hash(data)}}
	}
	var ticket packfs.Ticket
	c.request("POST", "uploads", tree.JSON(plan), nil, &ticket)
	if ticket.ID == "" || len(ticket.Targets) != len(parts) {
		c.t.Fatal("bad ticket")
	}
	complete := packfs.Completion{}
	route := "uploads/" + ticket.ID + "/"
	for i, b := range parts {
		to := ticket.Targets[i]
		if mpu {
			if !to.Multipart {
				c.t.Fatal("multipart required")
			}
			h := c.request("PUT", "", b, &to, nil)
			if h.Get("ETag") == "" {
				c.t.Fatal("missing ETag")
			}
			if complete.ETags == nil {
				complete.ETags = map[int]string{}
			}
			complete.ETags[i] = h.Get("ETag")
		} else {
			c.request("PUT", route+strconv.Itoa(i), b, nil, nil)
		}
	}
	if c.version == "v1" {
		c.publish("POST", route+"commit", tree.JSON(complete))
		return
	}
	op := packfs.RevisionOperation{Op: "import", Mode: "merge", Path: path, UploadID: ticket.ID, Completion: complete}
	if mpu {
		op.Op, op.Mode = "write", ""
	}
	c.commit(op)
}

func cloudMembers(t *testing.T, body []byte) map[string]string {
	t.Helper()
	r, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal("invalid ZIP")
	}
	out := map[string]string{}
	for _, m := range r.File {
		if m.FileInfo().IsDir() {
			continue
		}
		if out[m.Name] != "" || !m.Mode().IsRegular() || m.UncompressedSize64 > packfs.SmallFile {
			t.Fatal("unexpected ZIP member")
		}
		f, err := m.Open()
		if err != nil {
			t.Fatal("open ZIP member")
		}
		b, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			t.Fatal("read ZIP member")
		}
		out[m.Name] = packfs.Hash(b)
	}
	return out
}

func (c *cloudHTTP) directory() {
	load := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(os.Getenv("PACKFS_TEST_API_DIR"), name+".zip"))
		if err != nil {
			c.t.Fatalf("missing input %s.zip", name)
		}
		return b
	}
	before, edit := load("before"), load("changes")
	initial, changes := cloudMembers(c.t, before), cloudMembers(c.t, edit)
	if len(initial) == 0 || len(changes) == 0 {
		c.t.Fatal("empty fixture")
	}
	updated := maps.Clone(initial)
	maps.Copy(updated, changes)
	member := slices.Sorted(maps.Keys(changes))[0]
	const dir = "/store"
	path := dir + "/" + member
	c.t.Log("fixture", len(initial), len(changes), packfs.Hash(before), packfs.Hash(edit))
	c.begin("seed")
	if c.version == "v1" {
		c.transfer(dir, before, false)
	} else {
		c.publish("PUT", "files/content?format=zip&baseRevision=0&path="+url.QueryEscape(dir), before)
	}
	c.finish()
	first := c.head
	content := "files/content"
	if c.version == "v1" {
		content = "downloads"
	}
	get := func(op string, query string, want map[string]string) {
		c.begin(op)
		var b []byte
		c.request("GET", content+"?format=zip&path="+url.QueryEscape(dir)+query, nil, nil, &b)
		c.finish()
		if !maps.Equal(cloudMembers(c.t, b), want) {
			c.t.Fatalf("%s content mismatch", op)
		}
	}
	read := func(want string) {
		c.begin("read")
		var b []byte
		c.request("GET", content+"?path="+url.QueryEscape(path), nil, nil, &b)
		c.finish()
		if packfs.Hash(b) != want {
			c.t.Fatal("read content mismatch")
		}
	}
	for range 3 {
		var file packfs.File
		c.begin("stat")
		c.request("GET", "files/stat?path="+url.QueryEscape(path), nil, nil, &file)
		c.finish()
		if file.Path != path || file.Digest != initial[member] {
			c.t.Fatal("stat mismatch")
		}
		read(initial[member])
	}
	var entries packfs.Listing
	c.begin("list")
	c.request("GET", "files?path="+url.QueryEscape(dir)+"&recursive=true&limit=10000", nil, nil, &entries)
	c.finish()
	list := map[string]string{}
	for _, f := range entries.Files {
		if !f.Directory {
			list[strings.TrimPrefix(f.Path, dir+"/")] = f.Digest
		}
	}
	if entries.Revision != first || entries.Next != "" || !maps.Equal(list, initial) {
		c.t.Fatal("list mismatch")
	}
	get("zip", "", initial)
	c.begin("batch")
	c.transfer(dir, edit, false)
	c.finish()
	batch := c.head
	get("updated", "", updated)
	for i := range 3 {
		data := []byte("single edit " + strconv.Itoa(i))
		c.begin("write")
		if c.version == "v1" {
			var b bytes.Buffer
			z := zip.NewWriter(&b)
			f, e := z.Create(member)
			must(c.t, e)
			_, e = f.Write(data)
			must(c.t, e)
			must(c.t, z.Close())
			c.transfer(dir, b.Bytes(), false)
		} else {
			c.publish("PUT", "files/content?path="+url.QueryEscape(path)+"&baseRevision="+url.QueryEscape(c.head), data)
		}
		c.finish()
		read(packfs.Hash(data))
	}
	c.begin("restore")
	if c.version == "v1" {
		c.publish("POST", "files/copy", tree.JSON(packfs.Operation{Path: dir, To: dir, Revision: first, Base: c.head, Overwrite: true}))
	} else {
		c.commit(packfs.RevisionOperation{Op: "copy", Path: dir, Overwrite: true, From: &packfs.RevisionSource{Path: dir, Revision: first}})
	}
	c.finish()
	get("restored", "", initial)
	get("historical", "&revision="+url.QueryEscape(batch), updated)
}

func (c *cloudHTTP) multipart() {
	data := make([]byte, 5<<20+17)
	copy(data, "packfs")
	copy(data[5<<20-4:], "boundary")
	const path = "/large"
	c.begin("multipart")
	c.transfer(path, data, true)
	c.finish()
	c.begin("direct")
	var target packfs.Target
	if c.version == "v1" {
		c.request("GET", "downloads?format=direct&path="+url.QueryEscape(path), nil, nil, &target)
	} else {
		h := c.request("GET", "files/content?path="+url.QueryEscape(path), nil, nil, nil)
		target.URL = h.Get("Location")
	}
	var b []byte
	c.request("GET", "", nil, &target, &b)
	c.finish()
	if packfs.Hash(b) != packfs.Hash(data) {
		c.t.Fatal("signed download content mismatch")
	}
}

// TestCloud aborts unfinished uploads on exit, including a failed PUT.
type trackedHTTPStore struct{ *cloudStore }

func (m trackedHTTPStore) Start(ctx context.Context, k string) (string, error) {
	id, err := m.Multipart.Start(ctx, k)
	if err == nil {
		m.pending.Store(k, id)
	}
	return id, err
}
func (m trackedHTTPStore) Complete(ctx context.Context, k, id string, parts []store.UploadPart) error {
	err := m.Multipart.Complete(ctx, k, id, parts)
	if err == nil {
		m.pending.Delete(k)
	}
	return err
}
