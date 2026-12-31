package packfs

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strconv"
)

// List returns a recursive page. Pass the returned revision and opaque cursor
// to read the next page. Use ListPage for a direct-children listing.
func (c *Client) List(ctx context.Context, p, rev, cursor string, limit int) (Listing, error) {
	return c.ListPage(ctx, p, rev, cursor, true, limit)
}

func (c *Client) ListPage(ctx context.Context, p, rev, cursor string, recursive bool, limit int) (Listing, error) {
	var out Listing
	err := c.listPage(ctx, p, rev, cursor, recursive, limit, &out)
	if err == nil && !validListPage(out, rev, cursor) {
		return Listing{}, Invalid
	}
	return out, err
}

// An omitted list must never authorize removal of local files.
func validListPage(out Listing, rev, cursor string) bool {
	return out.Files != nil && matchesRevision(rev, out.Revision) &&
		(out.Next == "" || out.Next != cursor) &&
		(len(out.Files) > 0 || cursor == "" && out.Next == "")
}

func (c *Client) listPage(ctx context.Context, p, rev, cursor string, recursive bool, limit int, out any) error {
	q := query(p, rev)
	route := "files"
	q.Set("recursive", strconv.FormatBool(recursive))
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if limit != 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	_, err := c.json(ctx, "GET", route, q, "", nil, out)
	return err
}

// Sync and capture must list missing destinations and single-file paths.
// Native pages return an empty listing for either, with a revision to inspect.
func (c *Client) syncList(ctx context.Context, p, rev, cursor string, limit int) (Listing, error) {
	return c.syncPage(ctx, p, rev, cursor, limit, nil)
}

func (c *Client) syncPage(ctx context.Context, p, rev, cursor string, limit int, o *Options) (out Listing, err error) {
	q := query(p, rev)
	q.Set("cursor", cursor)
	q.Set("limit", strconv.Itoa(limit))
	q.Set("recursive", "true")
	q.Set("descendantsOnly", "true")
	res, err := c.json(ctx, "GET", "files", q, "", nil, &out)
	if err == nil {
		if !validListPage(out, rev, cursor) {
			return Listing{}, Invalid
		}
		supported := res.Header.Get("X-PackFS-Verified-ZIP") == "1"
		if supported {
			c.verifiedEdits.Store(1)
		} else {
			c.verifiedEdits.Store(-1)
		}
		if o != nil {
			o.verifiedZIP = supported
		}
	}
	return
}

// WriteListing writes one JSON Listing without building a second copy of
// the tree. On error, discard the partial document. A successful final
// page is the only way to get the closing delimiter.
func (c *Client) WriteListing(ctx context.Context, p, rev string, dst io.Writer) error {
	if dst == nil || !Valid(p) {
		return Invalid
	}
	out := bufio.NewWriter(dst)
	cursor, last := "", ""
	count := 0
	for {
		var page struct {
			Revision string
			Cursor   string
			Files    json.RawMessage
		}
		if err := c.listPage(ctx, p, rev, cursor, true, 10000, &page); err != nil {
			return err
		}
		// The transport has validated the JSON. Retain the encoded array so
		// a listing can forward new fields without re-encoding each row.
		data := page.Files
		if !matchesRevision(rev, page.Revision) || len(data) < 2 || data[0] != '[' ||
			page.Cursor != "" && page.Cursor == cursor {
			return Invalid
		}
		var paths []struct{ Path string }
		if json.Unmarshal(data, &paths) != nil || len(paths) > 10000 || len(paths) == 0 && (cursor != "" || page.Cursor != "") {
			return Invalid
		}
		count += len(paths)
		if count > MaxFiles+MaxDirectories {
			return Invalid
		}
		for _, entry := range paths {
			if entry.Path <= last || !Valid(entry.Path) || !Under(entry.Path, p) {
				return Invalid
			}
			last = entry.Path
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
	return walk(ctx, p, rev, c.List)
}

func walk(ctx context.Context, p, rev string, list func(context.Context, string, string, string, int) (Listing, error)) (Listing, error) {
	v := Listing{Revision: rev}
	for {
		page, e := list(ctx, p, v.Revision, v.Next, 10000)
		if e != nil {
			return v, e
		}
		if page.Revision == "" || v.Revision != "" && v.Revision != page.Revision ||
			page.Next != "" && (page.Next == v.Next || len(page.Files) == 0) ||
			len(v.Files)+len(page.Files) > MaxFiles+MaxDirectories {
			return v, Invalid
		}
		// A public cursor is opaque. Verify forward progress at each page
		// boundary without imposing any order on a single sync response.
		if len(v.Files) != 0 && (len(page.Files) == 0 || page.Files[0].Path <= v.Files[len(v.Files)-1].Path) {
			return v, Invalid
		}
		v.Revision = page.Revision
		v.Next = page.Next
		if page.Entry != nil || page.Missing {
			if p == "/" || len(v.Files) != 0 || len(page.Files) != 0 || !validID(page.Revision) ||
				page.Entry != nil && (page.Missing || page.Entry.Path != p) {
				return v, Invalid
			}
			v.Entry, v.Missing = page.Entry, page.Missing
		}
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
