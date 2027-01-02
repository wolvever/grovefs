package tree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"strings"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func (t *Tree) stageUpload(ctx context.Context, req api.Upload) (api.Ticket, error) {
	// The ticket grants only a transfer. Edit policy comes from the atomic
	// publication, which may use several independent tickets.
	if req.Operation != (api.Operation{Path: req.Path}) || req.RemoveFilesOnly || req.Paths || req.Reuse || req.Single ||
		req.FileCount != 0 || len(req.Dirs)+len(req.Remove)+len(req.Copies)+len(req.Chunked)+len(req.Symlinks) != 0 ||
		len(req.Parts) == 0 {
		return api.Ticket{}, Bad
	}
	first := req.Parts[0]
	switch first.Kind {
	case "zip":
		if first.File != nil || len(req.Parts) != 1 {
			return api.Ticket{}, Bad
		}
	case "blob":
		if first.File == nil || req.Path == "/" || first.File.Path != req.Path {
			return api.Ticket{}, Bad
		}
		for _, part := range req.Parts {
			if part.Kind != "blob" || part.File == nil || *part.File != *first.File {
				return api.Ticket{}, Bad
			}
		}
	default:
		return api.Ticket{}, Bad
	}
	return t.begin(ctx, req, "stage")
}

func validBase(base string) bool {
	return base == "" || base == "0" || revisionID(base)
}

func (t *Tree) Publish(ctx context.Context, base, token string, req api.RevisionRequest) (api.Revision, error) {
	if !validBase(base) || len(token) > 128 || len(req.Operations) == 0 {
		return api.Revision{}, Bad
	}
	if len(req.Operations) > api.MaxEntries {
		return api.Revision{}, api.TooLarge
	}
	used := make(map[string]bool)
	for _, op := range req.Operations {
		if !validRevisionOperation(op) || op.UploadID != "" && used[op.UploadID] {
			return api.Revision{}, Bad
		}
		if op.UploadID != "" {
			used[op.UploadID] = true
		}
	}

	hint := base
	if len(used) > 0 && base == "0" {
		hint = "" // The first upload already reserved the head.
	}
	x, err := t.openRequest(ctx, "", hint, token)
	if err != nil {
		return api.Revision{}, err
	}
	if len(used) > 0 && x.tag == "" {
		return api.Revision{}, Missing
	}
	hash := api.Hash(append([]byte("v2/revisions\x00"+base+"\x00"), JSON(req)...))
	if rev, err := x.Check(base, token, hash); err != nil || rev != nil {
		if rev != nil {
			return *rev, nil
		}
		return api.Revision{}, err
	}

	for _, op := range req.Operations {
		if err := ctx.Err(); err != nil {
			return api.Revision{}, err
		}
		switch op.Op {
		case "mkdir", "create":
			err = x.createEntry(op.Path, op.Op == "mkdir")
		case "delete":
			err = x.Remove(op.Path, op.Recursive, op.ContentsOnly)
		case "copy", "move":
			err = x.copy(api.Operation{
				Path: op.From.Path, To: op.Path, Revision: op.From.Revision, Overwrite: op.Overwrite,
			}, op.Op == "move", true)
		case "write", "import":
			var limit time.Time
			limit, err = x.consumeUpload(op)
			// Another publisher may have joined the same blob and removed
			// its parts after this request checked the head.
			if op.Op == "write" && (errors.Is(err, Missing) || errors.Is(err, Conflict)) {
				return x.resolveRetry(token, hash, err)
			}
			if err == nil {
				err = store.SyncPublished(t.DB, t.Key(ticketKey(op.UploadID)))
			}
			if x.expires.IsZero() || limit.Before(x.expires) {
				x.expires = limit
			}
		}
		if err != nil {
			return api.Revision{}, err
		}
	}
	return x.Commit(token, hash)
}

func validRevisionOperation(op api.RevisionOperation) bool {
	if !api.Valid(op.Path) {
		return false
	}
	if op.Op == "copy" || op.Op == "move" {
		if op.From == nil || !api.Valid(op.From.Path) ||
			op.From.Revision != "" && (op.Op == "move" || !revisionID(op.From.Revision)) {
			return false
		}
		op.From = nil
		op.Overwrite = false
	}
	if op.Op == "write" || op.Op == "import" {
		if !revisionID(op.UploadID) {
			return false
		}
		if op.Op == "import" {
			if op.Mode != "merge" && op.Mode != "replace" {
				return false
			}
			op.Mode = ""
		}
		op.UploadID = ""
		op.Completion = api.Completion{}
	}
	if op.From != nil || op.Overwrite || op.Mode != "" || op.UploadID != "" ||
		len(op.Completion.ETags)+len(op.Completion.CRC32) != 0 {
		return false
	}
	switch op.Op {
	case "delete":
		return true
	case "write", "mkdir", "create":
		return op.Path != "/" && !op.Recursive && !op.ContentsOnly
	case "copy", "move", "import":
		return !op.Recursive && !op.ContentsOnly
	default:
		return false
	}
}

func (x *Tx) createEntry(p string, directory bool) error {
	if _, err := x.Lookup(p); err == nil {
		return Conflict
	} else if !errors.Is(err, Missing) {
		return err
	}
	file := api.File{Path: p, Directory: directory}
	if !directory {
		file.Digest = api.Hash(nil)
	}
	return x.Set(Entry{File: file})
}

func (x *Tx) prepareDirectory(p string, replace bool) error {
	dir, err := x.Lookup(p)
	if errors.Is(err, Missing) {
		return x.Set(Entry{File: api.File{Path: p, Directory: true}})
	}
	if err != nil {
		return err
	}
	if !dir.Directory {
		return Conflict
	}
	if replace {
		return x.Remove(p, true, true)
	}
	return nil
}

func (x *Tx) consumeUpload(op api.RevisionOperation) (time.Time, error) {
	id := op.UploadID
	s, err := x.ticket(x.ctx, id)
	if err != nil {
		return time.Time{}, err
	}
	if s.Kind != "stage" || s.Path != op.Path || len(s.Parts) == 0 {
		return time.Time{}, Missing
	}
	part := s.Parts[0]
	c := op.Completion
	for i, tag := range c.ETags {
		if i < 0 || i >= len(s.Parts) || len(tag) == 0 || len(tag) > 256 || strings.ContainsAny(tag, "\r\n") {
			return time.Time{}, Bad
		}
		s.Parts[i].ETag = tag
	}
	var checksum *uint32
	for i, value := range c.CRC32 {
		if i != 0 || !s.ProviderCRC32 || s.Multipart[0] == "" {
			return time.Time{}, Bad
		}
		if x.TrustClientSHA256 {
			checksum = &value
		}
	}
	if op.Op == "import" && part.Kind == "zip" {
		return s.Expires, x.importZIP(partKey(id, 0), part, op.Path, op.Mode == "replace")
	}
	if op.Op != "write" || part.Kind != "blob" || part.File == nil {
		return time.Time{}, Bad
	}
	file := Entry{File: *part.File}
	if err := x.blob(x.ctx, id, 0, s.Multipart[0], s.Parts, &file, checksum, nil); err != nil {
		return time.Time{}, err
	}
	return s.Expires, x.Set(file)
}

func (t *Tree) WriteContent(ctx context.Context, name, base, token string, archive bool, body io.Reader) (api.Revision, error) {
	kind := "file"
	if archive {
		kind = "zip"
	}
	return t.writeContent(ctx, name, base, token, kind, body, api.PackLimit, "")
}

// MergeZIP keeps unrelated entries. Its receipt must never satisfy a retry
// that would replace the directory with the same bytes.
func (t *Tree) MergeZIP(ctx context.Context, name, base, token string, body io.Reader, wantDigest string) (api.Revision, error) {
	return t.writeContent(ctx, name, base, token, "zip-merge", body, api.SmallFile, wantDigest)
}

func (t *Tree) writeContent(ctx context.Context, name, base, token, kind string, body io.Reader, limit int64, wantDigest string) (api.Revision, error) {
	if !api.Valid(name) || name == "/" && kind == "file" || !validBase(base) || len(token) > 128 {
		return api.Revision{}, Bad
	}
	if err := ctx.Err(); err != nil {
		return api.Revision{}, err
	}
	// Small edits need a seekable reader for verification and publication.
	// Spill larger requests to disk without trusting Content-Length.
	const inMemory = 64 << 10
	buf := scanBuffers.Get().(*bytes.Buffer)
	buf.Reset()
	defer releaseScanBuffer(buf)
	n, err := buf.ReadFrom(io.LimitReader(body, inMemory+1))
	if err != nil {
		return api.Revision{}, err
	}
	var f interface {
		io.ReaderAt
		io.ReadSeeker
	}
	var sum string
	var crc uint32
	data := buf.Bytes()
	if n > inMemory {
		tmp, err := os.CreateTemp(store.TempDir(t.DB), "packfs-write-*")
		if err != nil {
			return api.Revision{}, err
		}
		defer closeTemp(tmp)
		f = tmp
		digest, checksum := sha256.New(), crc32.NewIEEE()
		n, err = io.Copy(io.MultiWriter(tmp, digest, checksum), io.LimitReader(io.MultiReader(bytes.NewReader(data), body), limit+1))
		if err != nil {
			return api.Revision{}, err
		}
		if n > limit {
			return api.Revision{}, api.TooLarge
		}
		sum = hex.EncodeToString(digest.Sum(nil))
		crc = checksum.Sum32()
	} else if wantDigest != "" {
		sum = api.Hash(data)
	}
	// Member CRCs do not cover ZIP paths or executable bits.
	if wantDigest != "" && sum != wantDigest {
		return api.Revision{}, Bad
	}
	x, err := t.openRequest(ctx, "", base, token)
	if err != nil {
		return api.Revision{}, err
	}
	// A possible retry still needs the exact body hash.
	if sum == "" {
		sum = api.Hash(data)
	}
	hash := api.Hash([]byte("v2/content\x00" + kind + "\x00" + name + "\x00" + base + "\x00" + sum))
	if rev, err := x.Check(base, token, hash); err != nil || rev != nil {
		if rev != nil {
			return *rev, nil
		}
		return api.Revision{}, err
	}

	if n <= inMemory {
		// Only edits that can proceed need owned bytes for the store and
		// the edit cache. Never publish or retain the pooled slice.
		data = bytes.Clone(data)
		f = bytes.NewReader(data)
		if kind == "file" {
			crc = crc32.ChecksumIEEE(data)
		}
	}
	key := partKey(ID(), 0)
	wireBytes := len(data)
	smallEdit := kind == "zip-merge" && n <= autoPackLimit && x.Cache != nil
	if kind == "zip-merge" && n <= inMemory && x.Head.Replay {
		if packed := x.inlineZIP(data, name, token, hash); packed != nil {
			data = packed
			key = partKey(x.replay.inline.ID, 0)
			f, n = bytes.NewReader(data), int64(len(data))
		}
	}
	if kind != "file" {
		err = x.unpackZIP(f, n, key, name, kind == "zip")
	} else {
		v := Entry{File: api.File{Path: name, Size: n, Digest: sum}, CRC: crc}
		// Set would keep the prior segments for identical verified bytes.
		// Publish the receipt without uploading an unreachable duplicate.
		old, e := x.Lookup(name)
		if e == nil && old.File == v.File {
			return x.Commit(token, hash)
		}
		if e != nil && !errors.Is(e, Missing) {
			return api.Revision{}, e
		}
		if n != 0 {
			v.Data = []Segment{{Key: key, Length: n}}
		}
		err = x.Set(v)
	}
	if err != nil {
		return api.Revision{}, err
	}
	if n != 0 {
		var remember bool
		// A separate replay record already contains the input offsets.
		if smallEdit && (!x.Head.Replay || x.replay.inline != nil) {
			data, remember = x.compactEdit(key, data, wireBytes)
			if x.replay.inline != nil {
				key = partKey(x.replay.inline.ID, 0)
			}
			f, n = bytes.NewReader(data), int64(len(data))
		}
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return api.Revision{}, err
		}
		rev, err := x.commitWith(token, hash, func(ctx context.Context) error {
			return mapStoreErr(t.DB.Put(ctx, t.Key(key), f, n, ""))
		})
		if err == nil && smallEdit {
			// The full object can serve a checkout. Only original inputs
			// may donate bytes to another edit.
			cacheKey := x.Key(key) + ":0:-1"
			if remember {
				cacheKey = "edit:" + x.Key(key)
			}
			_, _ = x.Cache.get(ctx, cacheKey, func() ([]byte, error) { return data, nil })
		}
		return rev, err
	}
	return x.Commit(token, hash)
}

func closeTemp(f *os.File) {
	_ = f.Close()
	_ = os.Remove(f.Name())
}
