package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"

	"github.com/wolvever/packfs/sdk"
)

func uploadZIP(ctx context.Context, c *packfs.Client, local, remote string, o packfs.Options) (any, error) {
	info, err := os.Lstat(local)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("--extract requires a regular ZIP file. Omit --extract to upload a directory")
	}
	// An intact ZIP can go straight to storage. Per-entry processing and
	// transfers larger than one part need the SDK's sync plan.
	if info.Size() > packfs.PackLimit || o.Exclude != nil || o.DryRun || o.Verify || o.ChunkFiles || o.ReuseFiles {
		return c.Import(ctx, local, remote, o)
	}
	// Fence publication at the same head observed before the transfer.
	if o.Base == "" {
		_, id, err := c.StatWithRevision(ctx, "/")
		if err != nil {
			return nil, err
		}
		o.Base = id
	}
	if o.Overwrite || info.Size() <= packfs.SmallFile {
		f, err := os.Open(local)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		var body io.Reader = f
		if info.Size() <= packfs.SmallFile {
			// A file handle cannot replay a lost response. Keep the same bytes
			// across retries, even if another process edits the local ZIP.
			data, err := io.ReadAll(io.LimitReader(f, info.Size()+1))
			if err != nil {
				return nil, err
			}
			if int64(len(data)) != info.Size() {
				return nil, errors.New("ZIP size changed during upload. Retry with a stable file")
			}
			body = bytes.NewReader(data)
		}
		if !o.Overwrite {
			return c.MergeZIP(ctx, remote, o.Base, o.Token, body, info.Size())
		}
		return c.WriteContent(ctx, remote, o.Base, o.Token, true, body, info.Size())
	}
	op, err := c.StageZIP(ctx, local, remote, "merge")
	if err != nil {
		return nil, err
	}
	return c.Publish(ctx, o.Base, o.Token, packfs.RevisionRequest{Operations: []packfs.RevisionOperation{op}})
}
