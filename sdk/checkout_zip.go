package packfs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// ErrNotDirectory indicates that a directory transfer selected a file.
var ErrNotDirectory = errors.New("path is not a directory")

// CheckoutZIP saves a directory as one ZIP. Use Revision to read history
// or Base to require the current head. Overwrite permits replacement.
func (c *Client) CheckoutZIP(ctx context.Context, remote, local string, o Options) error {
	if local == "" || o.Base != "" && o.Revision != "" || o.DryRun || o.Exclude != nil || o.Verify || o.CASCache {
		return Invalid
	}
	if !o.Overwrite {
		if _, err := os.Lstat(local); err == nil {
			return os.ErrExist
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	// Check the response itself. A separate stat adds a round trip and
	// could inspect a different revision if the head moves.
	res, err := c.openContent(ctx, remote, o.Revision)
	if err != nil {
		return err
	}
	body := res.Body
	defer func() {
		if body != nil {
			body.Close()
		}
	}()
	if res.StatusCode == http.StatusTemporaryRedirect || res.Header.Get("Content-Type") != "application/zip" {
		return ErrNotDirectory
	}
	id := res.Header.Get("X-PackFS-Revision")
	if !matchesRevision(o.Revision, id) {
		return Invalid
	}
	if o.Base != "" && o.Base != id {
		return errors.New("remote revision changed")
	}
	dir := filepath.Dir(local)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	// Only publish the completed download, even when replacing a previous ZIP.
	f, err := os.CreateTemp(dir, ".packfs-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	n, err := io.Copy(f, body)
	if closeErr := body.Close(); err == nil {
		err = closeErr
	}
	body = nil
	if err == nil {
		err = checkZIPFooter(f, n)
	}
	if err := errors.Join(err, f.Close(), ctx.Err()); err != nil {
		return err
	}
	if o.Overwrite {
		return os.Rename(f.Name(), local)
	}
	return publishNew(f.Name(), local)
}

// PackFS writes single-volume ZIPs without a comment. Even ZIP64 ends with
// this 22-byte record. Detect a clean but premature EOF without loading
// every directory entry, or reading the payload again.
func checkZIPFooter(f *os.File, n int64) error {
	var end [22]byte
	if n < int64(len(end)) {
		return io.ErrUnexpectedEOF
	}
	if _, err := f.ReadAt(end[:], n-int64(len(end))); err != nil {
		return err
	}
	if string(end[:4]) != "PK\x05\x06" || end[20] != 0 || end[21] != 0 {
		return errors.New("incomplete ZIP response")
	}
	return nil
}
