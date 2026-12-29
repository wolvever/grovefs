// Package server exposes PackFS to a single principal or a trusted API service.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	g "github.com/wolvever/packfs/sdk"
)

type Server struct {
	// PlainPages disables grouping, compression and adaptive splitting on new writes.
	PlainPages        bool
	ReuseChunks       bool
	ChunkCloud        bool
	TrustClientSHA256 bool
	DB                store.Store
	Token             string
	Prefix            string
	Keep              int
	Cache             *tree.Cache
}

func (s Server) Tree(scope string) *tree.Tree {
	k := s.Keep
	if k == 0 {
		k = 512
	}
	return &tree.Tree{GroupPages: !s.PlainPages, ReuseChunks: s.ReuseChunks, ChunkCloud: s.ChunkCloud, TrustClientSHA256: s.TrustClientSHA256, Root: s.Prefix + "/" + g.Hash([]byte(scope)), DB: s.DB, Keep: k, Cache: s.Cache}
}
func (s Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.Token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.Token)) != 1 {
		http.Error(w, "unauthorized", 401)
		return
	}
	scope := r.Header.Get("X-Grove-Root")
	if !g.Valid(scope) {
		http.Error(w, "invalid root", 400)
		return
	}
	limit := int64(16 << 20)
	if r.Method == "PUT" {
		limit = g.PackLimit
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	t := s.Tree(scope)
	var res any
	var err error
	if strings.HasPrefix(r.URL.Path, "/api/v2/") {
		res, err = serveV2(t, w, r)
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			err = g.TooLarge
		}
	} else {
		res, err = serve(t, w, r)
	}
	if err != nil {
		code := 500
		msg := "storage failure"
		switch {
		case errors.Is(err, g.TooManyFiles), errors.Is(err, g.TooManyDirs), errors.Is(err, g.TooLarge):
			code = http.StatusRequestEntityTooLarge
			msg = err.Error()
		case errors.Is(err, g.Invalid), errors.Is(err, store.Invalid):
			code = 400
			msg = err.Error()
		case errors.Is(err, tree.Missing):
			code = 404
			msg = "path, upload or revision not found"
		case errors.Is(err, store.Conflict):
			code = 409
			msg = "revision or path conflict"
		case errors.Is(err, context.Canceled):
			code = 408
			msg = "request cancelled"
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		var conflict *tree.PathConflict
		if errors.As(err, &conflict) {
			json.NewEncoder(w).Encode(map[string]any{"message": conflict.Error(), "code": "RevisionConflict", "base": conflict.Base, "head": conflict.Head, "conflicts": conflict.Paths})
		} else {
			json.NewEncoder(w).Encode(map[string]string{"message": msg, "code": http.StatusText(code)})
		}
		return
	}
	if res != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(res)
	}
}
func decode(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err := d.Decode(v)
	if err == nil {
		err = d.Decode(new(any))
		if err == io.EOF {
			return nil
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return g.TooLarge
	}
	return g.Invalid
}
func serve(t *tree.Tree, w http.ResponseWriter, r *http.Request) (any, error) {
	ctx := r.Context()
	route, ok := strings.CutPrefix(r.URL.Path, "/api/v1/")
	if !ok {
		return nil, tree.Missing
	}
	q := r.URL.Query()
	p := q.Get("path")
	if p == "" {
		p = "/"
	}
	if !g.Valid(p) {
		return nil, g.Invalid
	}
	parts := strings.Split(route, "/")
	switch {
	case route == "snapshots" && r.Method == "GET":
		return t.Snapshots(ctx)
	case len(parts) == 2 && parts[0] == "snapshots" && (r.Method == "PUT" || r.Method == "DELETE"):
		ref := g.Snapshot{Name: parts[1], Revision: q.Get("revision")}
		if r.Method == "PUT" {
			ref = g.Snapshot{}
			if err := decode(r, &ref); err != nil {
				return nil, err
			}
			if ref.Name != "" && ref.Name != parts[1] {
				return nil, g.Invalid
			}
			ref.Name = parts[1]
		}
		return ref, t.Snapshot(ctx, ref, r.Method == "DELETE")
	case route == "changes" && r.Method == "GET":
		var digest string
		if r.Header.Get("Accept") == g.ChangeDeltaMediaType {
			digest = r.Header.Get("X-PackFS-Base-SHA256")
		}
		listing, stream, err := t.ChangesWithDelta(ctx, p, q.Get("since"), q.Get("revision"), digest)
		if err != nil || stream == nil {
			return listing, err
		}
		meta, err := json.Marshal(listing)
		if err != nil || len(meta) > 64<<10 {
			return listing, err
		}
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Type", g.ChangeDeltaMediaType)
		if err := binary.Write(w, binary.LittleEndian, uint32(len(meta))); err != nil {
			panic(http.ErrAbortHandler)
		}
		if n, err := w.Write(meta); err != nil || n != len(meta) {
			panic(http.ErrAbortHandler)
		}
		if err := stream(w); err != nil {
			panic(http.ErrAbortHandler)
		}
		return nil, nil
	case route == "downloads/delta" && r.Method == "POST":
		w.Header().Set("X-PackFS-Delta", "1")
		var in g.DeltaRequest
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		stream, err := t.PrepareDelta(ctx, in)
		if err != nil {
			return nil, err
		}
		w.Header().Set("Cache-Control", "private, no-store")
		if stream == nil {
			w.WriteHeader(http.StatusNoContent)
			return nil, nil
		}
		w.Header().Set("Content-Type", g.DeltaMediaType)
		if err := stream(w); err != nil {
			panic(http.ErrAbortHandler)
		}
		return nil, nil
	case route == "downloads" && r.Method == "POST":
		var in g.Selection
		if e := decode(r, &in); e != nil {
			return nil, e
		}
		if !g.Valid(in.Path) || len(in.Paths) == 0 || len(in.Paths) > g.MaxEntries || in.Revision == "" {
			return nil, g.Invalid
		}
		x, e := t.Open(ctx, in.Revision)
		if e != nil {
			return nil, e
		}
		seen := map[string]bool{}
		rows := make([]tree.Entry, 0, len(in.Paths))
		for _, name := range in.Paths {
			if !g.Valid(name) || name == in.Path || !g.Under(name, in.Path) || seen[name] {
				return nil, g.Invalid
			}
			seen[name] = true
			v, e := x.Lookup(name)
			if e != nil {
				return nil, e
			}
			if v.Directory {
				return nil, g.Invalid
			}
			rows = append(rows, v)
		}
		w.Header().Add("Vary", "Accept")
		if r.Header.Get("Accept") == g.SelectionMediaType {
			if stream := x.PrepareSelection(rows); stream != nil {
				w.Header().Set("Content-Type", g.SelectionMediaType)
				if e = stream(w); e != nil {
					panic(http.ErrAbortHandler)
				}
				return nil, nil
			}
		}
		w.Header().Set("Content-Type", "application/zip")
		if e = x.WriteZIP(w, in.Path, rows); e != nil {
			panic(http.ErrAbortHandler)
		}
		return nil, nil
	case route == "archives" && r.Method == "POST":
		return t.Freeze(ctx, q.Get("revision"))
	case route == "chunks/known" && r.Method == "POST":
		var q g.ChunkQuery
		if e := decode(r, &q); e != nil {
			return nil, e
		}
		return t.KnownChunks(ctx, q)
	case route == "uploads" && r.Method == "POST":
		w.Header().Set("Cache-Control", "private, no-store")
		var u g.Upload
		if e := decode(r, &u); e != nil {
			return nil, e
		}
		return t.Begin(ctx, u)
	case len(parts) == 3 && parts[0] == "uploads":
		if parts[2] == "resume" && r.Method == "POST" {
			w.Header().Set("Cache-Control", "private, no-store")
			var u g.Upload
			if e := decode(r, &u); e != nil {
				return nil, e
			}
			return t.Resume(ctx, parts[1], u)
		}
		if parts[2] == "commit" && r.Method == "POST" {
			var v g.Completion
			if r.ContentLength != 0 {
				if e := decode(r, &v); e != nil {
					return nil, e
				}
			}
			return t.FinishWith(ctx, parts[1], v)
		}
		if r.Method != "PUT" {
			return nil, g.Invalid
		}
		i, e := strconv.Atoi(parts[2])
		if e != nil {
			return nil, g.Invalid
		}
		return struct{}{}, t.Put(ctx, parts[1], i, r.Body)
	case r.Method == "GET" || r.Method == "HEAD" && (route == "downloads" || route == "files/stat"):
		rev := q.Get("revision")
		if len(parts) == 2 && parts[0] == "revisions" {
			rev = parts[1]
			route = "revision"
		}
		x, e := t.Open(ctx, rev)
		if e != nil {
			return nil, e
		}
		switch route {
		case "revision":
			return x.Revision, nil
		case "revisions":
			list := []g.Revision{}
			records, e := x.History()
			if e != nil {
				return nil, e
			}
			for _, item := range records {
				list = append(list, item.Revision)
			}
			return list, nil
		case "files":
			n := 1000
			if v := q.Get("limit"); v != "" {
				n, e = strconv.Atoi(v)
				if e != nil || n < 1 || n > 10000 {
					return nil, g.Invalid
				}
			}
			if q.Get("cursor") != "" && rev == "" {
				return nil, g.Invalid
			}
			rows, e := x.Files(p, q.Get("cursor"), n+1)
			if e != nil {
				return nil, e
			}
			page := g.Listing{Revision: x.ID}
			if len(rows) > n {
				rows = rows[:n]
				page.Next = rows[n-1].Path
			}
			page.Files = rows
			return page, nil
		case "files/stat", "downloads":
			v, e := x.Lookup(p)
			if e != nil {
				return nil, e
			}
			w.Header().Set("X-Grove-Revision", x.ID)
			if route == "files/stat" {
				data := tree.JSON(v.File)
				if fresh(w, r, g.Hash(data)) {
					return nil, nil
				}
				data = append(data, '\n')
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Length", strconv.Itoa(len(data)))
				if r.Method != "HEAD" {
					if _, err := w.Write(data); err != nil {
						panic(http.ErrAbortHandler)
					}
				}
				return nil, nil
			}
			// A client that can follow signed object URLs can negotiate the
			// representation in one request. Plain GET always returns bytes.
			format := q.Get("format")
			if format == "direct" || format == "auto" && r.Method == "GET" {
				target, err := x.Direct(p)
				if err != nil {
					return nil, err
				}
				if format == "direct" || target.URL != "" {
					w.Header().Set("Cache-Control", "private, no-store")
					if target.URL != "" {
						w.Header().Set("X-PackFS-Transfer", "direct")
					}
					return target, nil
				}
			}
			if v.Directory || q.Get("format") == "zip" {
				if !v.Directory {
					return nil, g.Invalid
				}
				w.Header().Set("Content-Type", "application/zip")
				if r.Method == "HEAD" {
					return nil, nil
				}
				if e = x.Archive(w, p); e != nil {
					panic(http.ErrAbortHandler)
				}
			} else {
				w.Header().Set("Content-Type", "application/octet-stream")
				if v.Verification == "" && fresh(w, r, v.Digest) {
					return nil, nil
				}
				w.Header().Set("Content-Length", strconv.FormatInt(v.Size, 10))
				w.Header().Set("X-Grove-SHA256", v.Digest)
				if v.Verification != "" {
					w.Header().Set("X-PackFS-Verification", v.Verification)
				}
				if r.Method == "HEAD" {
					return nil, nil
				}
				if e = x.File(w, v); e != nil {
					panic(http.ErrAbortHandler)
				}
			}
			return nil, nil
		}
	case r.Method == "POST" || r.Method == "DELETE":
		var op g.Operation
		if r.Method == "DELETE" {
			if route != "files" || q.Get("path") == "" {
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
		case route == "files/copy" || route == "files/move":
			e = x.Copy(op, route == "files/move")
		default:
			return nil, tree.Missing
		}
		if e != nil {
			return nil, e
		}
		return x.Commit(op.Token, hash)
	}
	return nil, tree.Missing
}

// Validate only after authorization, retention and path checks on this node.
func fresh(w http.ResponseWriter, r *http.Request, digest string) bool {
	tag := strconv.Quote(digest)
	w.Header().Set("ETag", tag)
	w.Header().Set("Cache-Control", "private, no-cache")
	for candidate := range strings.SplitSeq(r.Header.Get("If-None-Match"), ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || strings.TrimPrefix(candidate, "W/") == tag {
			w.WriteHeader(http.StatusNotModified)
			return true
		}
	}
	return false
}
