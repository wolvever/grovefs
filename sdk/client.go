package packfs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	base "github.com/wolvever/base-go/sdk"
)

// Client uses a signed control transport. A signed object
// transfer never receives the control transport's credentials.
type Client struct {
	transport             *base.Client
	prefix, root, version string
	allowHTTP             bool
	streamChanges         bool
}

// A ClientOption applies to one client at construction time.
type ClientOption func(*Client)

// WithAPIVersion overrides PACKFS_API_VERSION. Use "v1" only for older test servers.
func WithAPIVersion(version string) ClientOption {
	return func(c *Client) { c.version = version }
}

// APIVersion reports the HTTP API selected when this client was created.
func (c *Client) APIVersion() string { return c.version }

func New(endpoint, token, root string, opts ...ClientOption) (*Client, error) {
	signer, e := base.NewBearerSigner(token)
	if e != nil {
		return nil, e
	}
	t, e := base.NewClient(base.Config{Endpoint: endpoint, Signer: signer, UserAgent: "packfs-go/1"})
	if e != nil {
		return nil, e
	}
	c, e := From(t, "", root, opts...)
	if e == nil {
		c.allowHTTP = strings.HasPrefix(strings.ToLower(strings.TrimSpace(endpoint)), "http://")
		// From accepts a custom transport. Keep its configured JSON size
		// and timeout limits on Changes, which Open would bypass.
		c.streamChanges = true
	}
	return c, e
}

// From uses a caller-supplied transport. An empty prefix uses /api/<version>.
// A version suffix is replaced. Other custom prefixes are used as supplied.
func From(t *base.Client, prefix, root string, opts ...ClientOption) (*Client, error) {
	if !Valid(root) || t == nil {
		return nil, Invalid
	}
	c := &Client{transport: t, root: root, version: os.Getenv("PACKFS_API_VERSION")}
	if c.version == "" {
		c.version = "v2"
	}
	for _, option := range opts {
		if option == nil {
			return nil, Invalid
		}
		option(c)
	}
	if c.version != "v2" && c.version != "v1" {
		return nil, fmt.Errorf("invalid PackFS API version %q: use v2 or v1", c.version)
	}
	prefix = strings.TrimSuffix(prefix, "/")
	switch {
	case prefix == "":
		prefix = "/api/" + c.version
	case strings.HasSuffix(prefix, "/v1"), strings.HasSuffix(prefix, "/v2"):
		prefix = prefix[:strings.LastIndexByte(prefix, '/')+1] + c.version
	}
	c.prefix = prefix
	return c, nil
}

// The optimized transfer protocol shares the selected API's credentials,
// root and version. It never retries a request on a different API.
func (c *Client) syncRoute(route string) string {
	if c.legacy() {
		return route
	}
	return "sync/" + route
}

func decodeHTTPError(res *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	var failure base.APIError
	_ = json.Unmarshal(b, &failure)
	failure.StatusCode = res.StatusCode
	if rid := res.Header.Get(base.DefaultRequestIDHeader); rid != "" {
		failure.RequestID = rid
	}
	if failure.Message == "" {
		failure.Message = http.StatusText(res.StatusCode)
	}
	return &failure
}
func Token() string { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func (c *Client) req(method, route string, q url.Values) base.Request {
	return base.Request{Method: method, Path: c.prefix + "/" + route, Header: http.Header{"X-PackFS-Root": {c.root}, "Version": {c.version}}, Query: q}
}
func (c *Client) json(ctx context.Context, method, route string, q url.Values, token string, input, out any) (base.Response, error) {
	req := c.req(method, route, q)
	if input != nil {
		body, err := base.JSONBody(input)
		if err != nil {
			return base.Response{}, err
		}
		req.Body = body
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Idempotency-Key", token)
		req.Retryable = true
	}
	return c.transport.Do(ctx, req, out)
}

func (c *Client) syncCall(ctx context.Context, method, route string, q url.Values, v, out any) error {
	_, err := c.json(ctx, method, c.syncRoute(route), q, "", v, out)
	return err
}

func query(p, rev string) url.Values { return url.Values{"path": {p}, "revision": {rev}} }
func validID(id string) bool         { _, e := hex.DecodeString(id); return e == nil && len(id) == 32 }

// Begin starts a native sync plan. Complete it with Put and Commit or CommitWith.
// To stage a file for Publish, use BeginUpload and PutPart instead.
func (c *Client) Begin(ctx context.Context, u Upload) (v Ticket, e error) {
	e = c.syncCall(ctx, "POST", "uploads", nil, u, &v)
	if e == nil && (!validID(v.ID) || len(v.Targets) != len(u.Parts)) {
		e = Invalid
	}
	return
}
func (c *Client) Commit(ctx context.Context, id string) (v Revision, e error) {
	if !validID(id) {
		return v, Invalid
	}
	return c.publish(ctx, "uploads/"+id+"/commit", nil)
}

// PathConflict names the first changed path. The APIError remains available
// through errors.As so callers can still handle all HTTP conflicts together.
type PathConflict struct {
	Base  string   `json:"base"`
	Head  string   `json:"head"`
	Paths []string `json:"conflicts"`
	cause error
}

func (e *PathConflict) Error() string {
	return "revision conflict at " + strings.Join(e.Paths, ", ") + " (head " + e.Head + ")"
}
func (e *PathConflict) Unwrap() error { return e.cause }

// Commit may stream the object for validation. Freeze can copy a whole tree. Use the server's
// write budget for both operations, subject to shorter caller deadlines.
func (c *Client) publish(ctx context.Context, route string, q url.Values, completion ...Completion) (Revision, error) {
	var v Revision
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	req := c.req(http.MethodPost, c.syncRoute(route), q)
	if len(completion) > 0 && (len(completion[0].ETags) > 0 || len(completion[0].CRC32) > 0) {
		body, e := base.JSONBody(completion[0])
		if e != nil {
			return v, e
		}
		req.Body = body
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.transport.Open(ctx, req)
	if err != nil {
		return v, err
	}
	defer res.Body.Close()
	const limit = 64 << 10
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return v, err
	}
	if res.StatusCode/100 != 2 {
		var failure base.APIError
		_ = json.Unmarshal(b, &failure)
		failure.StatusCode = res.StatusCode
		if rid := res.Header.Get(base.DefaultRequestIDHeader); rid != "" {
			failure.RequestID = rid
		}
		if failure.Message == "" {
			failure.Message = http.StatusText(res.StatusCode)
		}
		if res.StatusCode == http.StatusConflict {
			var conflict PathConflict
			if json.Unmarshal(b, &conflict) == nil && len(conflict.Paths) > 0 {
				conflict.cause = &failure
				return v, &conflict
			}
		}
		return v, &failure
	}
	if len(b) > limit {
		return v, base.ErrBodyLimit
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return Revision{}, err
	}
	if route == "archives" {
		if v.ID != "arc-"+q.Get("revision") {
			return Revision{}, Invalid
		}
	} else if !validID(v.ID) {
		return Revision{}, Invalid
	}
	return v, nil
}
func (c *Client) CommitWith(ctx context.Context, id string, v Completion) (Revision, error) {
	if !validID(id) {
		return Revision{}, Invalid
	}
	return c.publish(ctx, "uploads/"+id+"/commit", nil, v)
}
func (c *Client) Put(ctx context.Context, t Ticket, i int, r io.Reader, n int64) error {
	_, err := c.putPart(ctx, c.syncRoute("uploads"), t, i, r, n)
	return err
}

func (c *Client) putPart(ctx context.Context, route string, t Ticket, i int, r io.Reader, size int64) (string, error) {
	if !validID(t.ID) || i < 0 || i >= len(t.Targets) || size < 0 || r == nil {
		return "", Invalid
	}
	var tag string
	if t.Targets[i].Multipart {
		if src, ok := r.(interface {
			io.ReaderAt
			io.Seeker
		}); ok {
			if pos, err := src.Seek(0, io.SeekCurrent); err == nil {
				err = retryPart(ctx, true, func() error {
					return c.put(ctx, route, t, i, io.NewSectionReader(src, pos, size), size, &tag)
				})
				return tag, err
			}
		}
	}
	err := c.put(ctx, route, t, i, r, size, &tag)
	return tag, err
}

func (c *Client) put(ctx context.Context, route string, t Ticket, i int, r io.Reader, n int64, tag *string) error {
	if !validID(t.ID) || i < 0 || i >= len(t.Targets) {
		return Invalid
	}
	target := t.Targets[i]
	if target.Copied {
		return Invalid
	}
	if target.URL == "" {
		q := c.req("PUT", fmt.Sprintf("%s/%s/%d", route, t.ID, i), nil)
		q.ContentLength = n
		q.Body = r
		q.Header.Set("Content-Type", "application/octet-stream")
		_, e := c.transport.Do(ctx, q, nil)
		return e
	}
	req, e := http.NewRequestWithContext(ctx, "PUT", target.URL, r)
	if e != nil || (req.URL.Scheme != "https" && !(c.allowHTTP && req.URL.Scheme == "http")) || req.URL.User != nil {
		return Invalid
	}
	req.ContentLength = n
	for k, v := range target.Headers {
		req.Header.Set(k, v)
	}
	hc := http.Client{Timeout: 10 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, e := hc.Do(req)
	if e != nil {
		return transient{errors.New("object upload failed")}
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()
	}()
	if resp.StatusCode/100 != 2 {
		err := fmt.Errorf("object upload HTTP %d", resp.StatusCode)
		if resp.StatusCode == 429 || resp.StatusCode >= 500 || resp.StatusCode == 408 {
			return transient{err}
		}
		return err
	}
	if tag != nil {
		*tag = resp.Header.Get("ETag")
	}
	return nil
}
func (c *Client) syncDownload(ctx context.Context, p, revision string, archive bool, w io.Writer) error {
	q := query(p, revision)
	if !archive || p == "/" && strings.HasPrefix(revision, "arc-") {
		q.Set("format", "auto")
	} else {
		q.Set("format", "zip")
	}
	res, e := c.transport.Open(ctx, c.req("GET", c.syncRoute("downloads"), q))
	if e != nil {
		return e
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return decodeHTTPError(res)
	}
	if res.Header.Get("X-PackFS-Transfer") == "direct" {
		var target Target
		if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&target); err != nil {
			return err
		}
		return c.downloadObject(ctx, target, w)
	}
	_, e = io.Copy(w, res.Body)
	return e
}
func (c *Client) Freeze(ctx context.Context, revision string) (v Revision, e error) {
	if !validID(revision) {
		return v, Invalid
	}
	return c.publish(ctx, "archives", query("/", revision))
}
func (c *Client) Direct(ctx context.Context, p, rev string) (v Target, e error) {
	q := query(p, rev)
	q.Set("format", "direct")
	e = c.syncCall(ctx, "GET", "downloads", q, nil, &v)
	return
}

func (c *Client) KnownChunks(ctx context.Context, q ChunkQuery) (v ChunkKnown, e error) {
	if !Valid(q.Path) {
		return v, Invalid
	}
	e = c.syncCall(ctx, "POST", "chunks/known", nil, q, &v)
	return
}
func (c *Client) downloadObject(ctx context.Context, t Target, w io.Writer) error {
	req, e := http.NewRequestWithContext(ctx, "GET", t.URL, nil)
	if e != nil || (req.URL.Scheme != "https" && !(c.allowHTTP && req.URL.Scheme == "http")) || req.URL.User != nil {
		return Invalid
	}
	for k, v := range t.Headers {
		req.Header.Set(k, v)
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return readSignedObject(client, req, w)
}

type bodyReader struct {
	io.Reader
	err error
}

func (r *bodyReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.err = err
	return n, err
}

// The destination can be a pipe. Resume only at the next unwritten byte
// of the same immutable object. Never append a full response to a prefix.
func readSignedObject(client http.Client, req *http.Request, w io.Writer) error {
	var offset, size int64
	var tag string
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		}
		res, e := client.Do(req)
		if e != nil {
			if err := req.Context().Err(); err != nil {
				return err
			}
			return errors.New("direct download failed")
		}
		if attempt == 0 {
			if res.StatusCode != 200 {
				res.Body.Close()
				return fmt.Errorf("object download HTTP %d", res.StatusCode)
			}
			size, tag = res.ContentLength, res.Header.Get("ETag")
		} else if res.StatusCode != 206 || res.ContentLength != size-offset || res.Header.Get("ETag") != tag || res.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", offset, size-1, size) {
			res.Body.Close()
			return errors.New("unexpected response while resuming download")
		}
		body := &bodyReader{Reader: res.Body}
		n, e := io.Copy(w, body)
		res.Body.Close()
		if e != nil && !errors.Is(body.err, io.ErrUnexpectedEOF) {
			return e
		}
		offset += n
		if e == nil && size >= 0 && offset != size {
			e = io.ErrUnexpectedEOF
		}
		if !errors.Is(e, io.ErrUnexpectedEOF) || attempt >= 2 || offset >= size || tag == "" || strings.HasPrefix(tag, "W/") {
			return e
		}
		if err := req.Context().Err(); err != nil {
			return err
		}
	}
}
