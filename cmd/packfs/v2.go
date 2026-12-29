package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"

	base "github.com/wolvever/base-go/sdk"
	g "github.com/wolvever/packfs/sdk"
)

func uploadV2(ctx context.Context, c *g.V2Client, verb, local, remote string, o g.Options) (g.Revision, bool, error) {
	info, err := os.Lstat(local)
	if err != nil {
		return g.Revision{}, true, err
	}
	// The native sync path packs directories, tracks progress, and reuses
	// unchanged files. It also owns links and ZIPs larger than one part.
	if !info.Mode().IsRegular() || verb == "import" && info.Size() > g.PackLimit {
		return g.Revision{}, false, nil
	}
	// Fence publication at the same head observed before the transfer.
	if o.Base == "" {
		_, id, err := c.StatWithRevision(ctx, "/", "")
		if err != nil {
			return g.Revision{}, true, err
		}
		o.Base = id
	}
	var op g.RevisionOperation
	switch {
	case verb == "import" && o.Overwrite || verb == "upload" && info.Size() == 0:
		f, err := os.Open(local)
		if err != nil {
			return g.Revision{}, true, err
		}
		defer f.Close()
		rev, err := c.WriteContent(ctx, remote, o.Base, o.Token, verb == "import", f, info.Size())
		return rev, true, err
	case verb == "import":
		op, err = c.StageZIP(ctx, local, remote, "merge")
	default:
		op, err = c.StageFile(ctx, local, remote, o.PartMiB, o.Workers)
	}
	if err != nil {
		return g.Revision{}, true, err
	}
	rev, err := publishOne(ctx, c, o.Base, o.Token, op)
	return rev, true, err
}

func applyV2(ctx context.Context, c *g.V2Client, verb string, args []string, rev, expected, token string, recursive bool) (g.Revision, error) {
	p := args[0]
	switch verb {
	case "mkdir":
		return c.Mkdir(ctx, p, expected, token)
	case "touch":
		return touchV2(ctx, c, p, expected, token)
	case "cp", "mv", "restore":
		op := g.RevisionOperation{Op: "copy", From: &g.RevisionSource{Path: p, Revision: rev}}
		if verb == "restore" {
			if rev == "" {
				return g.Revision{}, errors.New("supply --revision")
			}
			op.Path, op.Overwrite = p, true
		} else {
			op.Path = args[1]
			if verb == "mv" {
				op.Op = "move"
			}
		}
		return publishOne(ctx, c, expected, token, op)
	default:
		file, id, err := c.StatWithRevision(ctx, p, expected)
		if err != nil {
			return g.Revision{}, err
		}
		if file.Directory != (verb != "rm") {
			return g.Revision{}, g.Invalid
		}
		clear := verb == "clear"
		return c.Remove(ctx, p, id, token, recursive || clear, clear)
	}
}

func publishOne(ctx context.Context, c *g.V2Client, expected, token string, op g.RevisionOperation) (g.Revision, error) {
	return c.Publish(ctx, expected, token, g.RevisionRequest{Operations: []g.RevisionOperation{op}})
}

func touchV2(ctx context.Context, c *g.V2Client, p, expected, token string) (g.Revision, error) {
	id := expected
	if id == "" {
		_, head, err := c.StatWithRevision(ctx, "/", "")
		if err != nil {
			return g.Revision{}, err
		}
		id = head
	}
	if id != "0" {
		_, err := c.Stat(ctx, p, id)
		var failure *base.APIError
		if err == nil {
			return g.Revision{}, os.ErrExist
		}
		if !errors.As(err, &failure) || failure.StatusCode != http.StatusNotFound {
			return g.Revision{}, err
		}
	}
	return c.WriteContent(ctx, p, id, token, false, strings.NewReader(""), 0)
}
