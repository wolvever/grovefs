package grovefs

import (
	"archive/zip"
	"bytes"
	"context"
	"maps"
	"path"
	"slices"
)

// OwnedRoot binds an authenticated owner to a logical resource.
func OwnedRoot(owner, root string) string { return "/users/" + Hash([]byte(owner)) + root }

// Seed initializes a new directory from an already validated in-memory upload.
func (c *Client) Seed(ctx context.Context, files map[string][]byte) (Revision, error) {
	var zero Revision
	if len(files) > MaxFiles {
		return zero, TooManyFiles
	}
	req := Upload{FileCount: len(files), Operation: Operation{Path: "/", Base: "0", Token: Token()}}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	var blobs [][]byte
	count, total, estimate := 0, 0, 0
	flush := func() error {
		if count == 0 {
			return nil
		}
		if e := z.Close(); e != nil {
			return e
		}
		req.Parts = append(req.Parts, Part{Kind: "zip", Size: int64(buf.Len()), Digest: Hash(buf.Bytes())})
		blobs = append(blobs, buf.Bytes())
		buf = bytes.Buffer{}
		z = zip.NewWriter(&buf)
		count, estimate = 0, 0
		return nil
	}
	for _, k := range slices.Sorted(maps.Keys(files)) {
		b := files[k]
		total += len(b)
		if !Valid("/"+k) || path.Clean(k) != k {
			return zero, Invalid
		}
		if total > PackLimit {
			return zero, TooLarge
		}
		if len(b) > SmallFile {
			f := File{Path: "/" + k, Size: int64(len(b)), Digest: Hash(b)}
			req.Parts = append(req.Parts, Part{Kind: "blob", File: &f, Digest: f.Digest, Size: f.Size})
			blobs = append(blobs, b)
		} else {
			cost := len(b) + len(k)*2 + 512
			if count == MaxEntries || estimate+cost > PackLimit-1<<20 {
				if e := flush(); e != nil {
					return zero, e
				}
			}
			estimate += cost
			w, e := z.Create(k)
			if e != nil {
				return zero, e
			}
			if _, e = w.Write(b); e != nil {
				return zero, e
			}
			count++
		}
	}
	if e := flush(); e != nil {
		return zero, e
	}
	t, e := c.Begin(ctx, req)
	if e != nil {
		return zero, e
	}
	for i, b := range blobs {
		if e = c.Put(ctx, t, i, bytes.NewReader(b), int64(len(b))); e != nil {
			return zero, e
		}
	}
	return c.Commit(ctx, t.ID)
}
