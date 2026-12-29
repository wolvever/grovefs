package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/wolvever/packfs/internal/tree"
	g "github.com/wolvever/packfs/sdk"
)

const v1Prefix = "/api/v1/"

// The v1 API mixed file operations and the native sync protocol in one namespace.
func serveV1(t *tree.Tree, w http.ResponseWriter, r *http.Request, route string) (any, error) {
	ctx := r.Context()
	q := r.URL.Query()
	p := q.Get("path")
	if p != "" && !g.Valid(p) {
		return nil, g.Invalid
	}
	name, snapshot := strings.CutPrefix(route, "snapshots/")
	switch {
	case route == "snapshots" && r.Method == "GET":
		return t.Snapshots(ctx)
	case snapshot && !strings.Contains(name, "/") && (r.Method == "PUT" || r.Method == "DELETE"):
		ref := g.Snapshot{Name: name, Revision: q.Get("revision")}
		if r.Method == "PUT" {
			ref = g.Snapshot{}
			if err := decode(r, &ref); err != nil {
				return nil, err
			}
			if ref.Name != "" && ref.Name != name {
				return nil, g.Invalid
			}
			ref.Name = name
		}
		return ref, t.Snapshot(ctx, ref, r.Method == "DELETE")
	case r.Method == "GET" && (route == "revision" || route == "revisions" || route == "revisions/"):
		rev := q.Get("revision")
		if route == "revisions/" {
			rev = ""
		}
		x, e := t.Open(ctx, rev)
		if e != nil {
			return nil, e
		}
		if route != "revisions" {
			return x.Revision, nil
		}
		list := []g.Revision{}
		records, e := x.History()
		if e != nil {
			return nil, e
		}
		for _, item := range records {
			list = append(list, item.Revision)
		}
		return list, nil
	case r.Method == "POST" && (route == "files" || route == "files/copy" || route == "files/move"),
		r.Method == "DELETE":
		var op g.Operation
		if r.Method == "DELETE" {
			if route != "files" || p == "" {
				return nil, g.Invalid
			}
			op = g.Operation{Path: p, Base: q.Get("base"), Token: q.Get("clientToken"), Recursive: q.Get("recursive") == "true", ContentsOnly: q.Get("contentsOnly") == "true"}
		} else if e := decode(r, &op); e != nil {
			return nil, e
		}
		if !g.Valid(op.Path) {
			return nil, g.Invalid
		}
		x, e := t.Open(ctx, "")
		if e != nil {
			return nil, e
		}
		hash := g.Hash(append([]byte(r.Method+route), tree.JSON(op)...))
		if rev, e := x.Check(op.Base, op.Token, hash); e != nil || rev != nil {
			return rev, e
		}
		switch {
		case r.Method == "DELETE":
			e = x.Remove(op.Path, op.Recursive, op.ContentsOnly)
		case route == "files":
			if _, e = x.Lookup(op.Path); e == nil {
				return nil, tree.Conflict
			} else if !errors.Is(e, tree.Missing) {
				return nil, e
			}
			file := g.File{Path: op.Path, Directory: op.Directory}
			if !file.Directory {
				file.Digest = g.Hash(nil)
			}
			e = x.Set(tree.Entry{File: file})
		default:
			e = x.Copy(op, route == "files/move")
		}
		if e != nil {
			return nil, e
		}
		return x.Commit(op.Token, hash)
	}
	return serveSync(t, w, r, route, q)
}
