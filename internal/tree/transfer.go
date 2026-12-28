package tree

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"path"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/wolvever/packfs/internal/store"
	g "github.com/wolvever/packfs/sdk"
	"golang.org/x/sync/errgroup"
)

type session struct {
	ProviderCRC32 bool                 `json:"providerCRC32,omitempty"`
	Prefixes      map[int]*prefixState `json:"prefixes,omitempty"`
	g.Upload
	Expires   time.Time
	Copied    map[int]string `json:"copied,omitempty"`
	Multipart map[int]string `json:"multipart,omitempty"`
}

func validDigest(d string) bool {
	if len(d) != 64 || strings.ToLower(d) != d {
		return false
	}
	_, err := hex.DecodeString(d)
	return err == nil
}
func partKey(id string, i int) string { return "uploads/" + id + "/" + strconv.Itoa(i) }
func (t *Tree) Begin(ctx context.Context, req g.Upload) (g.Ticket, error) {
	ticket := g.Ticket{ID: ID(), Expires: time.Now().UTC().Add(Lifetime)}
	if err := validateEdits(req); err != nil {
		return ticket, err
	}
	if req.FileCount > g.MaxFiles {
		return ticket, g.TooManyFiles
	}
	if len(req.Dirs) > g.MaxDirectories+1 {
		return ticket, g.TooManyDirs
	}
	if len(req.Parts) > g.MaxParts {
		return ticket, g.TooLarge
	}
	if req.FileCount < 0 || !g.Valid(req.Path) || len(req.Token) > 128 {
		return ticket, Bad
	}
	for _, p := range req.Parts {
		if p.Size > g.PackLimit {
			return ticket, g.TooLarge
		}
		if p.Size < 1 || !validDigest(p.Digest) {
			return ticket, Bad
		}
		switch p.Kind {
		case "blob":
			if p.File != nil && p.File.Size > g.MaxFileSize {
				return ticket, g.TooLarge
			}
			if p.File == nil || p.File.Verification != "" || !g.Valid(p.File.Path) || !g.Under(p.File.Path, req.Path) || p.File.Directory || p.File.Size < 1 {
				return ticket, Bad
			}
		case "zip":
			if p.File != nil {
				return ticket, Bad
			}
		default:
			return ticket, Bad
		}
	}
	sess := session{Upload: req, Expires: ticket.Expires}
	if e := sess.targets(ctx, t, &ticket); e != nil {
		sess.abort(ctx, t, ticket.ID)
		return g.Ticket{}, e
	}
	if e := store.Save(ctx, t.DB, t.Key("uploads/"+ticket.ID+"/ticket"), JSON(sess), ""); e != nil {
		sess.abort(ctx, t, ticket.ID)
		return g.Ticket{}, e
	}
	return ticket, nil
}
func (t *Tree) ticket(ctx context.Context, id string) (session, error) {
	var v session
	if _, e := hex.DecodeString(id); e != nil || len(id) != 32 {
		return v, Bad
	}
	b, _, e := store.Read(ctx, t.DB, t.Key("uploads/"+id+"/ticket"))
	if e != nil {
		return v, e
	}
	if e = json.Unmarshal(b, &v); e != nil {
		return v, e
	}
	if !time.Now().Before(v.Expires) {
		return v, Bad
	}
	return v, nil
}
func (t *Tree) Put(ctx context.Context, id string, i int, r io.Reader) error {
	v, e := t.ticket(ctx, id)
	if e != nil {
		return e
	}
	// Native multipart tickets use provider URLs exclusively.
	if len(v.Multipart) > 0 || i < 0 || i >= len(v.Parts) {
		return Bad
	}
	part := v.Parts[i]
	if disk, ok := t.DB.(store.Disk); ok {
		if part.Size < 1 || part.Size > g.PackLimit {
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
func verifiedPart(r io.Reader, p g.Part) ([]byte, error) {
	if p.Size < 1 || p.Size > g.PackLimit {
		return nil, Bad
	}
	b := make([]byte, p.Size+1)
	n, e := io.ReadFull(r, b)
	if e != nil && e != io.EOF && e != io.ErrUnexpectedEOF {
		return nil, e
	}
	if int64(n) != p.Size || g.Hash(b[:n]) != p.Digest {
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
	if len(z.File) > g.MaxEntries {
		return g.TooLarge
	}
	if len(z.File)+len(seen) > g.MaxFiles {
		return g.TooManyFiles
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
		if !g.Valid("/"+f.Name) || !g.Valid(name) || !f.Mode().IsRegular() || seen[name] || f.UncompressedSize64 > g.SmallFile || f.Method != zip.Deflate && f.Method != zip.Store {
			return Bad
		}
		if e := guard.check(name); e != nil {
			return e
		}
		total += f.UncompressedSize64
		if total > g.PackLimit {
			return Bad
		}
		off, e := f.DataOffset()
		if e != nil || off < 0 || f.CompressedSize64 > uint64(len(b)) || off+int64(f.CompressedSize64) > int64(len(b)) {
			return Bad
		}
		seen[name] = true
		rows[i] = Entry{
			File: g.File{Path: name, Size: int64(f.UncompressedSize64), Executable: f.Mode()&0111 != 0},
			CRC:  f.CRC32,
			Data: []Segment{{Key: key, Offset: off, Length: int64(f.CompressedSize64), Method: f.Method, PackBytes: int64(len(b))}},
		}
		if canonical(b, rows[i], f.Name) {
			rows[i].Data[0].RawName = f.Name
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
func (t *Tree) Finish(ctx context.Context, id string) (g.Revision, error) {
	return t.FinishWith(ctx, id, g.Completion{})
}
func (t *Tree) FinishWith(ctx context.Context, id string, receipts g.Completion) (result g.Revision, err error) {
	var none g.Revision
	s, e := t.ticket(ctx, id)
	if e != nil {
		return none, e
	}
	x, e := t.Open(ctx, "")
	if e != nil {
		return none, e
	}
	if s.Token == "" {
		s.Token = id
	}
	hash := g.Hash(JSON(s.Upload))
	expected := s.Base
	if s.Paths {
		expected = ""
	}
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
	if _, disk := t.DB.(store.Disk); disk {
		if t.ReuseChunks {
			shared = make(map[string]block)
		}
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
	if s.Overwrite {
		if e = x.Remove(s.Path, true, s.Path == "/"); e != nil && !errors.Is(e, Missing) {
			return none, e
		}
	}
	for _, p := range s.Remove {
		if !g.Valid(p) || !g.Under(p, s.Path) || p == s.Path {
			return none, Bad
		}
		if e = guard.check(p); e != nil {
			return none, e
		}
		if s.Paths {
			v, err := x.Lookup(p)
			if errors.Is(err, Missing) {
				continue
			}
			if err != nil {
				return none, err
			}
			if v.Directory {
				return none, Bad
			}
		}
		if e = x.Remove(p, !s.Paths, false); e != nil && !errors.Is(e, Missing) {
			return none, e
		}
	}
	for _, p := range s.Dirs {
		if !g.Valid(p) || !g.Under(p, s.Path) {
			return none, Bad
		}
		if p != "/" {
			if e = x.Set(Entry{File: g.File{Path: p, Directory: true}}); e != nil {
				return none, e
			}
		}
	}
	seen := map[string]bool{}
	for i := 0; i < len(s.Parts); {
		part := s.Parts[i]
		if part.Kind == "zip" {
			key := partKey(id, i)
			r, _, e := t.DB.Get(ctx, t.Key(key), 0, -1)
			if e != nil {
				return none, e
			}
			b, e := verifiedPart(r, part)
			r.Close()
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
		if len(seen) >= g.MaxFiles {
			return none, g.TooManyFiles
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
		if base != nil && useBlocks(v.Size) {
			e = x.diskBlob(base, id, i, s.Parts[i:end], &v, shared)
			if e == nil && blocked(v.Data[0].Key) {
				for n := i; n < end; n++ {
					staged = append(staged, n)
				}
			}
		} else {
			e = t.blob(ctx, id, i, s.Multipart[i], s.Parts[i:end], &v, checksum, s.Prefixes[i])
		}
		if e != nil {
			return none, e
		}
		i = end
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
	if time.Now().After(s.Expires) {
		return none, Bad
	}
	rev, err := x.Commit(s.Token, hash)
	if err == nil {
		for _, i := range staged {
			_ = t.DB.Delete(ctx, t.Key(partKey(id, i)))
		}
	}
	return rev, err
}
func (x *Tx) stream(w io.Writer, s Segment) error {
	if blocked(s.Key) {
		return x.streamBlocks(w, s)
	}
	r, _, e := x.DB.Get(x.ctx, x.Key(s.Key), s.Offset, s.Length)
	if e != nil {
		return e
	}
	defer r.Close()
	_, e = io.CopyN(w, r, s.Length)
	return e
}
func (x *Tx) File(w io.Writer, v Entry) error {
	if x.Cache == nil || v.Size > g.SmallFile || len(v.Data) != 1 || v.Directory {
		return x.readFile(w, v)
	}
	s := v.Data[0]
	key := fmt.Sprintf("file:%s:%d:%d:%s", x.Key(s.Key), s.Offset, s.Length, v.Digest)
	data, err := x.Cache.get(x.ctx, key, func() ([]byte, error) {
		var buf bytes.Buffer
		buf.Grow(int(v.Size))
		if e := x.readFile(&buf, v); e != nil {
			return nil, e
		}
		if int64(buf.Len()) != v.Size || g.Hash(buf.Bytes()) != v.Digest {
			return nil, fmt.Errorf("invalid stored file")
		}
		return buf.Bytes(), nil
	})
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}
func (x *Tx) readFile(w io.Writer, v Entry) error {
	if v.Directory {
		return Bad
	}
	if len(v.Data) == 1 && v.Data[0].Method == zip.Deflate {
		return x.inflate(w, v)
	}
	for _, s := range v.Data {
		if e := x.stream(w, s); e != nil {
			return e
		}
	}
	return nil
}

// Archive reuses the encoded bytes, including when a user renames an entry.
// One read per pack avoids a range request for every small file.
func (x *Tx) Archive(w io.Writer, dir string) error {
	if dir == "/" && isArchive(x.ID) {
		r, _, e := x.DB.Get(x.ctx, x.Key(archiveKey(x.ID)), 0, -1)
		if e != nil {
			return e
		}
		defer r.Close()
		_, e = io.Copy(w, r)
		return e
	}
	rows, e := x.Scan(dir, "", 0)
	if e != nil {
		return e
	}
	return x.WriteZIP(w, dir, rows)
}
func (x *Tx) WriteZIP(w io.Writer, dir string, rows []Entry) error {
	sortForArchive(rows)
	z := zip.NewWriter(w)
	var cached string
	var data []byte
	var start int64
	for i, v := range rows {
		h := zip.FileHeader{Name: strings.TrimPrefix(strings.TrimPrefix(v.Path, dir), "/"), CRC32: v.CRC, UncompressedSize64: uint64(v.Size)}
		h.SetMode(0644)
		if v.Executable {
			h.SetMode(0755)
		}
		if v.Directory {
			h.Name += "/"
			h.SetMode(0755 | 1<<31)
		}
		for _, s := range v.Data {
			h.Method = s.Method
			h.CompressedSize64 += uint64(s.Length)
		}
		out, e := z.CreateRaw(&h)
		if e != nil {
			return e
		}
		for _, s := range v.Data {
			if s.Offset == 0 || s.Length > 8<<20 {
				if e = x.stream(out, s); e != nil {
					return e
				}
				continue
			}
			if s.Length == 0 {
				continue
			}
			if s.Key != cached || s.Offset < start || s.Offset+s.Length > start+int64(len(data)) {
				start = s.Offset
				end := start + s.Length
				for _, next := range rows[i+1:] {
					if len(next.Data) != 1 {
						break
					}
					p := next.Data[0]
					if p.Key != s.Key || p.Offset > end+(32<<10) || p.Offset+p.Length-start > 8<<20 {
						break
					}
					end = max(end, p.Offset+p.Length)
				}
				data, e = x.cached(s.Key, start, end-start)
				if e != nil {
					return e
				}
				cached = s.Key
			}
			if s.Offset+s.Length-start > int64(len(data)) {
				return fmt.Errorf("truncated pack %s", s.Key)
			}
			s.Offset -= start
			if _, e = out.Write(data[s.Offset : s.Offset+s.Length]); e != nil {
				return e
			}
		}
	}
	return z.Close()
}

func (x *Tx) inflate(w io.Writer, v Entry) error {
	s := v.Data[0]
	r, _, e := x.DB.Get(x.ctx, x.Key(s.Key), s.Offset, s.Length)
	if e != nil {
		return e
	}
	defer r.Close()
	dec := flate.NewReader(r)
	defer dec.Close()
	n, e := io.Copy(w, io.LimitReader(dec, v.Size+1))
	if e != nil {
		return e
	}
	if n != v.Size {
		return io.ErrUnexpectedEOF
	}
	return nil
}
func sortForArchive(rows []Entry) {
	key := func(v Entry) string {
		if len(v.Data) == 0 {
			return ""
		}
		return v.Data[0].Key
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := key(rows[i]), key(rows[j])
		if a != b {
			return a < b
		}
		if a != "" && rows[i].Data[0].Offset != rows[j].Data[0].Offset {
			return rows[i].Data[0].Offset < rows[j].Data[0].Offset
		}
		return rows[i].Path < rows[j].Path
	})
}
