package packfs

import (
	"context"
	"io"
	"net/http"

	base "github.com/wolvever/base-go/sdk"
)

// SelectionMediaType identifies packed records indexed by the requested paths.
const SelectionMediaType = "application/vnd.packfs.selection-v1"

type Selection struct {
	Path     string   `json:"path"`
	Revision string   `json:"revision"`
	Paths    []string `json:"paths"`
}

// DownloadSelection streams a ZIP of selected paths relative to Path.
func (c *Client) DownloadSelection(ctx context.Context, s Selection, w io.Writer) error {
	res, e := c.openSelection(ctx, s, false)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	_, e = io.Copy(w, res.Body)
	return e
}

func (c *Client) openSelection(ctx context.Context, s Selection, stream bool) (*http.Response, error) {
	q := c.req("POST", "downloads", nil)
	b, e := base.JSONBody(s)
	if e != nil {
		return nil, e
	}
	q.Body = b
	q.Header.Set("Content-Type", "application/json")
	q.Header.Set("version", "v1")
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
	return res, nil
}
