package server

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/tree"
)

const v2Prefix = "/api/v2/"
const v2RevisionHeader = "X-PackFS-Revision"

func revisionV2(id string) bool { return api.ValidID(id) }

func methodV2(w http.ResponseWriter, allow string) (any, error) {
	w.Header().Set("Allow", allow)
	w.WriteHeader(http.StatusMethodNotAllowed)
	return nil, nil
}

func writeV2(w http.ResponseWriter, rev api.Revision, err error, status int) (any, error) {
	if err != nil {
		return nil, err
	}
	w.Header().Set(v2RevisionHeader, rev.ID)
	w.Header().Set("Content-Type", "application/json")
	if status == http.StatusCreated {
		w.Header().Set("Location", v2Prefix+"revisions/"+rev.ID)
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(rev)
	return nil, nil
}

func serveV2(t *tree.Tree, w http.ResponseWriter, r *http.Request) (any, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, api.Invalid
	}
	for _, values := range q {
		if len(values) > 1 {
			return nil, api.Invalid
		}
	}
	route := strings.TrimPrefix(r.URL.Path, v2Prefix)
	if route == "files/content" && (q.Has("format") || q.Has("mode") || (r.Method != http.MethodPost && q.Get("path") == "")) {
		return nil, api.Invalid
	}
	name, revision, base := q.Get("path"), q.Get("revision"), q.Get("baseRevision")
	if name == "" {
		name = "/"
	}
	if !api.Valid(name) || revision != "" && !revisionV2(revision) ||
		base != "" && base != "0" && !revisionV2(base) {
		return nil, api.Invalid
	}
	token := r.Header.Get("Idempotency-Key")
	// JSON replaces invalid UTF-8. A retry could then miss its receipt.
	if len(r.Header.Values("Idempotency-Key")) > 1 || !utf8.ValidString(token) {
		return nil, api.Invalid
	}
	ctx := r.Context()
	p := name
	switch {
	case route == "revisions/changes" && r.Method == "GET":
		if q.Get("since") == "" {
			return nil, api.Invalid
		}
		var digest string
		if r.Header.Get("Accept") == api.ChangeDeltaMediaType {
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
		w.Header().Set("Content-Type", api.ChangeDeltaMediaType)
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
	case route == "files/content" && r.Method == "POST" && r.Header.Get("Accept") == api.DeltaMediaType:
		w.Header().Set("X-PackFS-Delta", "1")
		var in api.DeltaRequest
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
		w.Header().Set("Content-Type", api.DeltaMediaType)
		if err := stream(w); err != nil {
			panic(http.ErrAbortHandler)
		}
		return nil, nil
	case route == "files/content" && r.Method == "POST":
		var in api.Selection
		if e := decode(r, &in); e != nil {
			return nil, e
		}
		if !api.Valid(in.Path) || len(in.Paths) == 0 || len(in.Paths) > api.MaxEntries || in.Revision == "" {
			return nil, api.Invalid
		}
		x, e := t.Open(ctx, in.Revision)
		if e != nil {
			return nil, e
		}
		seen := map[string]bool{}
		rows := make([]tree.Entry, 0, len(in.Paths))
		for _, name := range in.Paths {
			if !api.Valid(name) || name == in.Path || !api.Under(name, in.Path) || seen[name] {
				return nil, api.Invalid
			}
			seen[name] = true
			v, e := x.Lookup(name)
			if e != nil {
				return nil, e
			}
			if v.Directory {
				return nil, api.Invalid
			}
			rows = append(rows, v)
		}
		w.Header().Add("Vary", "Accept")
		if r.Header.Get("Accept") == api.SelectionMediaType {
			if stream := x.PrepareSelection(rows); stream != nil {
				w.Header().Set("Content-Type", api.SelectionMediaType)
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

	case route == "uploads/chunks" && r.Method == "POST":
		var in api.ChunkQuery
		if e := decode(r, &in); e != nil {
			return nil, e
		}
		return t.KnownChunks(ctx, in)
	}
	switch route {
	case "files":
		switch r.Method {
		case http.MethodGet:
			return listV2(t, w, r, q, name, revision, "")
		case http.MethodPost:
			var body struct {
				Path string `json:"path"`
				Type string `json:"type"`
			}
			if e := decode(r, &body); e != nil {
				return nil, e
			}
			if body.Type != "directory" || revision != "" {
				return nil, api.Invalid
			}
			out, e := t.Publish(ctx, base, token, api.RevisionRequest{Operations: []api.RevisionOperation{{Op: "mkdir", Path: body.Path}}})
			return writeV2(w, out, e, http.StatusCreated)
		case http.MethodDelete:
			recursive, clear := q.Get("recursive"), q.Get("contentsOnly")
			if revision != "" || q.Get("path") == "" || !validBoolV2(recursive) || !validBoolV2(clear) {
				return nil, api.Invalid
			}
			op := api.RevisionOperation{Op: "delete", Path: name, Recursive: recursive == "true", ContentsOnly: clear == "true"}
			out, e := t.Publish(ctx, base, token, api.RevisionRequest{Operations: []api.RevisionOperation{op}})
			return writeV2(w, out, e, http.StatusOK)
		}
		return methodV2(w, "GET, POST, DELETE")
	case "files/stat", "files/content":
		if (r.Method == http.MethodPut || r.Method == http.MethodPatch) && route == "files/content" {
			if revision != "" || len(r.Header.Values("Content-Type")) > 1 {
				return nil, api.Invalid
			}
			// A merge must fail on older servers. PUT can replace a directory
			// even if the server ignores an unknown query parameter.
			var media string
			if contentType := r.Header.Get("Content-Type"); contentType != "" {
				media, _, err = mime.ParseMediaType(contentType)
				if err != nil {
					return nil, api.Invalid
				}
			}
			if r.Method == http.MethodPatch {
				digests := r.Header.Values("X-PackFS-Content-SHA256")
				if media == api.VerifiedZIPMediaType {
					if base == "" || len(digests) != 1 {
						return nil, api.Invalid
					}
				} else if media != "application/zip" {
					return nil, api.Invalid
				}
				if len(digests) > 1 || len(digests) == 1 && len(digests[0]) != 64 {
					return nil, api.Invalid
				}
				if r.ContentLength > api.SmallFile {
					return nil, api.TooLarge
				}
				out, e := t.MergeZIP(ctx, name, base, token, r.Body, r.Header.Get("X-PackFS-Content-SHA256"))
				return writeV2(w, out, e, http.StatusOK)
			}
			if media == api.VerifiedZIPMediaType {
				return nil, api.Invalid
			}
			if r.ContentLength > api.PackLimit {
				return nil, api.TooLarge
			}
			out, e := t.WriteContent(ctx, name, base, token, media == "application/zip", r.Body)
			return writeV2(w, out, e, http.StatusOK)
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if route == "files/content" {
				return methodV2(w, "GET, HEAD, PUT, PATCH, POST")
			}
			return methodV2(w, "GET, HEAD")
		}
		return nil, readV2(t, w, r, name, revision, route == "files/stat")
	case "revisions":
		switch r.Method {
		case http.MethodGet:
			records, e := t.History(ctx)
			if e != nil {
				return nil, e
			}
			list := make([]api.Revision, len(records))
			for i, row := range records {
				list[i] = row.Revision
			}
			return list, nil
		case http.MethodPost:
			if revision != "" {
				return nil, api.Invalid
			}
			if id, has := q["uploadId"]; has {
				if !api.ValidID(id[0]) || base != "" || token != "" {
					return nil, api.Invalid
				}
				var completion api.Completion
				if r.ContentLength != 0 {
					if err := decode(r, &completion); err != nil {
						return nil, err
					}
				}
				out, e := t.FinishWith(ctx, id[0], completion)
				return writeV2(w, out, e, http.StatusCreated)
			}
			var body api.RevisionRequest
			if e := decode(r, &body); e != nil {
				return nil, e
			}
			out, e := t.Publish(ctx, base, token, body)
			return writeV2(w, out, e, http.StatusCreated)
		}
		return methodV2(w, "GET, POST")
	case "uploads":
		if r.Method != http.MethodPost {
			return methodV2(w, "POST")
		}
		var body api.Upload
		if e := decode(r, &body); e != nil {
			return nil, e
		}
		w.Header().Set("Cache-Control", "private, no-store")
		return t.StartUpload(ctx, body, q.Get("mode"))
	}
	parts := strings.Split(route, "/")
	if len(parts) >= 2 && parts[0] == "revisions" && revisionV2(parts[1]) {
		if len(parts) == 3 && parts[2] == "changes" {
			if r.Method != http.MethodGet {
				return methodV2(w, "GET")
			}
			from := q.Get("from")
			if !revisionV2(from) || revision != "" && revision != parts[1] {
				return nil, api.Invalid
			}
			return listV2(t, w, r, q, name, parts[1], from)
		}
		if len(parts) == 2 {
			if r.Method != http.MethodGet {
				return methodV2(w, "GET")
			}
			x, e := t.Open(ctx, parts[1])
			if e != nil {
				return nil, e
			}
			return x.Revision, nil
		}
	}
	if len(parts) == 3 && parts[0] == "uploads" && revisionV2(parts[1]) {
		id, action := parts[1], parts[2]
		if action == "resume" {
			if r.Method != http.MethodPost {
				return methodV2(w, "POST")
			}
			var body api.Upload
			if e := decode(r, &body); e != nil {
				return nil, e
			}
			w.Header().Set("Cache-Control", "private, no-store")
			return t.ResumeUpload(ctx, id, body, q.Get("mode"))
		}
		part, e := strconv.Atoi(action)
		if e == nil && part >= 0 && strconv.Itoa(part) == action {
			if r.Method != http.MethodPut {
				return methodV2(w, "PUT")
			}
			if r.ContentLength > api.PackLimit {
				return nil, api.TooLarge
			}
			return struct{}{}, t.Put(ctx, id, part, r.Body)
		}
	}
	return nil, tree.Missing
}

func validBoolV2(v string) bool { return v == "" || v == "true" || v == "false" }

func readV2(t *tree.Tree, w http.ResponseWriter, r *http.Request, name, rev string, stat bool) error {
	x, e := t.Open(r.Context(), rev)
	if e != nil {
		return e
	}
	file, e := x.Lookup(name)
	if e != nil {
		return e
	}
	w.Header().Set(v2RevisionHeader, x.ID)
	if stat {
		body := tree.JSON(file.File)
		if fresh(w, r, api.Hash(body)) {
			return nil
		}
		body = append(body, '\n')
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if r.Method != http.MethodHead {
			if _, e := w.Write(body); e != nil {
				panic(http.ErrAbortHandler)
			}
		}
		return nil
	}
	switch {
	case file.Directory:
		w.Header().Add("Vary", "Accept")
		frames := rev != "" && r.Header.Get("Accept") == api.SelectionMediaType
		if r.Method == http.MethodHead && !frames {
			w.Header().Set("Content-Type", "application/zip")
			return nil
		}
		write, media, e := x.PrepareDirectory(name, frames)
		if e != nil {
			return e
		}
		w.Header().Set("Content-Type", media)
		if r.Method != http.MethodHead {
			if e = write(w); e != nil {
				panic(http.ErrAbortHandler)
			}
		}
		return nil
	case file.Symlink != "":
		return api.Invalid
	}
	if file.Verification == "" && fresh(w, r, file.Digest) {
		return nil
	}
	if r.Method == http.MethodGet && file.Size > api.SmallFile {
		target, err := x.DownloadTarget(file)
		if err != nil {
			return err
		}
		if redirectObject(w, target) {
			return nil
		}
	}
	// Keep direct transfers and streaming exports on their existing paths.
	// A packed byte range needs the original, verified file, not ZIP offsets.
	if file.CanRange() {
		w.Header().Set("Accept-Ranges", "bytes")
		if span := singleRange(r, w.Header().Get("ETag")); span != "" {
			// An empty suffix would produce an inverted Content-Range.
			if tail, ok := strings.CutPrefix(span, "-"); ok && strings.Trim(tail, "0 +\t") == "" {
				w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(file.Size, 10))
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return nil
			}
			reader, err := x.SmallReader(file)
			if err != nil {
				return err
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeContent(w, r, "", time.Time{}, reader)
			return nil
		}
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(file.Size, 10))
	w.Header().Set("X-PackFS-SHA256", file.Digest)
	if file.Verification != "" {
		w.Header().Set("X-PackFS-Verification", file.Verification)
	}
	if r.Method != http.MethodHead {
		if e = x.File(w, file); e != nil {
			panic(http.ErrAbortHandler)
		}
	}
	return nil
}

// All other requests retain the normal full-body headers and streaming path.
func singleRange(r *http.Request, tag string) string {
	if r.Method != http.MethodGet || len(r.Header.Values("Range")) != 1 {
		return ""
	}
	if validator := r.Header.Get("If-Range"); validator != "" && validator != tag {
		return ""
	}
	span, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes=")
	if !ok || strings.Contains(span, ",") {
		return ""
	}
	return strings.TrimSpace(span)
}

// A cursor is a position in a particular query, not permission to read a
// revision. The normal retention and authorization checks still run.
type cursorV2 struct {
	Query    string `json:"q"`
	Revision string `json:"r"`
	After    string `json:"a"`
}

func listV2(t *tree.Tree, w http.ResponseWriter, r *http.Request, q url.Values, name, rev, from string) (any, error) {
	limit := 1000
	if raw := q.Get("limit"); raw != "" {
		var e error
		limit, e = strconv.Atoi(raw)
		if e != nil || limit < 1 || limit > 10000 {
			return nil, api.Invalid
		}
	}
	recursive := q.Get("recursive")
	desc := q.Get("descendantsOnly")
	if !validBoolV2(desc) || desc != "" && recursive != "true" || !validBoolV2(recursive) || from != "" && recursive != "" {
		return nil, api.Invalid
	}
	c := cursorV2{Query: api.Hash([]byte(strings.Join([]string{t.Root, name, from, desc, strconv.FormatBool(recursive == "true")}, "\x00")))}
	if token := q.Get("cursor"); token != "" {
		if len(token) > 16384 {
			return nil, api.Invalid
		}
		raw, e := base64.RawURLEncoding.DecodeString(token)
		var got cursorV2
		if e != nil || json.Unmarshal(raw, &got) != nil || got.Query != c.Query || !api.Valid(got.After) ||
			!api.Under(got.After, name) || !revisionV2(got.Revision) || rev != "" && rev != got.Revision {
			return nil, api.Invalid
		}
		c = got
		rev = got.Revision
	}
	var out api.Listing
	var next string
	if from != "" {
		page, e := t.ChangesPage(r.Context(), name, from, rev, c.After, limit)
		if e != nil {
			return nil, e
		}
		out, next = page, page.Next
	} else {
		x, e := t.Open(r.Context(), rev)
		if e != nil {
			return nil, e
		}
		if name != "/" && desc != "true" {
			v, e := x.Lookup(name)
			if e != nil {
				return nil, e
			}
			if !v.Directory {
				return nil, api.Invalid
			}
		}
		var rows []api.File
		if recursive == "true" {
			rows, e = x.Files(name, c.After, limit+1)
		} else {
			rows, e = childrenV2(x, name, c.After, limit+1)
		}
		if e != nil {
			return nil, e
		}
		if len(rows) > limit {
			rows = rows[:limit]
			next = rows[limit-1].Path
		}
		out = api.Listing{Revision: x.ID, Files: rows}
		if desc == "true" {
			// Early PATCH implementations checked member CRCs only.
			w.Header().Set("X-PackFS-Verified-ZIP", "1")
		}
		// A nonempty page already identifies a directory. On an empty first
		// page, distinguish a file, an empty directory and a missing path.
		if desc == "true" && name != "/" && c.After == "" && len(rows) == 0 && x.ID != "0" {
			entry, err := x.Lookup(name)
			if err == nil {
				out.Entry = &entry.File
			} else if errors.Is(err, tree.Missing) {
				out.Missing = true
			} else {
				return nil, err
			}
		}
	}
	if out.Files == nil {
		out.Files = []api.File{}
	}
	if next != "" {
		c.After, c.Revision = next, out.Revision
		out.Next = base64.RawURLEncoding.EncodeToString(tree.JSON(c))
	}
	w.Header().Set(v2RevisionHeader, out.Revision)
	return out, nil
}

func childrenV2(x *tree.Tx, dir, after string, limit int) ([]api.File, error) {
	out := make([]api.File, 0, min(limit, 256))
	prefix := strings.TrimSuffix(dir, "/") + "/"
	for len(out) < limit {
		rows, e := x.Files(dir, after, min(256, limit-len(out)))
		if e != nil || len(rows) == 0 {
			return out, e
		}
		for _, row := range rows {
			after = row.Path
			rel := strings.TrimPrefix(row.Path, prefix)
			if end := strings.IndexByte(rel, '/'); end >= 0 {
				after = prefix + rel[:end] + "/\xff"
				continue
			}
			out = append(out, row)
		}
	}
	return out, nil
}

// A redirect cannot convey extra provider headers. Stream those objects locally.
func redirectObject(w http.ResponseWriter, target api.Target) bool {
	if target.URL == "" || len(target.Headers) != 0 {
		return false
	}
	u, e := url.Parse(target.URL)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	w.Header().Set("Location", target.URL)
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusTemporaryRedirect)
	return true
}
