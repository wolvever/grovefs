package packfs

import (
	"context"
	"errors"
	"net/url"
	"strconv"
)

// All legacy-only wire operations are opt-in. Never redirect a failed
// publication to the other API.
var errRequiresCurrent = errors.New("this operation requires PackFS API v2")
var errRequiresLegacy = errors.New("this operation requires --api-version v1 or PACKFS_API_VERSION=v1")

func (c *Client) legacy() bool { return c.version == "v1" }

func (c *Client) legacyCall(ctx context.Context, method, route string, q url.Values, v, out any) error {
	if !c.legacy() {
		return errRequiresLegacy
	}
	_, err := c.json(ctx, method, route, q, "", v, out)
	return err
}

func (c *Client) legacyApply(ctx context.Context, action string, op Operation) (rev Revision, e error) {
	if op.Token == "" {
		op.Token = Token()
	}
	switch action {
	case "create":
		e = c.legacyCall(ctx, "POST", "files", nil, op, &rev)
	case "copy", "move":
		e = c.legacyCall(ctx, "POST", "files/"+action, nil, op, &rev)
	case "delete":
		q := url.Values{"path": {op.Path}, "base": {op.Base}, "clientToken": {op.Token}, "recursive": {strconv.FormatBool(op.Recursive)}, "contentsOnly": {strconv.FormatBool(op.ContentsOnly)}}
		e = c.legacyCall(ctx, "DELETE", "files", q, nil, &rev)
	default:
		e = Invalid
	}
	return
}
