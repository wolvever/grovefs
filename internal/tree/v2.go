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

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

const uploadV2 = 2

func (t *Tree) BeginV2(ctx context.Context, req packfs.Upload) (packfs.Ticket, error) {
	// The ticket grants only a transfer. Edit policy comes from the atomic
	// publication, which may use several independent tickets.
	if req.Operation != (packfs.Operation{Path: req.Path}) || req.RemoveFilesOnly || req.Paths || req.Reuse || req.Single ||
		req.FileCount != 0 || len(req.Dirs)+len(req.Remove)+len(req.Copies)+len(req.Chunked)+len(req.Symlinks) != 0 ||
		len(req.Parts) == 0 {
		return packfs.Ticket{}, Bad
	}
	first := req.Parts[0]
	switch first.Kind {
	case "zip":
		if first.File != nil || len(req.Parts) != 1 {
			return packfs.Ticket{}, Bad
		}
	case "blob":
		if first.File == nil || req.Path == "/" || first.File.Path != req.Path {
			return packfs.Ticket{}, Bad
		}
		for _, part := range req.Parts {
			if part.Kind != "blob" || part.File == nil || *part.File != *first.File {
				return packfs.Ticket{}, Bad
			}
		}
	default:
		return packfs.Ticket{}, Bad
	}
	return t.begin(ctx, req, uploadV2)
}

func (t *Tree) ResumeV2(ctx context.Context, id string, req packfs.Upload) (packfs.Ticket, error) {
	return t.resume(ctx, id, req, uploadV2)
}

func (t *Tree) PutV2(ctx context.Context, id string, i int, r io.Reader) error {
	return t.put(ctx, id, i, r, uploadV2)
}

func validV2Base(base string) bool {
	return base == "" || base == "0" || revisionID(base)
}

func (t *Tree) PublishV2(ctx context.Context, base, token string, req packfs.RevisionRequest) (packfs.Revision, error) {
	if !validV2Base(base) || len(token) > 128 || len(req.Operations) == 0 {
		return packfs.Revision{}, Bad
	}
	if len(req.Operations) > packfs.MaxEntries {
		return packfs.Revision{}, packfs.TooLarge
	}
	used := make(map[string]bool)
	for _, op := range req.Operations {
		if !validRevisionOperation(op) || op.UploadID != "" && used[op.UploadID] {
			return packfs.Revision{}, Bad
		}
		if op.UploadID != "" {
			used[op.UploadID] = true
		}
	}

	hash := packfs.Hash(append([]byte("v2/revisions\x00"+base+"\x00"), JSON(req)...))
	x, err := t.Open(ctx, "")
	if err != nil {
		return packfs.Revision{}, err
	}
	if rev, err := x.Check(base, token, hash); err != nil || rev != nil {
		if rev != nil {
			return *rev, nil
		}
		return packfs.Revision{}, err
	}

	var expires time.Time
	for _, op := range req.Operations {
		if err := ctx.Err(); err != nil {
			return packfs.Revision{}, err
		}
		switch op.Op {
		case "mkdir", "create":
			err = x.createEntry(op.Path, op.Op == "mkdir")
		case "delete":
			err = x.Remove(op.Path, op.Recursive, op.ContentsOnly)
		case "copy", "move":
			err = x.copy(packfs.Operation{
				Path: op.From.Path, To: op.Path, Revision: op.From.Revision, Overwrite: op.Overwrite,
			}, op.Op == "move", true)
		case "write", "import":
			var limit time.Time
			limit, err = x.consumeV2(op)
			if expires.IsZero() || limit.Before(expires) {
				expires = limit
			}
		}
		if err != nil {
			return packfs.Revision{}, err
		}
	}
	if !expires.IsZero() && !time.Now().Before(expires) {
		return packfs.Revision{}, Bad
	}
	return x.Commit(token, hash)
}

func validRevisionOperation(op packfs.RevisionOperation) bool {
	if !packfs.Valid(op.Path) {
		return false
	}
	if op.Op == "copy" || op.Op == "move" {
		if op.From == nil || !packfs.Valid(op.From.Path) ||
			op.From.Revision != "" && (op.Op == "move" || !revisionID(op.From.Revision) && !isArchive(op.From.Revision)) {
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
		op.Completion = packfs.Completion{}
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
	file := packfs.File{Path: p, Directory: directory}
	if !directory {
		file.Digest = packfs.Hash(nil)
	}
	return x.Set(Entry{File: file})
}

func (x *Tx) directoryV2(p string, replace bool) error {
	dir, err := x.Lookup(p)
	if errors.Is(err, Missing) {
		return x.Set(Entry{File: packfs.File{Path: p, Directory: true}})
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

func (x *Tx) consumeV2(op packfs.RevisionOperation) (time.Time, error) {
	id := op.UploadID
	s, err := x.ticket(x.ctx, id, uploadV2)
	if err != nil {
		return time.Time{}, err
	}
	if s.Version != uploadV2 || s.Path != op.Path || len(s.Parts) == 0 {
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
		return s.Expires, x.readZipV2(partKey(id, 0), part, op.Path, op.Mode == "replace")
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

func (t *Tree) WriteV2(ctx context.Context, name, base, token string, archive bool, body io.Reader) (packfs.Revision, error) {
	if !packfs.Valid(name) || name == "/" && !archive || !validV2Base(base) || len(token) > 128 {
		return packfs.Revision{}, Bad
	}
	// Small edits need a seekable reader for verification and publication.
	// Spill larger requests to disk without trusting Content-Length.
	const inMemory = 64 << 10
	data, err := io.ReadAll(io.LimitReader(body, inMemory+1))
	if err != nil {
		return packfs.Revision{}, err
	}
	var f interface {
		io.ReaderAt
		io.ReadSeeker
	}
	var sum string
	var crc uint32
	n := int64(len(data))
	if n <= inMemory {
		f = bytes.NewReader(data)
		sum = packfs.Hash(data)
		crc = crc32.ChecksumIEEE(data)
	} else {
		tmp, err := os.CreateTemp(store.TempDir(t.DB), "packfs-write-*")
		if err != nil {
			return packfs.Revision{}, err
		}
		defer closeTemp(tmp)
		f = tmp
		digest, checksum := sha256.New(), crc32.NewIEEE()
		n, err = io.Copy(io.MultiWriter(tmp, digest, checksum), io.LimitReader(io.MultiReader(bytes.NewReader(data), body), packfs.PackLimit+1))
		if err != nil {
			return packfs.Revision{}, err
		}
		if n > packfs.PackLimit {
			return packfs.Revision{}, packfs.TooLarge
		}
		sum = hex.EncodeToString(digest.Sum(nil))
		crc = checksum.Sum32()
	}
	format := "file"
	if archive {
		format = "zip"
	}
	hash := packfs.Hash([]byte("v2/content\x00" + format + "\x00" + name + "\x00" + base + "\x00" + sum))
	x, err := t.Open(ctx, "")
	if err != nil {
		return packfs.Revision{}, err
	}
	if rev, err := x.Check(base, token, hash); err != nil || rev != nil {
		if rev != nil {
			return *rev, nil
		}
		return packfs.Revision{}, err
	}

	key := partKey(ID(), 0)
	if archive {
		err = x.unpackV2(f, n, key, name, true)
	} else {
		v := Entry{File: packfs.File{Path: name, Size: n, Digest: sum}, CRC: crc}
		// Set would keep the prior segments for identical verified bytes.
		// Publish the receipt without uploading an unreachable duplicate.
		old, e := x.Lookup(name)
		if e == nil && old.File == v.File {
			return x.Commit(token, hash)
		}
		if e != nil && !errors.Is(e, Missing) {
			return packfs.Revision{}, e
		}
		if n != 0 {
			v.Data = []Segment{{Key: key, Length: n}}
		}
		err = x.Set(v)
	}
	if err != nil {
		return packfs.Revision{}, err
	}
	if n != 0 {
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return packfs.Revision{}, err
		}
		return x.commitWith(token, hash, func(ctx context.Context) error {
			return mapStoreErr(t.DB.Put(ctx, t.Key(key), f, n, ""))
		})
	}
	return x.Commit(token, hash)
}

func closeTemp(f *os.File) {
	_ = f.Close()
	_ = os.Remove(f.Name())
}
