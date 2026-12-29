package server

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/wolvever/packfs/internal/tree"
	g "github.com/wolvever/packfs/sdk"
)

const v2Prefix = "/api/v2/"
const v2RevisionHeader = "X-PackFS-Revision"

func revisionV2(id string) bool {
	if len(id) != 32 || strings.ToLower(id) != id {
		return false
	}
	var b [16]byte
	_, err := hex.Decode(b[:], []byte(id))
	return err == nil
}

func methodV2(w http.ResponseWriter, allow string) (any, error) {
	w.Header().Set("Allow", allow)
	w.WriteHeader(http.StatusMethodNotAllowed)
	return nil, nil
}

func writeV2(w http.ResponseWriter, rev g.Revision, err error, status int) (any, error) {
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
		return nil, g.Invalid
	}
	for _, values := range q {
		if len(values) > 1 {
			return nil, g.Invalid
		}
	}
	route := strings.TrimPrefix(r.URL.Path, v2Prefix)
	if native, ok := strings.CutPrefix(route, "sync/"); ok {
		return serveSync(t, w, r, native, q)
	}
	name, revision, base := q.Get("path"), q.Get("revision"), q.Get("baseRevision")
	if name == "" {
		name = "/"
	}
	if !g.Valid(name) || revision != "" && !revisionV2(revision) ||
		base != "" && base != "0" && !revisionV2(base) {
		return nil, g.Invalid
	}
	token := r.Header.Get("Idempotency-Key")
	ctx := r.Context()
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
				return nil, g.Invalid
			}
			out, e := t.PublishV2(ctx, base, token, g.RevisionRequest{Operations: []g.RevisionOperation{{Op: "mkdir", Path: body.Path}}})
			return writeV2(w, out, e, http.StatusCreated)
		case http.MethodDelete:
			recursive, clear := q.Get("recursive"), q.Get("contentsOnly")
			if revision != "" || q.Get("path") == "" || !validBoolV2(recursive) || !validBoolV2(clear) {
				return nil, g.Invalid
			}
			op := g.RevisionOperation{Op: "delete", Path: name, Recursive: recursive == "true", ContentsOnly: clear == "true"}
			out, e := t.PublishV2(ctx, base, token, g.RevisionRequest{Operations: []g.RevisionOperation{op}})
			return writeV2(w, out, e, http.StatusOK)
		}
		return methodV2(w, "GET, POST, DELETE")
	case "files/stat", "files/content":
		if r.Method == http.MethodPut && route == "files/content" {
			format := q.Get("format")
			if revision != "" || q.Get("path") == "" || format != "" && format != "zip" {
				return nil, g.Invalid
			}
			if r.ContentLength > g.PackLimit {
				return nil, g.TooLarge
			}
			out, e := t.WriteV2(ctx, name, base, token, format == "zip", r.Body)
			return writeV2(w, out, e, http.StatusOK)
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if route == "files/content" {
				return methodV2(w, "GET, HEAD, PUT")
			}
			return methodV2(w, "GET, HEAD")
		}
		return nil, readV2(t, w, r, name, revision, route == "files/stat", q.Get("format"))
	case "revisions":
		switch r.Method {
		case http.MethodGet:
			x, e := t.Open(ctx, "")
			if e != nil {
				return nil, e
			}
			records, e := x.History()
			if e != nil {
				return nil, e
			}
			list := make([]g.Revision, len(records))
			for i, row := range records {
				list[i] = row.Revision
			}
			return list, nil
		case http.MethodPost:
			if revision != "" {
				return nil, g.Invalid
			}
			var body g.RevisionRequest
			if e := decode(r, &body); e != nil {
				return nil, e
			}
			out, e := t.PublishV2(ctx, base, token, body)
			return writeV2(w, out, e, http.StatusCreated)
		}
		return methodV2(w, "GET, POST")
	case "uploads":
		if r.Method != http.MethodPost {
			return methodV2(w, "POST")
		}
		var body g.Upload
		if e := decode(r, &body); e != nil {
			return nil, e
		}
		w.Header().Set("Cache-Control", "private, no-store")
		return t.BeginV2(ctx, body)
	}
	parts := strings.Split(route, "/")
	if len(parts) >= 2 && parts[0] == "revisions" && revisionV2(parts[1]) {
		if len(parts) == 3 && parts[2] == "changes" {
			if r.Method != http.MethodGet {
				return methodV2(w, "GET")
			}
			from := q.Get("from")
			if !revisionV2(from) || revision != "" && revision != parts[1] {
				return nil, g.Invalid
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
			var body g.Upload
			if e := decode(r, &body); e != nil {
				return nil, e
			}
			w.Header().Set("Cache-Control", "private, no-store")
			return t.ResumeV2(ctx, id, body)
		}
		part, e := strconv.Atoi(action)
		if e == nil && part >= 0 && strconv.Itoa(part) == action {
			if r.Method != http.MethodPut {
				return methodV2(w, "PUT")
			}
			if r.ContentLength > g.PackLimit {
				return nil, g.TooLarge
			}
			return struct{}{}, t.PutV2(ctx, id, part, r.Body)
		}
	}
	return nil, tree.Missing
}

func validBoolV2(v string) bool { return v == "" || v == "true" || v == "false" }

func readV2(t *tree.Tree, w http.ResponseWriter, r *http.Request, name, rev string, stat bool, format string) error {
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
		if fresh(w, r, g.Hash(body)) {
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
	case file.Directory && format == "zip":
		if r.Method != http.MethodHead {
			write, e := x.PrepareZIPV2(name)
			if e != nil {
				return e
			}
			w.Header().Set("Content-Type", "application/zip")
			if e = write(w); e != nil {
				panic(http.ErrAbortHandler)
			}
		} else {
			w.Header().Set("Content-Type", "application/zip")
		}
		return nil
	case file.Directory || file.Symlink != "" || format != "":
		return g.Invalid
	}
	if file.Verification == "" && fresh(w, r, file.Digest) {
		return nil
	}
	if r.Method == http.MethodGet && file.Size > g.SmallFile {
		target, err := x.Direct(name)
		if err != nil {
			return err
		}
		// A redirect cannot convey required provider headers. Stream that
		// object here, as with files stored inside a shared pack.
		if target.URL != "" && len(target.Headers) == 0 {
			u, e := url.Parse(target.URL)
			if e == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Fragment == "" {
				w.Header().Set("Location", target.URL)
				w.Header().Set("Cache-Control", "private, no-store")
				w.WriteHeader(http.StatusTemporaryRedirect)
				return nil
			}
		}
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(file.Size, 10))
	w.Header().Set("X-Grove-SHA256", file.Digest)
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
			return nil, g.Invalid
		}
	}
	recursive := q.Get("recursive")
	if !validBoolV2(recursive) || from != "" && recursive != "" {
		return nil, g.Invalid
	}
	c := cursorV2{Query: g.Hash([]byte(strings.Join([]string{t.Root, name, from, strconv.FormatBool(recursive == "true")}, "\x00")))}
	if token := q.Get("cursor"); token != "" {
		if len(token) > 16384 {
			return nil, g.Invalid
		}
		raw, e := base64.RawURLEncoding.DecodeString(token)
		var got cursorV2
		if e != nil || json.Unmarshal(raw, &got) != nil || got.Query != c.Query || !g.Valid(got.After) ||
			!g.Under(got.After, name) || !revisionV2(got.Revision) || rev != "" && rev != got.Revision {
			return nil, g.Invalid
		}
		c = got
		rev = got.Revision
	}
	var out g.Listing
	var next string
	if from != "" {
		all, e := t.Changes(r.Context(), name, from, rev)
		if e != nil {
			return nil, e
		}
		out, next = changePageV2(all, c.After, limit)
	} else {
		x, e := t.Open(r.Context(), rev)
		if e != nil {
			return nil, e
		}
		if name != "/" {
			v, e := x.Lookup(name)
			if e != nil {
				return nil, e
			}
			if !v.Directory {
				return nil, g.Invalid
			}
		}
		var rows []g.File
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
		out = g.Listing{Revision: x.ID, Files: rows}
	}
	if out.Files == nil {
		out.Files = []g.File{}
	}
	if next != "" {
		c.After, c.Revision = next, out.Revision
		out.Next = base64.RawURLEncoding.EncodeToString(tree.JSON(c))
	}
	w.Header().Set(v2RevisionHeader, out.Revision)
	return out, nil
}

func childrenV2(x *tree.Tx, dir, after string, limit int) ([]g.File, error) {
	out := make([]g.File, 0, min(limit, 256))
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

func changePageV2(all g.Listing, after string, limit int) (g.Listing, string) {
	fi := sort.Search(len(all.Files), func(i int) bool { return all.Files[i].Path > after })
	ri := sort.SearchStrings(all.Removed, after)
	if ri < len(all.Removed) && all.Removed[ri] == after {
		ri++
	}
	f, d := fi, ri
	next := ""
	for range limit {
		if f < len(all.Files) && (d == len(all.Removed) || all.Files[f].Path < all.Removed[d]) {
			next = all.Files[f].Path
			f++
		} else if d < len(all.Removed) {
			next = all.Removed[d]
			d++
		} else {
			break
		}
	}
	if f == len(all.Files) && d == len(all.Removed) {
		next = ""
	}
	return g.Listing{Revision: all.Revision, Files: all.Files[fi:f], Removed: all.Removed[ri:d]}, next
}
