package packfs

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	base "github.com/wolvever/base-go/sdk"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

type Options struct {
	// PartMiB selects the preferred part size for standalone files. Zero means 64.
	PartMiB                                            int
	Workers, ScanWorkers                               int
	previousRevision                                   string
	CacheDir                                           string
	Verify                                             bool
	previous                                           map[string]stamp
	Prepared                                           *Inventory
	Pull, Delete, DryRun, Overwrite, NoClobber, Mirror bool
	Revision, Base, Token                              string
	Exclude                                            func(string) bool
}
type item struct {
	checksum *uint32
	File
	modified   int64
	identity   [5]uint64
	local      string
	partHashes []string
	partSize   int64
}

func digest(r io.Reader) (string, error) {
	h := sha256.New()
	_, e := io.Copy(h, r)
	return hex.EncodeToString(h.Sum(nil)), e
}
func inspect(ctx context.Context, local, remote string, o Options) (map[string]item, error) {
	var entries []item
	var count, dirs int
	e := filepath.WalkDir(local, func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, e := filepath.Rel(local, p)
		if e != nil {
			return e
		}
		rel = filepath.ToSlash(rel)
		if rel != "." && o.Exclude != nil && o.Exclude(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		name := path.Join(remote, rel)
		if !Valid(name) || !d.IsDir() && !d.Type().IsRegular() {
			return Invalid
		}
		v := item{File: File{Path: name, Directory: d.IsDir()}, local: p}
		if v.Directory {
			if dirs++; dirs > MaxDirectories+1 {
				return TooManyDirs
			}
		} else {
			if count++; count > MaxFiles && !o.Pull {
				return TooManyFiles
			}
		}
		entries = append(entries, v)
		return nil
	})
	if e != nil {
		return nil, e
	}
	// Count first so an oversized tree fails without opening each file.
	// Workers own separate slots. Only the caller writes to the result map.
	workers := o.ScanWorkers
	if workers <= 0 {
		workers = 8
	}
	workers = min(8, workers, len(entries))
	var group sync.WaitGroup
	errs := make([]error, workers)
	for worker := range workers {
		group.Go(func() {
			for n := worker; n < len(entries); n += workers {
				if ctx.Err() != nil {
					errs[worker] = ctx.Err()
					return
				}
				v := &entries[n]
				if !v.Directory {
					if e := v.inspectFile(!o.Pull && !o.DryRun, o.previous[v.Path], o.PartMiB); e != nil {
						errs[worker] = e
						return
					}
				}
			}
		})
	}
	group.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	result := make(map[string]item, len(entries))
	for _, v := range entries {
		result[v.Path] = v
	}
	return result, nil
}

func (v *item) inspectFile(planParts bool, prior stamp, partMiB int) error {
	st, e := os.Lstat(v.local)
	if e != nil {
		return e
	}
	if !st.Mode().IsRegular() {
		return Invalid
	}
	if st.Size() > MaxFileSize {
		return TooLarge
	}
	v.Size = st.Size()
	if partMiB != 0 && (partMiB < 5 || partMiB > 64) {
		return Invalid
	}
	v.partSize = PackLimit
	if partMiB != 0 {
		// Grow the preferred stride when the provider's part limit requires it.
		v.partSize = max(int64(partMiB), (v.Size+(MaxParts<<20)-1)/(MaxParts<<20)) << 20
	}
	v.Executable = st.Mode()&0111 != 0
	if reuseStamp(v, st, prior, planParts) {
		return nil
	}
	f, e := os.Open(v.local)
	if e != nil {
		return e
	}
	defer f.Close()
	if !planParts || v.Size <= v.partSize {
		v.Digest, e = digest(f)
		return e
	}
	// Hash both the file and its transfer parts during the same scan.
	h := sha256.New()
	crc := crc32.NewIEEE()
	for left := v.Size; left > 0; left -= v.partSize {
		part := sha256.New()
		if _, e = io.CopyN(io.MultiWriter(h, part, crc), f, min(left, v.partSize)); e != nil {
			return e
		}
		v.partHashes = append(v.partHashes, hex.EncodeToString(part.Sum(nil)))
	}
	if n, err := io.CopyN(io.Discard, f, 1); n != 0 {
		return errors.New("source grew during scan")
	} else if err != io.EOF {
		return err
	}
	sum := crc.Sum32()
	v.checksum = &sum
	v.Digest = hex.EncodeToString(h.Sum(nil))
	return nil
}
func missing(e error) bool { var a *base.APIError; return errors.As(e, &a) && a.StatusCode == 404 }
func (c *Client) Sync(ctx context.Context, local, remote string, o Options) (Plan, error) {
	var plan Plan
	if o.Mirror && (!o.Delete || o.Pull) || !Valid(remote) || local == "" || !o.Pull && o.Revision != "" {
		return plan, Invalid
	}
	o.CacheDir = safeCache(o.CacheDir, local)
	listed, e := c.inventory(ctx, local, remote, &o)
	if e != nil {
		return plan, e
	}
	plan.Revision = listed.Revision
	if o.Base != "" && o.Base != listed.Revision {
		return plan, errors.New("remote revision changed")
	}
	// A recursive delete of a parent would also remove excluded children.
	// Mirror intentionally replaces excluded remote paths during deployment.
	protected := map[string]bool{}
	if o.Exclude != nil && !o.Mirror {
		skip := o.Exclude
		o.Exclude = func(rel string) bool {
			for p := rel; p != "." && p != "/"; p = path.Dir(p) {
				if skip(p) {
					for dir := path.Dir(path.Join(remote, rel)); dir != remote && dir != "/"; dir = path.Dir(dir) {
						protected[dir] = true
					}
					return true
				}
			}
			return false
		}
	}
	remoteFiles := make(map[string]item, len(listed.Files)+1)
	// The root is a directory, as is any path with descendants. An
	// empty listing elsewhere can still mean a file or a missing path.
	if listed.Revision != "0" && (remote == "/" || len(listed.Files) > 0) {
		remoteFiles[remote] = item{File: File{Path: remote, Directory: true}}
	} else if listed.Revision != "0" {
		f, e := c.Stat(ctx, remote, listed.Revision)
		if e == nil {
			remoteFiles[remote] = item{File: f}
		} else if !missing(e) {
			return plan, e
		}
	}
	if o.Pull && len(remoteFiles) == 0 {
		return plan, fs.ErrNotExist
	}
	for _, f := range listed.Files {
		if !Valid(f.Path) || !Under(f.Path, remote) {
			return plan, Invalid
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(f.Path, remote), "/")
		if o.Mirror || o.Exclude == nil || !o.Exclude(rel) {
			remoteFiles[f.Path] = item{File: f}
		}
	}
	var localFiles map[string]item
	if inv := o.Prepared; inv != nil {
		if inv.local != local || inv.remote != remote || o.Pull {
			return plan, Invalid
		}
		localFiles = inv.items
	} else {
		localFiles, e = inspect(ctx, local, remote, o)
	}
	if e != nil {
		if !o.Pull || !errors.Is(e, fs.ErrNotExist) {
			return plan, e
		}
		if _, err := os.Lstat(local); !errors.Is(err, fs.ErrNotExist) {
			return plan, e
		}
	}
	src, dst := localFiles, remoteFiles
	if o.Pull {
		src, dst = dst, src
	}
	var changed, remove []string
	for k, v := range src {
		old, ok := dst[k]
		if ok && o.NoClobber && !v.Directory {
			return plan, fs.ErrExist
		}
		if ok && old.Directory != v.Directory && (!o.Overwrite || o.Pull) {
			return plan, errors.New("file and directory conflict")
		}
		// Verification records provenance, not a change to file contents.
		old.Verification = v.Verification
		if !ok || v.File != old.File || o.Overwrite {
			changed = append(changed, k)
			plan.Bytes += v.Size
		}
	}
	if o.Delete || (o.Overwrite && !o.Pull) {
		for k := range dst {
			if _, ok := src[k]; !ok && !protected[k] {
				remove = append(remove, k)
			}
		}
	}
	slices.Sort(changed)
	slices.Sort(remove)
	plan.Added = len(changed)
	plan.Removed = len(remove)
	if (o.Pull || len(changed)+len(remove) == 0) && !sameIndex(o, localFiles, listed) {
		c.remember(local, remote, o, localFiles, listed)
	}
	if o.DryRun && o.Pull || len(changed)+len(remove) == 0 {
		return plan, nil
	}
	if o.Pull {
		e = c.pull(ctx, local, remote, plan.Revision, src, changed, remove, &plan, o.Exclude == nil, o.Workers)
		return plan, e
	}
	result, err := c.push(ctx, local, remote, o, src, changed, remove, plan)
	if err == nil && !o.DryRun && o.CacheDir != "" {
		if o.Mirror || o.Exclude == nil && (listed.Revision == "0" || o.Delete || o.Overwrite) {
			listed = Listing{Revision: result.Revision}
			for k, v := range src {
				if k != remote {
					listed.Files = append(listed.Files, v.File)
				}
			}
		}
		c.remember(local, remote, o, localFiles, listed)
	}
	return result, err
}
func (c *Client) push(ctx context.Context, local, remote string, o Options, src map[string]item, changed, remove []string, plan Plan) (Plan, error) {
	req := Upload{Reuse: true, Operation: Operation{Path: remote, Base: plan.Revision, Token: o.Token, Overwrite: o.Overwrite}, Remove: remove}
	if req.Token == "" {
		req.Token = Token()
	}
	if o.Overwrite {
		req.Remove = nil
	}
	var small []item
	for _, name := range changed {
		v := src[name]
		if v.Directory {
			req.Dirs = append(req.Dirs, name)
			continue
		}
		req.FileCount++
		if name == remote {
			req.Single = true
		}
		if v.Size <= SmallFile {
			small = append(small, v)
			continue
		}
		plan.Blobs += int((v.Size + v.partSize - 1) / v.partSize)
		if plan.Blobs > MaxParts {
			return plan, TooLarge
		}
		if !o.DryRun {
			split(&req, v)
		}
	}
	blobs := plan.Blobs
	var groups [][]item
	var cached [][]byte
	budget := int64(32 << 20)
	for len(small) > 0 {
		n := 0
		var total int64
		for n < len(small) && n < MaxEntries && total+small[n].Size+int64(len(small[n].Path))*2+512 <= PackLimit-1<<20 {
			total += small[n].Size + int64(len(small[n].Path))*2 + 512
			n++
		}
		if n == 0 {
			return plan, Invalid
		}
		group := small[:n]
		small = small[n:]
		groups = append(groups, group)
		if o.DryRun {
			continue
		}
		// Charge the encoded bytes. A large source tree can still fit
		// after compression. Overflow falls back to the verified second pass.
		buf := packBuffer{left: budget}
		p, e := pack(remote, group, &buf)
		budget -= int64(len(buf.data))
		cached = append(cached, buf.data)
		if e != nil {
			return plan, e
		}
		req.Parts = append(req.Parts, p)
	}
	if blobs+len(groups) > MaxParts {
		return plan, TooLarge
	}
	plan.Packs = len(groups)
	if o.DryRun {
		return plan, nil
	}
	var journal *progress
	ticket, journal, e := c.start(ctx, req, o, local)
	if e != nil {
		return plan, e
	}
	n, e := c.sendFiles(ctx, ticket, req.Parts[:blobs], src, journal, o.Workers)
	plan.Sent = n
	if e != nil {
		return plan, e
	}
	for i := blobs; i < len(req.Parts); i++ {
		if journal.done(i) {
			continue
		}
		part := req.Parts[i]
		data := cached[i-blobs]
		if data == nil {
			var buf bytes.Buffer
			p, err := pack(remote, groups[i-blobs], &buf)
			if err != nil {
				return plan, err
			}
			if p.Digest != part.Digest {
				return plan, errors.New("source changed during upload")
			}
			data = buf.Bytes()
		}
		if e = c.Put(ctx, ticket, i, bytes.NewReader(data), part.Size); e != nil {
			return plan, e
		}
		journal.record(i, "", false)
		plan.Sent += part.Size
	}
	receipt := Completion{ETags: journal.Tags}
	if ticket.ProviderCRC32 {
		receipt.CRC32 = make(map[int]uint32)
		for i, p := range req.Parts[:blobs] {
			if ticket.Targets[i].Multipart && (i == 0 || req.Parts[i-1].File != p.File) {
				if sum := src[p.File.Path].checksum; sum != nil {
					receipt.CRC32[i] = *sum
				}
			}
		}
	}
	rev, e := c.CommitWith(ctx, ticket.ID, receipt)
	if e == nil && journal.file != "" {
		_ = os.Remove(journal.file)
	}
	if e == nil {
		plan.Revision = rev.ID
	}
	return plan, e
}
func split(req *Upload, v item) {
	if v.Size <= v.partSize {
		req.Parts = append(req.Parts, Part{Kind: "blob", Size: v.Size, Digest: v.Digest, File: &v.File})
		return
	}
	for i, d := range v.partHashes {
		n := min(v.partSize, v.Size-int64(i)*v.partSize)
		req.Parts = append(req.Parts, Part{Kind: "blob", Size: n, Digest: d, File: &v.File})
	}
}

type packBuffer struct {
	left int64
	data []byte
}

func (b *packBuffer) Write(p []byte) (int, error) {
	if int64(len(p)) > b.left {
		b.left = -1
		b.data = nil
	} else {
		b.left -= int64(len(p))
		b.data = append(b.data, p...)
	}
	return len(p), nil
}

type counter int64

func (n *counter) Write(b []byte) (int, error) { *n += counter(len(b)); return len(b), nil }
func pack(root string, files []item, dst io.Writer) (Part, error) {
	var n counter
	h := sha256.New()
	z := zip.NewWriter(io.MultiWriter(dst, &n, h))
	var compressor *flate.Writer
	var encoded bytes.Buffer
	var scratch []byte
	for _, v := range files {
		name := strings.TrimPrefix(strings.TrimPrefix(v.Path, root), "/")
		if name == "" {
			name = path.Base(root)
		}
		f, e := os.Open(v.local)
		if e != nil {
			return Part{}, e
		}
		if v.Size < 0 || v.Size > SmallFile {
			f.Close()
			return Part{}, Invalid
		}
		if int64(cap(scratch)) < v.Size+1 {
			scratch = make([]byte, v.Size+1)
		}
		nread, e := io.ReadFull(f, scratch[:v.Size+1])
		f.Close()
		if e != nil && e != io.EOF && e != io.ErrUnexpectedEOF {
			return Part{}, e
		}
		data := scratch[:nread]
		if int64(nread) != v.Size || Hash(data) != v.Digest {
			return Part{}, errors.New("source changed during scan")
		}
		hd := zip.FileHeader{Name: name, ReaderVersion: 20, CRC32: crc32.ChecksumIEEE(data), UncompressedSize64: uint64(len(data))}
		if len(data) >= 256 {
			encoded.Reset()
			if compressor == nil {
				compressor, e = flate.NewWriter(&encoded, flate.BestSpeed)
				if e != nil {
					return Part{}, e
				}
			} else {
				compressor.Reset(&encoded)
			}
			if _, e = compressor.Write(data); e != nil {
				return Part{}, e
			}
			if e = compressor.Close(); e != nil {
				return Part{}, e
			}
			if encoded.Len() < len(data) {
				hd.Method = zip.Deflate
				data = encoded.Bytes()
			}
		}
		hd.CompressedSize64 = uint64(len(data))
		hd.SetMode(0644)
		if v.Executable {
			hd.SetMode(0755)
		}
		w, e := z.CreateRaw(&hd)
		if e != nil {
			return Part{}, e
		}
		if _, e = w.Write(data); e != nil {
			return Part{}, e
		}
	}
	if e := z.Close(); e != nil {
		return Part{}, e
	}
	return Part{Kind: "zip", Size: int64(n), Digest: hex.EncodeToString(h.Sum(nil))}, nil
}
