package packfs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	base "github.com/wolvever/base-go/sdk"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Client uses a signed control transport. A signed object
// transfer never receives the control transport's credentials.
type Client struct {
	transport    *base.Client
	prefix, root string
}

func New(endpoint, token, root string) (*Client, error) {
	signer, e := base.NewBearerSigner(token)
	if e != nil {
		return nil, e
	}
	t, e := base.NewClient(base.Config{Endpoint: endpoint, Signer: signer, UserAgent: "packfs-go/1"})
	if e != nil {
		return nil, e
	}
	return From(t, "/api/v1", root)
}
func From(t *base.Client, prefix, root string) (*Client, error) {
	if !Valid(root) || t == nil {
		return nil, Invalid
	}
	return &Client{t, prefix, root}, nil
}
func Token() string { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func (c *Client) req(method, route string, q url.Values) base.Request {
	return base.Request{Method: method, Path: c.prefix + "/" + route, Header: http.Header{"X-Grove-Root": {c.root}}, Query: q}
}
func (c *Client) call(ctx context.Context, method, route string, q url.Values, v, out any) error {
	req := c.req(method, route, q)
	req.Header.Set("version", "v1")
	if v != nil {
		b, e := base.JSONBody(v)
		if e != nil {
			return e
		}
		req.Body = b
		req.Header.Set("Content-Type", "application/json")
	}
	_, e := c.transport.Do(ctx, req, out)
	return e
}
func query(p, rev string) url.Values { return url.Values{"path": {p}, "revision": {rev}} }
func (c *Client) Stat(ctx context.Context, p, rev string) (f File, e error) {
	e = c.call(ctx, "GET", "files/stat", query(p, rev), nil, &f)
	return
}
func (c *Client) List(ctx context.Context, p, rev, cursor string, limit int) (v Listing, e error) {
	q := query(p, rev)
	q.Set("cursor", cursor)
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	e = c.call(ctx, "GET", "files", q, nil, &v)
	return
}
func (c *Client) Walk(ctx context.Context, p, rev string) (Listing, error) {
	v := Listing{Revision: rev}
	for {
		page, e := c.List(ctx, p, v.Revision, v.Next, 10000)
		if e != nil {
			return v, e
		}
		if page.Revision == "" || v.Revision != "" && v.Revision != page.Revision || page.Next != "" && page.Next <= v.Next {
			return v, Invalid
		}
		v.Revision = page.Revision
		v.Next = page.Next
		v.Files = append(v.Files, page.Files...)
		if v.Next == "" {
			return v, nil
		}
	}
}
func (c *Client) History(ctx context.Context) (v []Revision, e error) {
	e = c.call(ctx, "GET", "revisions", nil, nil, &v)
	return
}
func (c *Client) Revision(ctx context.Context, id string) (v Revision, e error) {
	if !validID(id) && !(len(id) == 36 && id[:4] == "arc-" && validID(id[4:])) {
		return v, Invalid
	}
	e = c.call(ctx, "GET", "revisions/"+id, nil, nil, &v)
	return
}
func (c *Client) Changes(ctx context.Context, p, since, rev string) (v Listing, e error) {
	q := query(p, rev)
	q.Set("since", since)
	e = c.call(ctx, "GET", "changes", q, nil, &v)
	return
}
func (c *Client) Apply(ctx context.Context, action string, op Operation) (rev Revision, e error) {
	if op.Token == "" {
		op.Token = Token()
	}
	switch action {
	case "create":
		e = c.call(ctx, "POST", "files", nil, op, &rev)
	case "copy", "move":
		e = c.call(ctx, "POST", "files/"+action, nil, op, &rev)
	case "delete":
		q := url.Values{"path": {op.Path}, "base": {op.Base}, "clientToken": {op.Token}, "recursive": {strconv.FormatBool(op.Recursive)}, "contentsOnly": {strconv.FormatBool(op.ContentsOnly)}}
		e = c.call(ctx, "DELETE", "files", q, nil, &rev)
	default:
		e = Invalid
	}
	return
}
func validID(id string) bool { _, e := hex.DecodeString(id); return e == nil && len(id) == 32 }
func (c *Client) Begin(ctx context.Context, u Upload) (v Ticket, e error) {
	e = c.call(ctx, "POST", "uploads", nil, u, &v)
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

// Commit verifies every byte. Freeze can copy a whole tree. Use the server's
// write budget for both operations, subject to shorter caller deadlines.
func (c *Client) publish(ctx context.Context, route string, q url.Values, completion ...Completion) (Revision, error) {
	var v Revision
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	req := c.req(http.MethodPost, route, q)
	if len(completion) > 0 && len(completion[0].ETags) > 0 {
		body, e := base.JSONBody(completion[0])
		if e != nil {
			return v, e
		}
		req.Body = body
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("version", "v1")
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
		return v, &failure
	}
	if len(b) > limit {
		return v, base.ErrBodyLimit
	}
	err = json.Unmarshal(b, &v)
	return v, err
}
func (c *Client) CommitWith(ctx context.Context, id string, v Completion) (Revision, error) {
	if !validID(id) {
		return Revision{}, Invalid
	}
	return c.publish(ctx, "uploads/"+id+"/commit", nil, v)
}
func (c *Client) Put(ctx context.Context, t Ticket, i int, r io.Reader, n int64) error {
	return c.put(ctx, t, i, r, n, nil)
}
func (c *Client) put(ctx context.Context, t Ticket, i int, r io.Reader, n int64, tag *string) error {
	if !validID(t.ID) || i < 0 || i >= len(t.Targets) {
		return Invalid
	}
	target := t.Targets[i]
	if target.Copied {
		return Invalid
	}
	if target.URL == "" {
		q := c.req("PUT", fmt.Sprintf("uploads/%s/%d", t.ID, i), nil)
		q.ContentLength = n
		q.Body = r
		q.Header.Set("Content-Type", "application/octet-stream")
		_, e := c.transport.Do(ctx, q, nil)
		return e
	}
	req, e := http.NewRequestWithContext(ctx, "PUT", target.URL, r)
	if e != nil || req.URL.Scheme != "https" || req.URL.User != nil {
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
	defer resp.Body.Close()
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
func (c *Client) Download(ctx context.Context, p, revision string, archive bool, w io.Writer) error {
	if (!archive && p != "/") || (archive && p == "/" && len(revision) == 36 && revision[:4] == "arc-") {
		t, err := c.Direct(ctx, p, revision)
		if err != nil {
			return err
		}
		if t.URL != "" {
			return downloadObject(ctx, t, w)
		}
	}
	return c.stream(ctx, p, revision, archive, w)
}
func (c *Client) stream(ctx context.Context, p, revision string, archive bool, w io.Writer) error {
	q := query(p, revision)
	if archive {
		q.Set("format", "zip")
	}
	res, e := c.transport.Open(ctx, c.req("GET", "downloads", q))
	if e != nil {
		return e
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("download HTTP %d", res.StatusCode)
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
	e = c.call(ctx, "GET", "downloads", q, nil, &v)
	return
}
func downloadObject(ctx context.Context, t Target, w io.Writer) error {
	req, e := http.NewRequestWithContext(ctx, "GET", t.URL, nil)
	if e != nil || req.URL.Scheme != "https" || req.URL.User != nil {
		return Invalid
	}
	for k, v := range t.Headers {
		req.Header.Set(k, v)
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		return errors.New("direct download failed")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("object download HTTP %d", res.StatusCode)
	}
	_, e = io.Copy(w, res.Body)
	return e
}
