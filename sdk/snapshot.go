package packfs

import (
	"context"
	"net/url"
	"strings"
)

// Snapshot names an immutable revision. The name cannot move.
type Snapshot struct {
	Name     string `json:"name"`
	Revision string `json:"revision"`
}

func ValidSnapshotName(name string) bool {
	if len(name) == 0 || len(name) > 64 || name == "." || name == ".." {
		return false
	}
	return strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-") == ""
}
func (c *Client) Snapshots(ctx context.Context) (v []Snapshot, e error) {
	e = c.legacyCall(ctx, "GET", "snapshots", nil, nil, &v)
	return
}
func (c *Client) CreateSnapshot(ctx context.Context, name, revision string) (v Snapshot, e error) {
	if !ValidSnapshotName(name) || !validID(revision) {
		return v, Invalid
	}
	e = c.legacyCall(ctx, "PUT", "snapshots/"+name, nil, Snapshot{Name: name, Revision: revision}, &v)
	return
}

// DeleteSnapshot checks the revision so an old request cannot remove a
// different snapshot created later under the same name.
func (c *Client) DeleteSnapshot(ctx context.Context, name, revision string) error {
	if !ValidSnapshotName(name) || !validID(revision) {
		return Invalid
	}
	return c.legacyCall(ctx, "DELETE", "snapshots/"+name, url.Values{"revision": {revision}}, nil, nil)
}
