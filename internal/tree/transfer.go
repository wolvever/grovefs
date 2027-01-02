package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"path"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/codec"
	"github.com/wolvever/packfs/internal/store"
	"golang.org/x/sync/errgroup"
)

type session struct {
	Kind          string               `json:"kind"`
	ProviderCRC32 bool                 `json:"providerCRC32,omitempty"`
	Prefixes      map[int]*prefixState `json:"prefixes,omitempty"`
	api.Upload
	Expires   time.Time
	Copied    map[int]string `json:"copied,omitempty"`
	Multipart map[int]string `json:"multipart,omitempty"`
}

func validDigest(d string) bool {
	return len(d) == sha256.Size*2 && strings.Trim(d, "0123456789abcdef") == ""
}
func partKey(id string, i int) string { return "uploads/" + id + "/" + strconv.Itoa(i) }

// Upload plans use one object key. Publication must match the plan kind.
func ticketKey(id string) string { return "uploads/" + id + "/plan" }
func (t *Tree) StartUpload(ctx context.Context, u api.Upload, mode string) (api.Ticket, error) {
	switch mode {
	case "sync":
		return t.Begin(ctx, u)
	case "":
		return t.stageUpload(ctx, u)
	default:
		return api.Ticket{}, Bad
	}
}
func (t *Tree) Begin(ctx context.Context, req api.Upload) (api.Ticket, error) {
	return t.begin(ctx, req, "sync")
}
func (t *Tree) begin(ctx context.Context, req api.Upload, kind string) (api.Ticket, error) {
	ticket := api.Ticket{ID: ID(), Expires: time.Now().UTC().Add(Lifetime)}
	if err := validateEdits(req); err != nil {
		return ticket, err
	}
	if req.FileCount > api.MaxFiles {
		return ticket, api.TooManyFiles
	}
	if len(req.Chunked) > api.MaxFiles {
		return ticket, api.TooManyFiles
	}
	if len(req.Dirs) > api.MaxDirectories+1 {
		return ticket, api.TooManyDirs
	}
	if len(req.Parts) > api.MaxParts {
		return ticket, api.TooLarge
	}
	if req.FileCount < 0 || !api.Valid(req.Path) || len(req.Token) > 128 {
		return ticket, Bad
	}
	for _, p := range req.Parts {
		if p.Size > api.PackLimit {
			return ticket, api.TooLarge
		}
		if p.Size < 1 || !validDigest(p.Digest) {
			return ticket, Bad
		}
		switch p.Kind {
		case "blob":
			if p.File != nil && p.File.Size > api.MaxFileSize {
				return ticket, api.TooLarge
			}
			if p.File == nil || p.File.Verification != "" || p.File.Symlink != "" || !api.Valid(p.File.Path) || !api.Under(p.File.Path, req.Path) || p.File.Directory || p.File.Size < 1 {
				return ticket, Bad
			}
		case "zip":
			if p.File != nil {
				return ticket, Bad
			}
		case "chunkpack":
			if p.File != nil || p.Size > api.MaxBlockPack {
				return ticket, Bad
			}
		default:
			return ticket, Bad
		}
	}
	seenChunked := make(map[string]bool, len(req.Chunked))
	for _, cf := range req.Chunked {
		if cf.File.Verification != "" || cf.File.Symlink != "" || cf.File.Directory || !api.Valid(cf.File.Path) || !api.Under(cf.File.Path, req.Path) || cf.File.Size < 1 || cf.File.Size > api.MaxChunkFile || !validDigest(cf.File.Digest) || seenChunked[cf.File.Path] || len(cf.Blocks) == 0 {
			return ticket, Bad
		}
		if err := validateHeaders(cf.Headers, cf.HeaderHash, cf.File.Size); err != nil {
			return ticket, err
		}
		seenChunked[cf.File.Path] = true
		var total int64
		for _, cb := range cf.Blocks {
			if cb.Size < 1 || cb.Size > api.MaxChunk || !validDigest(cb.Hash) {
				return ticket, Bad
			}
			if cb.PackPart != -1 {
				if cb.PackPart < 0 || cb.PackPart >= len(req.Parts) || req.Parts[cb.PackPart].Kind != "chunkpack" {
					return ticket, Bad
				}
				if cb.Length < 1 || cb.Length > cb.Size || cb.Offset < 0 || cb.Offset > api.MaxBlockPack-cb.Length {
					return ticket, Bad
				}
				if cb.Codec != "" && (cb.Codec != "zstd" || cb.Length >= cb.Size) {
					return ticket, Bad
				}
			}
			total += int64(cb.Size)
		}
		if total != cf.File.Size {
			return ticket, Bad
		}
	}
	if err := t.prepareUploadRoot(ctx, req.Base); err != nil {
		return ticket, err
	}
	sess := session{Upload: req, Expires: ticket.Expires, Kind: kind}
	if e := sess.targets(ctx, t, &ticket); e != nil {
		sess.abort(ctx, t, ticket.ID)
		return api.Ticket{}, e
	}
	key := t.Key(ticketKey(ticket.ID))
	data := checkedRecord(key, JSON(sess))
	if e := store.Save(ctx, t.DB, key, data, ""); e != nil {
		sess.abort(ctx, t, ticket.ID)
		return api.Ticket{}, e
	}
	// Plans are create-only and have an absolute expiry. Keep the serialized
	// plan so concurrent commits can attach receipts to their own copies.
	if t.Cache != nil && len(data) <= t.Cache.limit/2 {
		_, _ = t.Cache.get(ctx, "plan:"+key, func() ([]byte, error) { return data, nil })
	}
	return ticket, nil
}

// A plan or a part can survive the loss of all other metadata. Establish
// the empty head before issuing the first ticket. Finish always checks
// the authoritative head again, even for retries with a cached plan.
func (t *Tree) prepareUploadRoot(ctx context.Context, base string) error {
	if base != "0" {
		// A known view lets an edit stage data without another GET. It
		// never grants permission to publish or to recreate a head.
		if revisionID(base) {
			if view, _ := memo[View](t.Cache, ctx, "view:"+t.Key("views/"+base), nil); view.ID != "" {
				return nil
			}
		}
		x, err := t.readHead(ctx)
		if err != nil {
			return err
		}
		if x.tag != "" {
			return nil
		}
		if revisionID(base) {
			return Conflict
		}
	} else {
		// Move the initial LIST from Finish to Begin. No tag is needed here.
		x := Tx{Tree: t, ctx: ctx}
		if err := x.checkNewRoot(t.scanRoot(ctx)); err != nil {
			if errors.Is(err, Conflict) {
				return nil // A racing writer already created the head.
			}
			return err
		}
	}
	err := store.Save(ctx, t.DB, t.Key("head"), storedHead(Head{Epoch: ID(), SnapshotPolicy: t.snapshotPolicy()}), "")
	if errors.Is(err, Conflict) {
		return nil
	}
	return err
}

func (t *Tree) ticket(ctx context.Context, id string) (session, error) {
	var v session
	if _, e := hex.DecodeString(id); e != nil || len(id) != 32 {
		return v, Bad
	}
	key := t.Key(ticketKey(id))
	b, e := t.Cache.get(ctx, "plan:"+key, func() ([]byte, error) {
		data, _, err := store.Read(ctx, t.DB, key)
		if err == nil && !validRecord(key, data) {
			return nil, errMetadata
		}
		return data, err
	})
	if e != nil {
		return v, e
	}
	if e = json.Unmarshal(b, &v); e != nil {
		return v, e
	}
	if (v.Kind != "stage" && v.Kind != "sync") || !time.Now().Before(v.Expires) {
		return v, Bad
	}
	// Older plans lack a checksum. Check the fields used to dereference
	// file metadata and attach copied part receipts before any writes.
	for _, part := range v.Parts {
		switch part.Kind {
		case "blob":
			if part.File == nil {
				return v, errMetadata
			}
		case "zip", "chunkpack":
			if part.File != nil {
				return v, errMetadata
			}
		default:
			return v, errMetadata
		}
	}
	for i := range v.Copied {
		if i < 0 || i >= len(v.Parts) || v.Parts[i].Kind != "blob" {
			return v, errMetadata
		}
	}
	return v, nil
}
func (t *Tree) Put(ctx context.Context, id string, i int, r io.Reader) error {
	v, e := t.ticket(ctx, id)
	if e != nil {
		return e
	}
	if len(v.Multipart) > 0 || i < 0 || i >= len(v.Parts) {
		return Bad
	}
	part := v.Parts[i]
	if disk, ok := t.DB.(store.Disk); ok {
		if part.Size < 1 || part.Size > api.PackLimit {
			return Bad
		}
		body := &diskPartReader{ctx, r, sha256.New(), part.Size, part.Digest}
		return disk.Put(ctx, t.Key(partKey(id, i)), body, part.Size, "")
	}
	b, e := verifiedPart(r, part)
	if e != nil {
		return e
	}
	return store.Save(ctx, t.DB, t.Key(partKey(id, i)), b, "")
}

// Disk.Put reads one byte beyond the declared length and publishes its
// temporary file only after a clean EOF. Other stores may stop at Size.
type diskPartReader struct {
	ctx    context.Context
	body   io.Reader
	sum    hash.Hash
	left   int64
	digest string
}

func (r *diskPartReader) Read(dst []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.body.Read(dst)
	r.left -= int64(n)
	if r.left < 0 || err == io.ErrUnexpectedEOF {
		return 0, Bad
	}
	r.sum.Write(dst[:n])
	if err == io.EOF && (r.left != 0 || hex.EncodeToString(r.sum.Sum(nil)) != r.digest) {
		return 0, Bad
	}
	return n, err
}

// Both proxy uploads and direct object reads must match the ticket.
// Read one extra byte to detect oversize without growing a second buffer.
func verifiedPart(r io.Reader, p api.Part) ([]byte, error) {
	if p.Size < 1 || p.Size > api.PackLimit {
		return nil, Bad
	}
	b := make([]byte, p.Size+1)
	// ReadFull converts a clean EOF after Size bytes to UnexpectedEOF.
	// Keep the distinction when the provider reports a truncated stream.
	n := 0
	for n < len(b) {
		k, err := r.Read(b[n:])
		n += k
		if err == io.EOF {
			break
		}
		if err == io.ErrUnexpectedEOF {
			return nil, Bad
		}
		if err != nil {
			return nil, err
		}
	}
	if int64(n) != p.Size || api.Hash(b[:n]) != p.Digest {
		return nil, Bad
	}
	return b[:n], nil
}

func (x *Tx) unpack(b []byte, key, dir string, single bool, seen map[string]bool) error {
	return x.unpackChecked(b, key, dir, single, seen, nil)
}
func (x *Tx) unpackChecked(b []byte, key, dir string, single bool, seen map[string]bool, guard *pathGuard) error {
	z, e := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if e != nil {
		return Bad
	}
	codec.RegisterFastFlate(z)
	if len(z.File) > api.MaxEntries {
		return api.TooLarge
	}
	if len(z.File)+len(seen) > api.MaxFiles {
		return api.TooManyFiles
	}
	var total uint64
	rows := make([]Entry, len(z.File))
	for i, f := range z.File {
		name := path.Join(dir, f.Name)
		if single {
			if len(z.File) != 1 || f.Name != path.Base(dir) {
				return Bad
			}
			name = dir
		}
		if !api.Valid("/"+f.Name) || !api.Valid(name) || !f.Mode().IsRegular() || seen[name] || f.UncompressedSize64 > api.SmallFile || f.Method != zip.Deflate && f.Method != zip.Store {
			return Bad
		}
		if e := guard.check(name); e != nil {
			return e
		}
		total += f.UncompressedSize64
		if total > api.PackLimit {
			return Bad
		}
		off, e := f.DataOffset()
		if e != nil || off < 0 || f.CompressedSize64 > uint64(len(b)) || off+int64(f.CompressedSize64) > int64(len(b)) {
			return Bad
		}
		seen[name] = true
		rows[i] = Entry{
			File: api.File{Path: name, Size: int64(f.UncompressedSize64), Executable: f.Mode()&0111 != 0},
			CRC:  f.CRC32,
			Data: []Segment{{Key: key, Offset: off, Length: int64(f.CompressedSize64), Method: f.Method, PackBytes: int64(len(b))}},
		}

	}
	// Readers share immutable pack bytes. Each worker owns its hash and a
	// disjoint set of rows. Only the caller can modify the transaction.
	workers := min(12, max(8, runtime.GOMAXPROCS(0)), (len(rows)+31)/32)
	var next atomic.Uint32
	jobs, ctx := errgroup.WithContext(x.ctx)
	for range workers {
		jobs.Go(func() error {
			scratch := make([]byte, 32<<10)
			h := sha256.New()
			for i := int(next.Add(1) - 1); i < len(rows); i = int(next.Add(1) - 1) {
				if err := ctx.Err(); err != nil {
					return err
				}
				r, err := z.File[i].Open()
				if err != nil {
					return Bad
				}
				h.Reset()
				n, err := io.CopyBuffer(h, io.LimitReader(r, rows[i].Size+1), scratch)
				r.Close()
				if err != nil || n != rows[i].Size {
					return Bad
				}
				rows[i].Digest = hex.EncodeToString(h.Sum(nil))
			}
			return nil
		})
	}
	if err := jobs.Wait(); err != nil {
		return err
	}
	for _, row := range rows {
		if err := x.Set(row); err != nil {
			return err
		}
	}
	return nil
}
func (t *Tree) Finish(ctx context.Context, id string) (api.Revision, error) {
	return t.FinishWith(ctx, id, api.Completion{})
}

func (t *Tree) readPack(ctx context.Context, key string, p api.Part) ([]byte, error) {
	r, _, err := t.DB.Get(ctx, t.Key(key), 0, -1)
	if err != nil {
		return nil, err
	}
	data, err := verifiedPart(r, p)
	return data, finishRead(r, err)
}

func (t *Tree) FinishWith(ctx context.Context, id string, receipts api.Completion) (result api.Revision, err error) {
	var none api.Revision
	s, e := t.ticket(ctx, id)
	if e != nil {
		return none, e
	}
	if s.Kind != "sync" {
		return none, Missing
	}
	// Only speculate on a single bounded ZIP for a new root. Never let a
	// failed read hide a replay receipt, conflict or missing-head error.
	var firstPack []byte
	var packErr error
	var loaded chan struct{}
	if _, direct := t.DB.(store.Direct); direct && s.Base == "0" && len(s.Parts) == 1 &&
		s.Parts[0].Kind == "zip" && s.Parts[0].Size <= api.SmallFile {
		part := s.Parts[0]
		readCtx, cancel := context.WithCancel(ctx)
		loaded = make(chan struct{})
		go func() {
			defer close(loaded)
			firstPack, packErr = t.readPack(readCtx, partKey(id, 0), part)
		}()
		defer func() { cancel(); <-loaded }()
	}
	expected := s.Base
	if s.Paths {
		expected = ""
	}
	hint := expected
	if hint == "0" {
		hint = "" // Begin already reserved this root. Avoid a second LIST.
	}
	x, e := t.open(ctx, "", hint)
	if e != nil {
		return none, e
	}
	if x.tag == "" {
		return none, errMissingHead // A cached ticket cannot initialize a root.
	}
	if s.Token == "" {
		s.Token = id
	}
	hash := api.Hash(JSON(s.Upload))
	if r, e := x.Check(expected, s.Token, hash); e != nil {
		if errors.Is(e, Conflict) {
			// This immutable ticket cannot publish against a different base.
			s.abort(ctx, t, id)
		}
		return none, e
	} else if r != nil {
		return *r, nil
	}
	if len(s.Multipart) != 0 {
		defer func() {
			var collision *PathConflict
			if errors.As(err, &collision) {
				s.abort(ctx, t, id)
			}
		}()
	}
	guard, e := x.newGuard(s.Upload)
	if e != nil {
		if errors.Is(e, Missing) {
			s.abort(ctx, t, id)
		}
		return none, e
	}
	// Resolve base copies before removal, so moves never need a second upload.
	source := x
	if guard != nil {
		source = guard.base
	}
	copies, e := source.baseCopies(s.Copies)
	if e != nil {
		if errors.Is(e, Conflict) || errors.Is(e, Missing) {
			s.abort(ctx, t, id)
		}
		return none, e
	}
	for i := range receipts.CRC32 {
		if !s.ProviderCRC32 || s.Multipart[i] == "" {
			return none, Bad
		}
	}
	for i, tag := range receipts.ETags {
		if i < 0 || i >= len(s.Parts) || len(tag) == 0 || len(tag) > 256 || strings.ContainsAny(tag, "\r\n") || s.Copied[i] != "" {
			return none, Bad
		}
		s.Parts[i].ETag = tag
	}
	for i, tag := range s.Copied {
		s.Parts[i].ETag = tag
	}
	// Keep the original view for range reuse even when this upload replaces
	// its directory. Never use a client-provided storage key.
	var base *Tx
	var staged []int
	var shared map[string]block
	_, isDisk := t.DB.(store.Disk)
	if isDisk || t.ChunkCloud || len(s.Chunked) > 0 {
		if t.ReuseChunks {
			shared = make(map[string]block)
		}
		if len(s.Chunked) > 0 {
			if s.Base != "" && s.Base != "0" {
				base, e = x.At(s.Base)
				if e != nil {
					return none, e
				}
			} else {
				base = &Tx{Tree: x.Tree, ctx: x.ctx, View: View{Revision: api.Revision{ID: "0"}}}
			}
		} else {
			for _, part := range s.Parts {
				if part.Kind == "blob" && useBlocks(part.File.Size) {
					base, e = x.At("")
					if e != nil {
						return none, e
					}
					break
				}
			}
		}
	}
	if s.Overwrite {
		if e = x.Remove(s.Path, true, s.Path == "/"); e != nil && !errors.Is(e, Missing) {
			return none, e
		}
	}
	for _, p := range s.Remove {
		if !api.Valid(p) || !api.Under(p, s.Path) || p == s.Path {
			return none, Bad
		}
		if e = guard.check(p); e != nil {
			return none, e
		}
		if s.Paths || s.RemoveFilesOnly {
			v, err := x.Lookup(p)
			if s.Paths && errors.Is(err, Missing) {
				continue
			}
			if err != nil {
				return none, err
			}
			if v.Directory {
				return none, Bad
			}
			if e = x.Erase(p); e != nil {
				return none, e
			}
			continue
		}
		if e = x.Remove(p, true, false); e != nil && !errors.Is(e, Missing) {
			return none, e
		}
	}
	for _, p := range s.Dirs {
		if !api.Valid(p) || !api.Under(p, s.Path) {
			return none, Bad
		}
		if p != "/" {
			if e = x.Set(Entry{File: api.File{Path: p, Directory: true}}); e != nil {
				return none, e
			}
		}
	}
	seen := map[string]bool{}
	verifiedChunkPacks := map[int]bool{}
	var cachedPackIdx = -1
	var cachedPackBytes []byte
	loadChunkPack := func(idx int) ([]byte, error) {
		if idx < 0 || idx >= len(s.Parts) || s.Parts[idx].Kind != "chunkpack" {
			return nil, Bad
		}
		if idx == cachedPackIdx {
			return cachedPackBytes, nil
		}
		r, _, err := t.DB.Get(ctx, t.Key(partKey(id, idx)), 0, -1)
		if err != nil {
			return nil, err
		}
		b, err := verifiedPart(r, s.Parts[idx])
		if err = finishRead(r, err); err != nil {
			return nil, err
		}
		verifiedChunkPacks[idx] = true
		cachedPackIdx = idx
		cachedPackBytes = b
		return b, nil
	}
	for i := 0; i < len(s.Parts); {
		part := s.Parts[i]
		if part.Kind == "chunkpack" {
			i++
			continue
		}
		if part.Kind == "zip" {
			key := partKey(id, i)
			var b []byte
			if loaded != nil {
				<-loaded
				b, e = firstPack, packErr
			} else {
				b, e = t.readPack(ctx, key, part)
			}
			if e != nil {
				return none, e
			}
			if e = x.unpackChecked(b, key, s.Path, s.Single, seen, guard); e != nil {
				return none, e
			}
			i++
			continue
		}
		v := Entry{File: *part.File}
		if seen[v.Path] {
			return none, Bad
		}
		if len(seen) >= api.MaxFiles {
			return none, api.TooManyFiles
		}
		if e = guard.check(v.Path); e != nil {
			return none, e
		}
		seen[v.Path] = true
		end := fileEnd(s.Parts, i)
		var checksum *uint32
		if sum, ok := receipts.CRC32[i]; ok && t.TrustClientSHA256 {
			checksum = &sum
		}
		if (isDisk || t.ChunkCloud) && base != nil && useBlocks(v.Size) && (isDisk || len(s.Multipart) == 0 || s.Multipart[i] == "") {
			e = x.chunkBlob(base, id, i, s.Parts[i:end], &v, shared, isDisk)
			if e == nil && blocked(v.Data[0].Key) {
				for n := i; n < end; n++ {
					staged = append(staged, n)
				}
			}
		} else {
			e = t.blob(ctx, id, i, s.Multipart[i], s.Parts[i:end], &v, checksum, s.Prefixes[i])
		}
		if errors.Is(e, Missing) || errors.Is(e, Conflict) {
			// A concurrent Finish can reclaim a part or win the create-only
			// write of the joined blob after our initial receipt check.
			return x.resolveRetry(s.Token, hash, e)
		}
		if e != nil {
			return none, e
		}
		i = end
		if e = x.Set(v); e != nil {
			return none, e
		}
	}
	for _, cf := range s.Chunked {
		if seen[cf.File.Path] {
			return none, Bad
		}
		if len(seen) >= api.MaxFiles {
			return none, api.TooManyFiles
		}
		if e = guard.check(cf.File.Path); e != nil {
			return none, e
		}
		seen[cf.File.Path] = true
		v := Entry{File: cf.File}
		if e = x.verifyAndSaveChunked(base, id, cf, s.Parts, loadChunkPack, &v, shared); e != nil {
			return none, e
		}
		if e = x.Set(v); e != nil {
			return none, e
		}
	}
	// Ensure any declared chunkpack part not referenced by blocks was still uploaded validly.
	for i, part := range s.Parts {
		if part.Kind == "chunkpack" && !verifiedChunkPacks[i] {
			if _, e := loadChunkPack(i); e != nil {
				return none, e
			}
		}
	}
	cachedPackBytes = nil
	for _, lnk := range s.Symlinks {
		if seen[lnk.Path] {
			return none, Bad
		}
		if len(seen) >= api.MaxFiles {
			return none, api.TooManyFiles
		}
		if e = guard.check(lnk.Path); e != nil {
			return none, e
		}
		seen[lnk.Path] = true
		v := Entry{File: api.File{Path: lnk.Path, Symlink: lnk.Target, Digest: api.Hash([]byte(lnk.Target))}}
		if e = x.Set(v); e != nil {
			return none, e
		}
	}
	if e = x.applyCopies(s.Copies, copies, seen, guard); e != nil {
		return none, e
	}
	if s.FileCount != 0 && s.FileCount != len(seen) {
		return none, Bad
	}
	// All parts of one ticket share a directory. A separate uploader
	// may have linked them just before a failed directory sync.
	if len(s.Parts) != 0 {
		if err := store.SyncPublished(t.DB, t.Key(ticketKey(id))); err != nil {
			return none, err
		}
	}
	x.expires = s.Expires
	rev, err := x.commit(s.Token, hash, nil)
	if err != nil {
		// A winning retry on another node may use the staged part directly.
		return x.resolveCommitError(s.Token, hash, err)
	}
	// Retaining a real base also retains any newer receipt. A strict
	// empty base can only publish once. Otherwise a retry can publish
	// the raw part after a receipt expires, so leave it for collection.
	if revisionID(s.Base) || s.Base == "0" && !s.Paths {
		for _, i := range staged {
			_ = t.DB.Delete(ctx, t.Key(partKey(id, i)))
		}
	}
	return rev, nil
}
