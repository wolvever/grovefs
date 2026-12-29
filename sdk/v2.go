package packfs

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	base "github.com/wolvever/base-go/sdk"
)

// V2Client serves file operations, revision publication and staged transfers.
// Client.Sync and Client.SyncChanges continue to use the native sync protocol.
type V2Client struct {
	control Client
}

// V2 uses the same credentials, transport and root as c. A prefix ending in
// /v1 selects its /v2 sibling. A custom prefix without /v1 is kept as supplied.
func (c *Client) V2() *V2Client {
	control := *c
	control.prefix = strings.TrimSuffix(control.prefix, "/")
	if prefix, ok := strings.CutSuffix(control.prefix, "/v1"); ok {
		control.prefix = prefix + "/v2"
	}
	return &V2Client{control: control}
}

func (c *V2Client) req(method, route string, q url.Values) base.Request {
	req := c.control.req(method, route, q)
	req.Header.Set("version", "v2")
	return req
}

func (c *V2Client) json(ctx context.Context, method, route string, q url.Values, token string, input, out any) (base.Response, error) {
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
	return c.control.transport.Do(ctx, req, out)
}

func revisionID(id string) bool { return id == "0" || validID(id) }

func (c *V2Client) Stat(ctx context.Context, p, revision string) (File, error) {
	file, _, err := c.StatWithRevision(ctx, p, revision)
	return file, err
}

// StatWithRevision returns the resolved revision, including on a head read.
func (c *V2Client) StatWithRevision(ctx context.Context, p, revision string) (File, string, error) {
	var file File
	res, err := c.json(ctx, http.MethodGet, "files/stat", query(p, revision), "", nil, &file)
	if err != nil {
		return File{}, "", err
	}
	id := res.Header.Get("X-PackFS-Revision")
	if file.Path != p || !revisionID(id) || revision != "" && id != revision {
		return File{}, "", Invalid
	}
	return file, id, nil
}

// List returns one page. Pass Next and the returned Revision to continue.
func (c *V2Client) List(ctx context.Context, p, revision, cursor string, recursive bool, limit int) (Listing, error) {
	q := query(p, revision)
	q.Set("recursive", strconv.FormatBool(recursive))
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if limit != 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var page Listing
	_, err := c.json(ctx, http.MethodGet, "files", q, "", nil, &page)
	if err == nil && (!revisionID(page.Revision) || revision != "" && page.Revision != revision ||
		page.Next != "" && (page.Next == cursor || len(page.Files) == 0)) {
		err = Invalid
	}
	return page, err
}

// WriteListing writes one JSON listing while holding only one page in memory.
// Discard partial output on error.
func (c *V2Client) WriteListing(ctx context.Context, p, revision string, recursive bool, dst io.Writer) error {
	if dst == nil || !Valid(p) {
		return Invalid
	}
	out := bufio.NewWriter(dst)
	cursor, last := "", ""
	objects := 0
	for {
		page, err := c.List(ctx, p, revision, cursor, recursive, 10000)
		if err != nil {
			return err
		}
		if cursor == "" {
			revision = page.Revision
			if _, err := fmt.Fprintf(out, "{\"revision\":%q,\"files\":[", revision); err != nil {
				return err
			}
		}
		for _, f := range page.Files {
			if !Valid(f.Path) || !Under(f.Path, p) || f.Path <= last || objects >= MaxFiles+MaxDirectories {
				return Invalid
			}
			if objects > 0 {
				if err := out.WriteByte(','); err != nil {
					return err
				}
			}
			data, err := json.Marshal(f)
			if err != nil {
				return err
			}
			if _, err := out.Write(data); err != nil {
				return err
			}
			last = f.Path
			objects++
		}
		cursor = page.Next
		if cursor == "" {
			if _, err := out.WriteString("]}\n"); err != nil {
				return err
			}
			return out.Flush()
		}
		if err := out.Flush(); err != nil {
			return err
		}
	}
}

// Download streams one file or a directory ZIP. A signed target receives only
// the provider URL. The control transport never follows provider redirects.
func (c *V2Client) Download(ctx context.Context, p, revision string, archive bool, dst io.Writer) error {
	if dst == nil {
		return Invalid
	}
	q := query(p, revision)
	accept := "application/octet-stream"
	if archive {
		q.Set("format", "zip")
		accept = "application/zip"
	}
	req := c.req(http.MethodGet, "files/content", q)
	req.Header.Set("Accept", accept)
	res, err := c.control.transport.Open(ctx, req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusTemporaryRedirect {
		u := res.Header.Get("Location")
		parsed, err := url.Parse(u)
		if err != nil || parsed.Host == "" || parsed.Opaque != "" || parsed.Fragment != "" {
			return Invalid
		}
		res.Body.Close()
		return c.control.downloadObject(ctx, Target{URL: u}, dst)
	}
	if res.StatusCode != http.StatusOK {
		return decodeHTTPError(res)
	}
	_, err = io.Copy(dst, res.Body)
	return err
}

func v2Token(token string) string {
	if token == "" {
		return Token()
	}
	return token
}

// WriteContent publishes regular file bytes or atomically replaces a directory
// with the contents of a ZIP. Supply the same key and bytes to retry a write.
func (c *V2Client) WriteContent(ctx context.Context, p, expected, token string, archive bool, body io.Reader, size int64) (Revision, error) {
	var rev Revision
	if size < 0 || body == nil {
		return rev, Invalid
	}
	q := url.Values{"path": {p}}
	if expected != "" {
		q.Set("baseRevision", expected)
	}
	t := "application/octet-stream"
	if archive {
		q.Set("format", "zip")
		t = "application/zip"
	}
	req := c.req(http.MethodPut, "files/content", q)
	req.Header.Set("Content-Type", t)
	req.Header.Set("Idempotency-Key", v2Token(token))
	req.ContentLength, req.Body = size, body
	req.Retryable = true
	return c.readRevision(ctx, req)
}

func (c *V2Client) Mkdir(ctx context.Context, p, expected, token string) (Revision, error) {
	var rev Revision
	_, err := c.json(ctx, http.MethodPost, "files", v2Base(expected), v2Token(token), map[string]string{"path": p, "type": "directory"}, &rev)
	return rev, err
}

func (c *V2Client) Remove(ctx context.Context, p, expected, token string, recursive, contentsOnly bool) (Revision, error) {
	var rev Revision
	q := v2Base(expected)
	q.Set("path", p)
	q.Set("recursive", strconv.FormatBool(recursive))
	q.Set("contentsOnly", strconv.FormatBool(contentsOnly))
	_, err := c.json(ctx, http.MethodDelete, "files", q, v2Token(token), nil, &rev)
	return rev, err
}

func (c *V2Client) History(ctx context.Context) ([]Revision, error) {
	var out []Revision
	_, err := c.json(ctx, http.MethodGet, "revisions", nil, "", nil, &out)
	return out, err
}

func (c *V2Client) Revision(ctx context.Context, id string) (Revision, error) {
	var rev Revision
	if !revisionID(id) {
		return rev, Invalid
	}
	_, err := c.json(ctx, http.MethodGet, "revisions/"+id, nil, "", nil, &rev)
	return rev, err
}

// ChangesPage compares two retained revisions. Next is an opaque cursor.
func (c *V2Client) ChangesPage(ctx context.Context, p, from, to, cursor string, limit int) (Listing, error) {
	var page Listing
	if !revisionID(from) || !revisionID(to) {
		return page, Invalid
	}
	q := url.Values{"path": {p}, "from": {from}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if limit != 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	_, err := c.json(ctx, http.MethodGet, "revisions/"+to+"/changes", q, "", nil, &page)
	if err == nil && (page.Revision != to || page.Next != "" && (page.Next == cursor || len(page.Files)+len(page.Removed) == 0)) {
		err = Invalid
	}
	return page, err
}

func (c *V2Client) Changes(ctx context.Context, p, from, to string) (Listing, error) {
	var out Listing
	if to == "" {
		_, id, err := c.StatWithRevision(ctx, "/", "")
		if err != nil {
			return out, err
		}
		to = id
	}
	out.Revision = to
	for {
		page, err := c.ChangesPage(ctx, p, from, to, out.Next, 10000)
		if err != nil {
			return Listing{}, err
		}
		out.Files = append(out.Files, page.Files...)
		out.Removed = append(out.Removed, page.Removed...)
		if len(out.Files)+len(out.Removed) > 2*(MaxFiles+MaxDirectories) {
			return Listing{}, Invalid
		}
		out.Next = page.Next
		if out.Next == "" {
			if out.Files == nil {
				out.Files = []File{}
			}
			return out, nil
		}
	}
}

func v2Base(expected string) url.Values {
	q := url.Values{}
	if expected != "" {
		q.Set("baseRevision", expected)
	}
	return q
}

// Publish atomically applies a batch. It can include staged uploads.
func (c *V2Client) Publish(ctx context.Context, expected, token string, input RevisionRequest) (Revision, error) {
	req := c.req(http.MethodPost, "revisions", v2Base(expected))
	req.Header.Set("Idempotency-Key", v2Token(token))
	req.Header.Set("Content-Type", "application/json")
	body, err := base.JSONBody(input)
	if err != nil {
		return Revision{}, err
	}
	req.Body, req.Retryable = body, true
	return c.readRevision(ctx, req)
}

func (c *V2Client) readRevision(ctx context.Context, req base.Request) (Revision, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	res, err := c.control.transport.Open(ctx, req)
	if err != nil {
		return Revision{}, err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return Revision{}, decodeHTTPError(res)
	}
	const max = 64 << 10
	data, err := io.ReadAll(io.LimitReader(res.Body, max+1))
	if err != nil {
		return Revision{}, err
	}
	var rev Revision
	if len(data) > max || json.Unmarshal(data, &rev) != nil || !validID(rev.ID) {
		return Revision{}, Invalid
	}
	return rev, nil
}

// Begin stages one archive or regular file. Transfers do not change the head.
func (c *V2Client) Begin(ctx context.Context, upload Upload) (Ticket, error) {
	return c.ticket(ctx, "uploads", "", upload)
}

// Resume renews transfer targets for the same plan and unexpired upload.
func (c *V2Client) Resume(ctx context.Context, id string, upload Upload) (Ticket, error) {
	if !validID(id) {
		return Ticket{}, Invalid
	}
	return c.ticket(ctx, "uploads/"+id+"/resume", id, upload)
}

func (c *V2Client) ticket(ctx context.Context, route, id string, upload Upload) (Ticket, error) {
	var t Ticket
	_, err := c.json(ctx, http.MethodPost, route, nil, "", upload, &t)
	if err == nil && (!validID(t.ID) || id != "" && t.ID != id || len(t.Targets) != len(upload.Parts)) {
		err = Invalid
	}
	return t, err
}

// PutPart sends one zero-based part and returns its provider ETag, if any.
// For repeatable multipart bodies, the SDK retries that part in place.
func (c *V2Client) PutPart(ctx context.Context, t Ticket, i int, r io.Reader, size int64) (string, error) {
	if !validID(t.ID) || i < 0 || i >= len(t.Targets) || size <= 0 || r == nil {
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
					return c.control.put(ctx, t, i, io.NewSectionReader(src, pos, size), size, &tag)
				})
				return tag, err
			}
		}
	}
	err := c.control.put(ctx, t, i, r, size, &tag)
	return tag, err
}

// StageFile sends a local regular file and returns the write operation for
// Publish. The file must remain unchanged until transfer finishes.
func (c *V2Client) StageFile(ctx context.Context, local, remote string, partMiB, workers int) (RevisionOperation, error) {
	var op RevisionOperation
	if !Valid(remote) || remote == "/" {
		return op, Invalid
	}
	info, err := os.Lstat(local)
	if err != nil {
		return op, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return op, Invalid
	}
	source := item{File: File{Path: remote}, local: local}
	var planned atomic.Int64
	if err := source.inspectRegular(ctx, info, &Options{PartMiB: partMiB}, stamp{}, &planned); err != nil {
		return op, err
	}
	upload := Upload{Operation: Operation{Path: remote}}
	split(&upload, source)
	if len(upload.Parts) > MaxParts {
		return op, TooLarge
	}
	ticket, err := c.Begin(ctx, upload)
	if err != nil {
		return op, err
	}
	journal := &progress{Tags: make(map[int]string), Done: make(map[int]bool)}
	if _, err := c.control.sendFiles(ctx, ticket, upload, map[string]*item{remote: &source}, journal, workers, nil, nil); err != nil {
		return op, err
	}
	receipt := Completion{ETags: journal.Tags}
	if ticket.ProviderCRC32 && source.checksum != nil {
		receipt.CRC32 = map[int]uint32{0: *source.checksum}
	}
	return RevisionOperation{Op: "write", Path: remote, UploadID: ticket.ID, Completion: receipt}, nil
}

// StageZIP sends one ZIP and returns the import operation for Publish. Mode
// chooses whether to merge into the destination or replace the entire tree.
func (c *V2Client) StageZIP(ctx context.Context, local, remote, mode string) (RevisionOperation, error) {
	var op RevisionOperation
	if !Valid(remote) || mode != "merge" && mode != "replace" {
		return op, Invalid
	}
	f, err := os.Open(local)
	if err != nil {
		return op, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return op, err
	}
	if !info.Mode().IsRegular() || info.Size() < 1 {
		return op, Invalid
	}
	if info.Size() > PackLimit {
		return op, TooLarge
	}
	sum, err := digest(f)
	if err != nil {
		return op, err
	}
	upload := Upload{
		Operation: Operation{Path: remote},
		Parts:     []Part{{Kind: "zip", Size: info.Size(), Digest: sum}},
	}
	ticket, err := c.Begin(ctx, upload)
	if err != nil {
		return op, err
	}
	_, err = c.PutPart(ctx, ticket, 0, io.NewSectionReader(f, 0, info.Size()), info.Size())
	if err != nil {
		return op, err
	}
	return RevisionOperation{Op: "import", Path: remote, Mode: mode, UploadID: ticket.ID}, nil
}

// CheckoutFile downloads regular file metadata from a fixed revision to dst.
// The destination changes only after the full byte count and digest match.
func (c *V2Client) CheckoutFile(ctx context.Context, info File, revision, dst string, overwrite bool) (Plan, error) {
	out := Plan{Revision: revision}
	if !Valid(info.Path) || !validID(revision) || dst == "" || info.Symlink != "" ||
		info.Directory || info.Size < 0 || len(info.Digest) != 64 {
		return out, Invalid
	}
	if _, err := hex.DecodeString(info.Digest); err != nil {
		return out, Invalid
	}
	if !overwrite {
		if _, err := os.Lstat(dst); err == nil {
			return out, os.ErrExist
		} else if !os.IsNotExist(err) {
			return out, err
		}
	}
	dir, name := filepath.Split(filepath.Clean(dst))
	if dir == "" {
		dir = "."
	}
	if name == "" || name == "." || name == ".." {
		return out, Invalid
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return out, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return out, err
	}
	defer root.Close()
	temp := ".packfs-" + Token()
	f, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return out, err
	}
	defer root.Remove(temp)
	h := sha256.New()
	w := &checkoutWriter{ctx: ctx, dst: io.MultiWriter(f, h), left: info.Size}
	err = c.Download(ctx, info.Path, revision, false, w)
	if err == nil && (w.left != 0 || hex.EncodeToString(h.Sum(nil)) != info.Digest) {
		err = fmt.Errorf("download checksum or size mismatch: %w", Invalid)
	}
	if err == nil {
		mode := os.FileMode(0644)
		if info.Executable {
			mode = 0755
		}
		err = f.Chmod(mode)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return out, err
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if overwrite {
		err = root.Rename(temp, name)
	} else {
		err = root.Link(temp, name)
	}
	if err != nil {
		return out, err
	}
	out.Added, out.Bytes, out.Sent = 1, info.Size, info.Size
	return out, nil
}
