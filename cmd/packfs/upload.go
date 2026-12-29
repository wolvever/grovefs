package main

import (
	"context"
	"os"

	g "github.com/wolvever/packfs/sdk"
)

func importZIP(ctx context.Context, c *g.Client, local, remote string, o g.Options) (g.Revision, bool, error) {
	info, err := os.Lstat(local)
	if err != nil {
		return g.Revision{}, true, err
	}
	// The native sync path packs directories, tracks progress, and reuses
	// unchanged files. It also owns links and ZIPs larger than one part.
	if !info.Mode().IsRegular() || info.Size() > g.PackLimit {
		return g.Revision{}, false, nil
	}
	// Fence publication at the same head observed before the transfer.
	if o.Base == "" {
		_, id, err := c.StatWithRevision(ctx, "/")
		if err != nil {
			return g.Revision{}, true, err
		}
		o.Base = id
	}
	if o.Overwrite {
		f, err := os.Open(local)
		if err != nil {
			return g.Revision{}, true, err
		}
		defer f.Close()
		rev, err := c.WriteContent(ctx, remote, o.Base, o.Token, true, f, info.Size())
		return rev, true, err
	}
	op, err := c.StageZIP(ctx, local, remote, "merge")
	if err != nil {
		return g.Revision{}, true, err
	}
	rev, err := c.Publish(ctx, o.Base, o.Token, g.RevisionRequest{Operations: []g.RevisionOperation{op}})
	return rev, true, err
}
