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
	"strings"
	"sync/atomic"
	"time"

	base "github.com/wolvever/base-go/sdk"
	"github.com/wolvever/packfs/api"
)

// Client uses a signed control transport. A signed object
// transfer never receives the control transport's credentials.
type Client struct {
	transport     *base.Client
	prefix, root  string
	allowHTTP     bool
	streamChanges bool
	verifiedEdits *atomic.Int32 // 0 unknown, 1 supported, -1 legacy
}

func New(endpoint, token, root string) (*Client, error) {
	signer, e := base.NewBearerSigner(token)
	if e != nil {
		return nil, e
	}
	t, e := base.NewClient(base.Config{Endpoint: endpoint, Signer: signer, UserAgent: "packfs-go/2"})
	if e != nil {
		return nil, e
	}
	c, e := From(t, "", root)
	if e == nil {
		c.allowHTTP = strings.HasPrefix(strings.ToLower(strings.TrimSpace(endpoint)), "http://")
		// From accepts a custom transport. Keep its configured JSON size
		// and timeout limits on Changes, which Open would bypass.
		c.streamChanges = true
	}
	return c, e
}

// From uses a supplied transport. An empty prefix selects /api/v2.
func From(t *base.Client, prefix, root string) (*Client, error) {
	if !Valid(root) || t == nil {
		return nil, Invalid
	}
	prefix = strings.TrimSuffix(prefix, "/")
	if prefix == "" {
		prefix = "/api/v2"
	}
	return &Client{transport: t, root: root, prefix: prefix, verifiedEdits: new(atomic.Int32)}, nil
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
	return base.Request{Method: method, Path: c.prefix + "/" + route, Header: http.Header{"X-PackFS-Root": {c.root}}, Query: q}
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
	_, err := c.json(ctx, method, route, q, "", v, out)
	return err
}

func query(p, rev string) url.Values { return url.Values{"path": {p}, "revision": {rev}} }
func validID(id string) bool         { return api.ValidID(id) }

// Begin starts a native sync plan. Complete it with Put and Commit or CommitWith.
// To stage a file for Publish, use BeginUpload and PutPart instead.
func (c *Client) Begin(ctx context.Context, u Upload) (v Ticket, e error) {
	e = c.syncCall(ctx, "POST", "uploads", url.Values{"mode": {"sync"}}, u, &v)
	if e == nil && (!validID(v.ID) || len(v.Targets) != len(u.Parts)) {
		e = Invalid
	}
	return
}
func (c *Client) Commit(ctx context.Context, id string) (v Revision, e error) {
	if !validID(id) {
		return v, Invalid
	}
	return c.publish(ctx, id)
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

func (c *Client) publish(ctx context.Context, id string, completion ...Completion) (Revision, error) {
	var v Revision
	if err := c.postTransfer(ctx, "revisions", url.Values{"uploadId": {id}}, &v, completion...); err != nil {
		return Revision{}, err
	}
	if !validID(v.ID) {
		return Revision{}, Invalid
	}
	return v, nil
}

// Validation can read a full upload. Respect a shorter caller deadline.
func (c *Client) postTransfer(ctx context.Context, route string, q url.Values, out any, completion ...Completion) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	req := c.req(http.MethodPost, route, q)
	if len(completion) > 0 && (len(completion[0].ETags) > 0 || len(completion[0].CRC32) > 0) {
		body, e := base.JSONBody(completion[0])
		if e != nil {
			return e
		}
		req.Body = body
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.transport.Open(ctx, req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	const limit = 64 << 10
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return err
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
				return &conflict
			}
		}
		return &failure
	}
	if len(b) > limit {
		return base.ErrBodyLimit
	}
	return json.Unmarshal(b, out)
}

func (c *Client) CommitWith(ctx context.Context, id string, v Completion) (Revision, error) {
	if !validID(id) {
		return Revision{}, Invalid
	}
	return c.publish(ctx, id, v)
}
func (c *Client) Put(ctx context.Context, t Ticket, i int, r io.Reader, n int64) error {
	_, err := c.putPart(ctx, "uploads", t, i, r, n)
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
	if e != nil || req.URL.Host == "" || req.URL.Opaque != "" || req.URL.Fragment != "" || (req.URL.Scheme != "https" && !(c.allowHTTP && req.URL.Scheme == "http")) || req.URL.User != nil {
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

func (c *Client) KnownChunks(ctx context.Context, q ChunkQuery) (v ChunkKnown, e error) {
	if !Valid(q.Path) {
		return v, Invalid
	}
	e = c.syncCall(ctx, "POST", "uploads/chunks", nil, q, &v)
	return
}
func (c *Client) downloadObject(ctx context.Context, location string, w io.Writer) error {
	req, e := http.NewRequestWithContext(ctx, "GET", location, nil)
	if e != nil || req.URL.Host == "" || req.URL.Opaque != "" || req.URL.Fragment != "" || (req.URL.Scheme != "https" && !(c.allowHTTP && req.URL.Scheme == "http")) || req.URL.User != nil {
		return Invalid
	}
	// Build a fresh request so the provider never receives PackFS credentials.
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return readSignedObject(client, req, w)
}

// Follow single wrappers only. A joined error can also contain a
// destination flush failure or a failed integrity check.
func wrapsOnly(err, cause error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if err == cause {
			return true
		}
	}
	return false
}

type bodyReader struct {
	io.Reader
	left      int64
	truncated error
}

func (r *bodyReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	// A chunked resume has no Content-Length. Never write beyond the
	// original object's size, even if extra bytes arrive with EOF.
	if r.left >= 0 {
		if int64(n) > r.left {
			return int(r.left), Invalid
		}
		r.left -= int64(n)
	}
	if err != nil && wrapsOnly(err, io.ErrUnexpectedEOF) {
		// Give this read its own error. Write can independently return
		// io.ErrUnexpectedEOF on the same chunk.
		r.truncated = fmt.Errorf("object read: %w", err)
		return n, r.truncated
	}
	return n, err
}

// A full download does not need a validator. Only resume with one
// unambiguous tag. Keep unquoted provider tags and quoted commas.
func resumeTag(h http.Header) string {
	tags := h.Values("ETag")
	if len(tags) != 1 {
		return ""
	}
	tag := tags[0]
	if len(tag) >= 2 && tag[0] == '"' && tag[len(tag)-1] == '"' && !strings.Contains(tag[1:len(tag)-1], `"`) {
		return tag
	}
	if tag == "*" || strings.HasPrefix(tag, "W/") || strings.ContainsAny(tag, "\" ,\t") {
		return ""
	}
	return tag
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
			if len(res.Header.Values("Content-Range")) != 0 {
				res.Body.Close()
				return Invalid
			}
			size, tag = res.ContentLength, resumeTag(res.Header)
		} else if ranges := res.Header.Values("Content-Range"); res.StatusCode != 206 ||
			res.ContentLength >= 0 && res.ContentLength != size-offset || resumeTag(res.Header) != tag ||
			len(ranges) != 1 || ranges[0] != fmt.Sprintf("bytes %d-%d/%d", offset, size-1, size) {
			res.Body.Close()
			return errors.New("unexpected response while resuming download")
		}
		body := &bodyReader{Reader: res.Body, left: size - offset}
		n, e := io.Copy(w, body)
		closeErr := res.Body.Close()
		if e != nil && !wrapsOnly(e, body.truncated) {
			return e
		}
		if closeErr != nil {
			return closeErr
		}
		offset += n
		if e == nil && size >= 0 && offset != size {
			e = io.ErrUnexpectedEOF
		}
		if e == nil || attempt >= 2 || offset >= size || tag == "" {
			return e
		}
		if err := req.Context().Err(); err != nil {
			return err
		}
	}
}
