package packfs

import (
	"context"
	"io"
	"net/http"

	base "github.com/wolvever/base-go/sdk"
)

// DownloadSelection streams a ZIP of selected paths relative to Path.
func (c *Client) DownloadSelection(ctx context.Context, s Selection, w io.Writer) error {
	res, e := c.openSelection(ctx, s, false, false)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	_, e = io.Copy(w, res.Body)
	return e
}

func (c *Client) openSelection(ctx context.Context, s Selection, stream, full bool) (*http.Response, error) {
	var q base.Request
	if full {
		q = c.req("GET", "files/content", query(s.Path, s.Revision))
	} else {
		q = c.req("POST", "files/content", nil)
		b, e := base.JSONBody(s)
		if e != nil {
			return nil, e
		}
		q.Body = b
		q.Header.Set("Content-Type", "application/json")
	}
	if stream {
		q.Header.Set("Accept", SelectionMediaType)
	}
	res, e := c.transport.Open(ctx, q)
	if e != nil {
		return nil, e
	}
	if res.StatusCode != 200 {
		defer res.Body.Close()
		return nil, decodeHTTPError(res)
	}
	if id := res.Header.Get("X-PackFS-Revision"); full && id != "" && id != s.Revision {
		res.Body.Close()
		return nil, Invalid
	}
	return res, nil
}
