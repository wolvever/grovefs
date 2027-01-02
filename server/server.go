// Package server exposes PackFS to a single principal or a trusted API service.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
)

type Server struct {
	// SourceZIPs maps exact roots to the archive digests and keys that they may read.
	// Configure SourceDB and SourceZIPs together before serving requests.
	SnapshotTargets map[string]*tree.SnapshotTarget
	SourceDB        store.Store
	SourceZIPs      map[string]map[string]string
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
	return &tree.Tree{Snapshot: s.SnapshotTargets[scope], SourceZIPs: s.SourceZIPs[scope], SourceDB: s.SourceDB, GroupPages: !s.PlainPages, ReuseChunks: s.ReuseChunks, ChunkCloud: s.ChunkCloud, TrustClientSHA256: s.TrustClientSHA256, Root: s.Prefix + "/" + api.Hash([]byte(scope)), DB: s.DB, Keep: k, Cache: s.Cache}
}
func (s Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.Token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.Token)) != 1 {
		http.Error(w, "unauthorized", 401)
		return
	}
	scope := r.Header.Get("X-PackFS-Root")
	if !api.Valid(scope) {
		http.Error(w, "invalid root", 400)
		return
	}
	limit := int64(16 << 20)
	if r.Method == "PUT" {
		limit = api.PackLimit
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	t := s.Tree(scope)
	var res any
	var err error
	if strings.HasPrefix(r.URL.Path, v2Prefix) {
		res, err = serveV2(t, w, r)
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			err = api.TooLarge
		}
	} else {
		err = tree.Missing
	}
	if err != nil {
		code := 500
		msg := "storage failure"
		switch {
		case tree.IsMetadataError(err):
			msg = "retained metadata is missing or invalid. Stop writes and run packfsd -check"
		case errors.Is(err, api.TooManyFiles), errors.Is(err, api.TooManyDirs), errors.Is(err, api.TooLarge):
			code = http.StatusRequestEntityTooLarge
			msg = err.Error()
		case errors.Is(err, api.Invalid), errors.Is(err, store.Invalid):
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
		type failure struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		var conflict *tree.PathConflict
		if tree.IsMetadataError(err) {
			json.NewEncoder(w).Encode(failure{"MetadataUnavailable", msg})
		} else if errors.As(err, &conflict) {
			json.NewEncoder(w).Encode(map[string]any{"message": conflict.Error(), "code": "RevisionConflict", "base": conflict.Base, "head": conflict.Head, "conflicts": conflict.Paths})
		} else {
			json.NewEncoder(w).Encode(failure{http.StatusText(code), msg})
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
		return api.TooLarge
	}
	return api.Invalid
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
