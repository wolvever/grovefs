package packfs

import (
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
	"sync/atomic"
	"time"

	base "github.com/wolvever/base-go/sdk"
	"github.com/wolvever/packfs/api"
)

func matchesRevision(requested, actual string) bool {
	if requested != "" {
		return requested == actual && validID(actual)
	}
	return actual == "0" || validID(actual)
}

func (c *Client) Stat(ctx context.Context, p, revision string) (File, error) {
	file, _, err := c.StatWithRevision(ctx, p, revision)
	return file, err
}

// StatWithRevision returns the file and the exact revision that served it.
// Omit the optional revision to read the head and fence a subsequent write.
func (c *Client) StatWithRevision(ctx context.Context, p string, revisions ...string) (File, string, error) {
	var file File
	var revision string
	switch len(revisions) {
	case 0:
	case 1:
		revision = revisions[0]
	default:
		return File{}, "", Invalid
	}
	route := "files/stat"
	res, err := c.json(ctx, http.MethodGet, route, query(p, revision), "", nil, &file)
	if err != nil {
		return File{}, "", err
	}
	ids := res.Header.Values("X-PackFS-Revision")
	if file.Path != p || len(ids) != 1 || !matchesRevision(revision, ids[0]) || ids[0] == "0" && (p != "/" || !file.Directory) {
		return File{}, "", Invalid
	}
	return file, ids[0], nil
}

func (c *Client) openContent(ctx context.Context, p, revision string) (*http.Response, error) {
	if !Valid(p) {
		return nil, Invalid
	}
	req := c.req(http.MethodGet, "files/content", query(p, revision))
	res, err := c.transport.Open(ctx, req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusTemporaryRedirect {
		defer res.Body.Close()
		return nil, decodeHTTPError(res)
	}
	// Older servers can omit the header. Check any supplied revision
	// before writing bytes or following a signed redirect.
	ids := res.Header.Values("X-PackFS-Revision")
	invalid := len(ids) > 1 || len(res.Header.Values("Content-Range")) != 0
	if len(ids) == 1 {
		// Only an empty root can have revision zero. It has no object target.
		invalid = invalid || !matchesRevision(revision, ids[0]) || ids[0] == "0" && (p != "/" || res.StatusCode != http.StatusOK)
	}
	if invalid {
		res.Body.Close()
		return nil, Invalid
	}
	return res, nil
}

// Download streams a file verbatim or a directory as a ZIP. An empty revision
// selects the current tree. Discard the output if the transfer fails.
func (c *Client) Download(ctx context.Context, p, revision string, dst io.Writer) error {
	if dst == nil {
		return Invalid
	}
	res, err := c.openContent(ctx, p, revision)
	if err != nil {
		return err
	}
	if res.StatusCode == http.StatusTemporaryRedirect {
		res.Body.Close()
		return c.downloadObject(ctx, res.Header.Get("Location"), dst)
	}
	_, err = io.Copy(dst, res.Body)
	if closeErr := res.Body.Close(); err == nil {
		return closeErr
	}
	return err
}

func writeToken(token string) string {
	if token == "" {
		return Token()
	}
	return token
}

// WriteContent publishes regular file bytes or atomically replaces a directory
// with the contents of a ZIP. Supply the same key and bytes to retry a write.
func (c *Client) WriteContent(ctx context.Context, p, expected, token string, asZIP bool, body io.Reader, size int64) (Revision, error) {
	media := "application/octet-stream"
	if asZIP {
		media = "application/zip"
	}
	return c.writeContent(ctx, http.MethodPut, media, p, expected, token, body, size)
}

// MergeZIP applies a ZIP of at most 1 MiB without removing other entries.
// Use StageZIP and Publish for larger ZIPs. Never retry a merge as a PUT.
func (c *Client) MergeZIP(ctx context.Context, p, expected, token string, body io.Reader, size int64) (Revision, error) {
	if size > SmallFile {
		return Revision{}, TooLarge
	}
	return c.writeContent(ctx, http.MethodPatch, "application/zip", p, expected, token, body, size)
}

func (c *Client) mergePack(ctx context.Context, p, expected, token string, buf packBuffer, part Part) (Revision, error) {
	if part.Size > SmallFile {
		return Revision{}, TooLarge
	}
	media := "application/zip"
	if expected == "0" || part.Size > 64<<10 {
		// A different node may handle the write. Older servers must reject
		// it instead of silently ignoring the digest.
		media = api.VerifiedZIPMediaType
	}
	req := c.contentRequest(http.MethodPatch, media, p, expected, token, part.Size)
	req.Header.Set("X-PackFS-Content-SHA256", part.Digest)
	// Open independent readers for retries without copying the ZIP.
	req.BodyFactory = func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(buf.reader()), nil
	}
	return c.readRevision(ctx, req)
}

func (c *Client) writeContent(ctx context.Context, method, media, p, expected, token string, body io.Reader, size int64) (Revision, error) {
	if size < 0 || body == nil {
		return Revision{}, Invalid
	}
	req := c.contentRequest(method, media, p, expected, token, size)
	req.Body = body
	return c.readRevision(ctx, req)
}

func (c *Client) contentRequest(method, media, p, expected, token string, size int64) base.Request {
	q := baseQuery(expected)
	q.Set("path", p)
	req := c.req(method, "files/content", q)
	req.Header.Set("Content-Type", media)
	req.Header.Set("Idempotency-Key", writeToken(token))
	req.ContentLength = size
	req.Retryable = true
	return req
}

func (c *Client) Mkdir(ctx context.Context, p, expected, token string) (Revision, error) {
	var rev Revision
	_, err := c.json(ctx, http.MethodPost, "files", baseQuery(expected), writeToken(token), map[string]string{"path": p, "type": "directory"}, &rev)
	return rev, err
}

func (c *Client) Remove(ctx context.Context, p, expected, token string, recursive, contentsOnly bool) (Revision, error) {
	var rev Revision
	q := baseQuery(expected)
	q.Set("path", p)
	q.Set("recursive", strconv.FormatBool(recursive))
	q.Set("contentsOnly", strconv.FormatBool(contentsOnly))
	_, err := c.json(ctx, http.MethodDelete, "files", q, writeToken(token), nil, &rev)
	return rev, err
}

func (c *Client) History(ctx context.Context) ([]Revision, error) {
	var out []Revision
	_, err := c.json(ctx, http.MethodGet, "revisions", nil, "", nil, &out)
	return out, err
}

func (c *Client) Revision(ctx context.Context, id string) (Revision, error) {
	var rev Revision
	if !validID(id) {
		return rev, Invalid
	}
	route := "revisions/" + id
	_, err := c.json(ctx, http.MethodGet, route, nil, "", nil, &rev)
	return rev, err
}

// ChangesPage compares two retained revisions. Next is an opaque cursor.
func (c *Client) ChangesPage(ctx context.Context, p, from, to, cursor string, limit int) (Listing, error) {
	var page Listing
	if !validID(from) || !validID(to) {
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

func (c *Client) Changes(ctx context.Context, p, from, to string) (Listing, error) {
	// A comparison against the moving head must use a single read.
	if to == "" {
		return c.syncChanges(ctx, p, from, to)
	}
	var out Listing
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

func baseQuery(expected string) url.Values {
	q := url.Values{}
	if expected != "" {
		q.Set("baseRevision", expected)
	}
	return q
}

// Publish atomically applies a batch. It can include staged uploads.
func (c *Client) Publish(ctx context.Context, expected, token string, input RevisionRequest) (Revision, error) {
	req := c.req(http.MethodPost, "revisions", baseQuery(expected))
	req.Header.Set("Idempotency-Key", writeToken(token))
	req.Header.Set("Content-Type", "application/json")
	body, err := base.JSONBody(input)
	if err != nil {
		return Revision{}, err
	}
	req.Body, req.Retryable = body, true
	return c.readRevision(ctx, req)
}

func (c *Client) readRevision(ctx context.Context, req base.Request) (Revision, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	res, err := c.transport.Open(ctx, req)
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

// BeginUpload stages one ZIP or regular file. Transfers do not change the head.
func (c *Client) BeginUpload(ctx context.Context, upload Upload) (Ticket, error) {
	return c.ticket(ctx, "uploads", "", upload)
}

// ResumeUpload renews transfer targets for the same plan and unexpired upload.
func (c *Client) ResumeUpload(ctx context.Context, id string, upload Upload) (Ticket, error) {
	if !validID(id) {
		return Ticket{}, Invalid
	}
	return c.ticket(ctx, "uploads/"+id+"/resume", id, upload)
}

func (c *Client) ticket(ctx context.Context, route, id string, upload Upload) (Ticket, error) {
	var t Ticket
	_, err := c.json(ctx, http.MethodPost, route, nil, "", upload, &t)
	if err == nil && (!validID(t.ID) || id != "" && t.ID != id || len(t.Targets) != len(upload.Parts)) {
		err = Invalid
	}
	return t, err
}

// PutPart sends one zero-based part and returns its provider ETag, if any.
// For repeatable multipart bodies, the SDK retries that part in place.
func (c *Client) PutPart(ctx context.Context, t Ticket, i int, r io.Reader, size int64) (string, error) {
	if size <= 0 {
		return "", Invalid
	}
	return c.putPart(ctx, "uploads", t, i, r, size)
}

// StageFile sends a local regular file and returns the write operation for
// Publish. The file must remain unchanged until transfer finishes.
func (c *Client) StageFile(ctx context.Context, local, remote string, partMiB, workers int) (RevisionOperation, error) {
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
	ticket, err := c.BeginUpload(ctx, upload)
	if err != nil {
		return op, err
	}
	journal := &progress{Tags: make(map[int]string), Done: make(map[int]bool)}
	src := map[string]*item{remote: &source}
	if _, err := c.sendFilesWithChunks(ctx, ticket, upload, src, journal, workers, nil, nil, nil, "uploads"); err != nil {
		return op, err
	}
	receipt := journal.completion(ticket, upload.Parts, src)
	return RevisionOperation{Op: "write", Path: remote, UploadID: ticket.ID, Completion: receipt}, nil
}

// StageZIP sends one ZIP and returns the import operation for Publish. Mode
// chooses whether to merge into the destination or replace the entire tree.
func (c *Client) StageZIP(ctx context.Context, local, remote, mode string) (RevisionOperation, error) {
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
	ticket, err := c.BeginUpload(ctx, upload)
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
func (c *Client) CheckoutFile(ctx context.Context, info File, revision, dst string, overwrite bool) (Plan, error) {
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
	err = c.Download(ctx, info.Path, revision, w)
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

func (c *Client) syncChanges(ctx context.Context, p, since, rev string) (v Listing, e error) {
	q := query(p, rev)
	q.Set("since", since)
	e = c.syncCall(ctx, "GET", "revisions/changes", q, nil, &v)
	return
}

// Apply publishes one create, copy, move or delete. A create never replaces
// existing content. Use WriteContent to replace the bytes of a regular file.
func (c *Client) Apply(ctx context.Context, action string, op Operation) (Revision, error) {
	change := RevisionOperation{Op: action, Path: op.Path}
	switch action {
	case "create":
		if op.Directory {
			return c.Mkdir(ctx, op.Path, op.Base, op.Token)
		}
	case "copy", "move":
		change.From = &RevisionSource{Path: op.Path, Revision: op.Revision}
		change.Path, change.Overwrite = op.To, op.Overwrite
	case "delete":
		return c.Remove(ctx, op.Path, op.Base, op.Token, op.Recursive, op.ContentsOnly)
	default:
		return Revision{}, Invalid
	}
	return c.Publish(ctx, op.Base, op.Token, RevisionRequest{Operations: []RevisionOperation{change}})
}
