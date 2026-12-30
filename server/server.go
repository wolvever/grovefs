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
	"net/url"
	"strconv"
	"strings"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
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
	return &tree.Tree{GroupPages: !s.PlainPages, ReuseChunks: s.ReuseChunks, ChunkCloud: s.ChunkCloud, TrustClientSHA256: s.TrustClientSHA256, Root: s.Prefix + "/" + packfs.Hash([]byte(scope)), DB: s.DB, Keep: k, Cache: s.Cache}
}
func (s Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.Token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.Token)) != 1 {
		http.Error(w, "unauthorized", 401)
		return
	}
	scope := r.Header.Get("X-PackFS-Root")
	if !packfs.Valid(scope) {
		http.Error(w, "invalid root", 400)
		return
	}
	limit := int64(16 << 20)
	if r.Method == "PUT" {
		limit = packfs.PackLimit
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	t := s.Tree(scope)
	var res any
	var err error
	if strings.HasPrefix(r.URL.Path, v2Prefix) {
		res, err = serveV2(t, w, r)
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			err = packfs.TooLarge
		}
	} else if route, ok := strings.CutPrefix(r.URL.Path, v1Prefix); ok {
		res, err = serveV1(t, w, r, route)
	} else {
		err = tree.Missing
	}
	if err != nil {
		code := 500
		msg := "storage failure"
		switch {
		case tree.IsMetadataError(err):
			msg = "retained metadata is missing or invalid. Stop writes and run packfsd -check"
		case errors.Is(err, packfs.TooManyFiles), errors.Is(err, packfs.TooManyDirs), errors.Is(err, packfs.TooLarge):
			code = http.StatusRequestEntityTooLarge
			msg = err.Error()
		case errors.Is(err, packfs.Invalid), errors.Is(err, store.Invalid):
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
		if tree.IsMetadataError(err) {
			json.NewEncoder(w).Encode(map[string]string{"message": msg, "code": "MetadataUnavailable"})
		} else if errors.As(err, &conflict) {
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
		return packfs.TooLarge
	}
	return packfs.Invalid
}

// Native sync keeps the streaming, delta and ticket formats independent of
// the public file API. Both routes use the same storage and transfer code.
func serveSync(t *tree.Tree, w http.ResponseWriter, r *http.Request, route string, q url.Values) (any, error) {
	ctx := r.Context()
	p := q.Get("path")
	if p == "" {
		p = "/"
	}
	if !packfs.Valid(p) {
		return nil, packfs.Invalid
	}
	parts := strings.Split(route, "/")
	switch {
	case route == "changes" && r.Method == "GET":
		var digest string
		if r.Header.Get("Accept") == packfs.ChangeDeltaMediaType {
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
		w.Header().Set("Content-Type", packfs.ChangeDeltaMediaType)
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
		var in packfs.DeltaRequest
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
		w.Header().Set("Content-Type", packfs.DeltaMediaType)
		if err := stream(w); err != nil {
			panic(http.ErrAbortHandler)
		}
		return nil, nil
	case route == "downloads" && r.Method == "POST":
		var in packfs.Selection
		if e := decode(r, &in); e != nil {
			return nil, e
		}
		if !packfs.Valid(in.Path) || len(in.Paths) == 0 || len(in.Paths) > packfs.MaxEntries || in.Revision == "" {
			return nil, packfs.Invalid
		}
		x, e := t.Open(ctx, in.Revision)
		if e != nil {
			return nil, e
		}
		seen := map[string]bool{}
		rows := make([]tree.Entry, 0, len(in.Paths))
		for _, name := range in.Paths {
			if !packfs.Valid(name) || name == in.Path || !packfs.Under(name, in.Path) || seen[name] {
				return nil, packfs.Invalid
			}
			seen[name] = true
			v, e := x.Lookup(name)
			if e != nil {
				return nil, e
			}
			if v.Directory {
				return nil, packfs.Invalid
			}
			rows = append(rows, v)
		}
		w.Header().Add("Vary", "Accept")
		if r.Header.Get("Accept") == packfs.SelectionMediaType {
			if stream := x.PrepareSelection(rows); stream != nil {
				w.Header().Set("Content-Type", packfs.SelectionMediaType)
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
		var q packfs.ChunkQuery
		if e := decode(r, &q); e != nil {
			return nil, e
		}
		return t.KnownChunks(ctx, q)
	case route == "uploads" && r.Method == "POST":
		w.Header().Set("Cache-Control", "private, no-store")
		var u packfs.Upload
		if e := decode(r, &u); e != nil {
			return nil, e
		}
		return t.Begin(ctx, u)
	case len(parts) == 3 && parts[0] == "uploads":
		if parts[2] == "resume" && r.Method == "POST" {
			w.Header().Set("Cache-Control", "private, no-store")
			var u packfs.Upload
			if e := decode(r, &u); e != nil {
				return nil, e
			}
			return t.Resume(ctx, parts[1], u)
		}
		if parts[2] == "commit" && r.Method == "POST" {
			var v packfs.Completion
			if r.ContentLength != 0 {
				if e := decode(r, &v); e != nil {
					return nil, e
				}
			}
			return t.FinishWith(ctx, parts[1], v)
		}
		if r.Method != "PUT" {
			return nil, packfs.Invalid
		}
		i, e := strconv.Atoi(parts[2])
		if e != nil {
			return nil, packfs.Invalid
		}
		return struct{}{}, t.Put(ctx, parts[1], i, r.Body)
	case r.Method == "GET" && len(parts) == 2 && parts[0] == "revisions" && parts[1] != "":
		x, err := t.Open(ctx, parts[1])
		if err != nil {
			return nil, err
		}
		return x.Revision, nil
	case r.Method == "GET" && route == "files",
		(r.Method == "GET" || r.Method == "HEAD") && (route == "downloads" || route == "files/stat"):
		rev := q.Get("revision")
		x, e := t.Open(ctx, rev)
		if e != nil {
			return nil, e
		}
		switch route {
		case "files":
			n := 1000
			if v := q.Get("limit"); v != "" {
				n, e = strconv.Atoi(v)
				if e != nil || n < 1 || n > 10000 {
					return nil, packfs.Invalid
				}
			}
			if q.Get("cursor") != "" && rev == "" {
				return nil, packfs.Invalid
			}
			rows, e := x.Files(p, q.Get("cursor"), n+1)
			if e != nil {
				return nil, e
			}
			page := packfs.Listing{Revision: x.ID}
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
			w.Header().Set("X-PackFS-Revision", x.ID)
			if route == "files/stat" {
				data := tree.JSON(v.File)
				if fresh(w, r, packfs.Hash(data)) {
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
					return nil, packfs.Invalid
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
				w.Header().Set("X-PackFS-SHA256", v.Digest)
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
