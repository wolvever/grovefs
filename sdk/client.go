package packfs

import (
	"bufio"
	"bytes"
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
	"strings"
	"time"
)

// Client uses a signed control transport. A signed object
// transfer never receives the control transport's credentials.
type Client struct {
	transport     *base.Client
	prefix, root  string
	allowHTTP     bool
	streamChanges bool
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
	c, e := From(t, "/api/v1", root)
	if e == nil {
		c.allowHTTP = strings.HasPrefix(strings.ToLower(strings.TrimSpace(endpoint)), "http://")
		// From accepts a custom transport. Keep its configured JSON size
		// and timeout limits on Changes, which Open would bypass.
		c.streamChanges = true
	}
	return c, e
}
func From(t *base.Client, prefix, root string) (*Client, error) {
	if !Valid(root) || t == nil {
		return nil, Invalid
	}
	return &Client{transport: t, prefix: prefix, root: root}, nil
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

// StatWithRevision reads the current file or directory and its revision
// together. Use the revision as Base for a conditional write.
func (c *Client) StatWithRevision(ctx context.Context, p string) (File, string, error) {
	var f File
	req := c.req(http.MethodGet, "files/stat", query(p, ""))
	req.Header.Set("version", "v1")
	res, err := c.transport.Do(ctx, req, &f)
	if err != nil {
		return File{}, "", err
	}
	rev := res.Header.Get("X-Grove-Revision")
	if f.Path != p || !validID(rev) && !(rev == "0" && p == "/" && f.Directory) {
		return File{}, "", Invalid
	}
	return f, rev, nil
}

func (c *Client) List(ctx context.Context, p, rev, cursor string, limit int) (v Listing, e error) {
	e = c.listPage(ctx, p, rev, cursor, limit, &v)
	return
}
func (c *Client) listPage(ctx context.Context, p, rev, cursor string, limit int, out any) error {
	q := query(p, rev)
	q.Set("cursor", cursor)
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	return c.call(ctx, "GET", "files", q, nil, out)
}

// WriteListing writes one JSON Listing without building a second copy of
// the tree. On error, discard the partial document. A successful final
// page is the only way to get the closing delimiter.
func (c *Client) WriteListing(ctx context.Context, p, rev string, dst io.Writer) error {
	if dst == nil || !Valid(p) {
		return Invalid
	}
	out := bufio.NewWriter(dst)
	cursor := ""
	for {
		var page struct {
			Revision string
			Cursor   string
			Files    json.RawMessage
		}
		if err := c.listPage(ctx, p, rev, cursor, 10000, &page); err != nil {
			return err
		}
		// The transport has validated the JSON. Retain the encoded array so
		// a listing can forward new fields without re-encoding each row.
		data := page.Files
		if page.Revision == "" || rev != "" && page.Revision != rev || len(data) < 2 || data[0] != '[' ||
			page.Cursor != "" && (page.Cursor <= cursor || !Valid(page.Cursor) || !Under(page.Cursor, p)) {
			return Invalid
		}
		var paths []struct{ Path string }
		if json.Unmarshal(data, &paths) != nil || len(paths) > 10000 || len(paths) == 0 && (cursor != "" || page.Cursor != "") {
			return Invalid
		}
		last := cursor
		for _, entry := range paths {
			if entry.Path <= last || !Valid(entry.Path) || !Under(entry.Path, p) {
				return Invalid
			}
			last = entry.Path
		}
		if page.Cursor != "" && page.Cursor != last {
			return Invalid
		}
		items := bytes.TrimSpace(data[1 : len(data)-1])
		if cursor == "" {
			rev = page.Revision
			header, _ := json.Marshal(rev)
			if _, err := out.WriteString("{\"revision\":" + string(header) + ",\"files\":["); err != nil {
				return err
			}
		} else if err := out.WriteByte(','); err != nil {
			return err
		}
		if _, err := out.Write(items); err != nil {
			return err
		}
		if page.Cursor == "" {
			if _, err := out.WriteString("]}\n"); err != nil {
				return err
			}
			return out.Flush()
		}
		if err := out.Flush(); err != nil {
			return err
		}
		cursor = page.Cursor
	}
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
		if len(v.Files) == 0 {
			v.Files = page.Files
		} else {
			v.Files = append(v.Files, page.Files...)
		}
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
	req := c.req(http.MethodPost, route, q)
	if len(completion) > 0 && (len(completion[0].ETags) > 0 || len(completion[0].CRC32) > 0) {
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
	if i >= 0 && i < len(t.Targets) && t.Targets[i].Multipart {
		if src, ok := r.(interface {
			io.ReaderAt
			io.Seeker
		}); ok {
			if pos, e := src.Seek(0, io.SeekCurrent); e == nil {
				return retryPart(ctx, true, func() error { return c.put(ctx, t, i, io.NewSectionReader(src, pos, n), n, nil) })
			}
		}
	}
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
func (c *Client) Download(ctx context.Context, p, revision string, archive bool, w io.Writer) error {
	q := query(p, revision)
	if !archive || p == "/" && strings.HasPrefix(revision, "arc-") {
		q.Set("format", "auto")
	} else {
		q.Set("format", "zip")
	}
	res, e := c.transport.Open(ctx, c.req("GET", "downloads", q))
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
	e = c.call(ctx, "GET", "downloads", q, nil, &v)
	return
}

func (c *Client) KnownChunks(ctx context.Context, q ChunkQuery) (v ChunkKnown, e error) {
	if !Valid(q.Path) {
		return v, Invalid
	}
	e = c.call(ctx, "POST", "chunks/known", nil, q, &v)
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
