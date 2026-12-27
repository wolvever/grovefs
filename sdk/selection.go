package packfs

import (
	"context"
	"fmt"
	base "github.com/wolvever/base-go/sdk"
	"io"
)

type Selection struct {
	Path     string   `json:"path"`
	Revision string   `json:"revision"`
	Paths    []string `json:"paths"`
}

// DownloadSelection streams a ZIP of selected paths relative to Path.
func (c *Client) DownloadSelection(ctx context.Context, s Selection, w io.Writer) error {
	q := c.req("POST", "downloads", nil)
	b, e := base.JSONBody(s)
	if e != nil {
		return e
	}
	q.Body = b
	q.Header.Set("Content-Type", "application/json")
	q.Header.Set("version", "v1")
	res, e := c.transport.Open(ctx, q)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("selected download HTTP %d", res.StatusCode)
	}
	_, e = io.Copy(w, res.Body)
	return e
}
