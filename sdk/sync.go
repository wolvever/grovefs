package packfs

import (
	"archive/zip"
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
	"runtime"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"
)

type Options struct {
	// ReuseFiles builds a disposable index of verified files for one upload.
	ReuseFiles  bool
	reuseSource map[string]File
	// Paths allows SyncChanges to publish disjoint edits after the base advances.
	Paths bool

	// PartMiB selects the preferred part size for standalone files. Zero means 64.
	PartMiB                                            int
	Workers, ScanWorkers                               int
	previousRevision                                   string
	pipeline                                           bool
	pending                                            *pendingCommit
	CacheDir                                           string
	Verify                                             bool
	previous                                           map[string]stamp
	Prepared                                           *Inventory
	Pull, Delete, DryRun, Overwrite, NoClobber, Mirror bool
	Revision, Base, Token                              string
	Exclude                                            func(string) bool
}
type item struct {
	matched  bool
	archive  *zip.File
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
	buf := copyBuffers.Get().(*[32 << 10]byte)
	defer copyBuffers.Put(buf)
	// Hide File.WriteTo. Its fallback allocates a new buffer per file.
	_, e := io.CopyBuffer(h, struct{ io.Reader }{r}, buf[:])
	if e != nil {
		return "", e
	}
	var sum [sha256.Size]byte
	return hex.EncodeToString(h.Sum(sum[:0])), nil
}

type scanBatch struct {
	items []item
	files int
}

func (b *scanBatch) check(pull bool) error {
	if b.files > MaxFiles && !pull {
		return TooManyFiles
	}
	if len(b.items)-b.files > MaxDirectories+1 {
		return TooManyDirs
	}
	return nil
}

func (b *scanBatch) add(local, remote string, d fs.DirEntry) error {
	if !Valid(remote) || !d.IsDir() && !d.Type().IsRegular() {
		return Invalid
	}
	if !d.IsDir() {
		b.files++
	}
	b.items = append(b.items, item{File: File{Path: remote, Directory: d.IsDir()}, local: local})
	return nil
}

func inspect(ctx context.Context, local, remote string, o Options) (map[string]*item, error) {
	batch := scanBatch{items: make([]item, 0, len(o.previous)+1)}
	var err error
	if o.Exclude != nil || o.ScanWorkers == 1 {
		// Call user filters in the usual lexical order.
		err = filepath.WalkDir(local, func(p string, d fs.DirEntry, e error) error {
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
			if e = batch.add(p, path.Join(remote, rel), d); e != nil {
				return e
			}
			return batch.check(o.Pull)
		})
	} else {
		err = batch.walkDirs(ctx, local, remote, o)
	}
	if err != nil {
		return nil, err
	}
	// A short tree cannot keep the lookahead workers busy. Hash those
	// files in the existing inspection pool and avoid another handoff.
	o.pipeline = o.pipeline && batch.files > smallPackEntries
	return inspectEntries(ctx, batch.items, o)
}

// Read directory entries in batches. Each worker owns its pending stack and
// only takes the lock when it has a batch to append. Sort at plan time.
func (b *scanBatch) walkDirs(ctx context.Context, local, remote string, o Options) error {
	st, err := os.Lstat(local)
	if err != nil {
		return err
	}
	if err = b.add(local, remote, fs.FileInfoToDirEntry(st)); err != nil || !st.IsDir() {
		return err
	}
	workers := o.ScanWorkers
	if workers <= 0 {
		workers = 8
	}
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(min(workers, 16))
	var mu sync.Mutex
	type dir struct{ local, remote string }
	var walk func(dir) error
	walk = func(start dir) error {
		const batchSize = 256
		var batch scanBatch
		flush := func() error {
			mu.Lock()
			defer mu.Unlock()
			b.items = append(b.items, batch.items...)
			b.files += batch.files
			batch.items = batch.items[:0]
			batch.files = 0
			return b.check(o.Pull)
		}
		pending := []dir{start}
		for len(pending) > 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			cur := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			f, err := os.Open(cur.local)
			if err != nil {
				return err
			}
			prefix := strings.TrimSuffix(cur.remote, "/") + "/"
			for {
				if err = ctx.Err(); err != nil {
					break
				}
				var children []os.DirEntry
				children, err = f.ReadDir(batchSize)
				if err == io.EOF {
					err = nil
					break
				}
				if err != nil {
					break
				}
				for _, d := range children {
					next := dir{filepath.Join(cur.local, d.Name()), prefix + d.Name()}
					if err = batch.add(next.local, next.remote, d); err != nil {
						break
					}
					if len(batch.items) == batchSize {
						if err = flush(); err != nil {
							break
						}
					}
					if d.IsDir() && !group.TryGo(func() error { return walk(next) }) {
						pending = append(pending, next)
					}
				}
				if err != nil {
					break
				}
			}
			f.Close()
			if err != nil {
				return err
			}
		}
		return flush()
	}
	group.Go(func() error { return walk(dir{local, remote}) })
	return group.Wait()
}

func inspectEntries(ctx context.Context, entries []item, o Options) (map[string]*item, error) {
	// Count first so an oversized tree fails without opening each file.
	// Workers own separate slots. Only the caller writes to the result map.
	workers := o.ScanWorkers
	if workers <= 0 {
		workers = 8
		// Initial opens on newly created Windows trees can block for much
		// longer than the reads. Keep cached scans at their usual parallelism.
		if runtime.GOOS == "windows" && len(o.previous) == 0 && len(entries) >= 1024 {
			workers = min(16, max(8, 2*runtime.GOMAXPROCS(0)))
		}
	}
	workers = min(16, workers, len(entries))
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
					if e := v.inspectFile(!o.Pull && !o.DryRun, o.previous[v.Path], o.PartMiB, o.pipeline); e != nil {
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
	result := make(map[string]*item, len(entries))
	for i := range entries {
		result[entries[i].Path] = &entries[i]
	}
	return result, nil
}

func (v *item) inspectFile(planParts bool, prior stamp, partMiB int, deferSmall bool) error {
	if v.archive != nil && v.local == "" {
		r, err := v.archive.Open()
		if err != nil {
			return err
		}
		defer r.Close()
		v.Digest, err = digest(io.LimitReader(r, v.Size+1))
		return err
	}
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
	if v.archive == nil {
		v.Executable = st.Mode()&0111 != 0
	}
	if reuseStamp(v, st, prior, planParts) || deferSmall && v.Size <= SmallFile {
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
	if o.Paths || o.Mirror && (!o.Delete || o.Pull) || !Valid(remote) || local == "" || !o.Pull && o.Revision != "" {
		return plan, Invalid
	}
	o.CacheDir = safeCache(o.CacheDir, local)
	listed, localFiles, e := c.inventory(ctx, local, remote, &o)
	if e != nil {
		return plan, e
	}
	plan.Revision = listed.Revision
	if o.Base != "" && o.Base != listed.Revision {
		return plan, errors.New("remote revision changed")
	}
	if cachedMatch(o, localFiles, remote, listed) {
		return plan, nil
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
	remoteFiles := make(map[string]File, len(listed.Files)+1)
	// The root is a directory, as is any path with descendants. An
	// empty listing elsewhere can still mean a file or a missing path.
	if listed.Revision != "0" && (remote == "/" || len(listed.Files) > 0) {
		remoteFiles[remote] = File{Path: remote, Directory: true}
	} else if listed.Revision != "0" {
		f, e := c.Stat(ctx, remote, listed.Revision)
		if e == nil {
			remoteFiles[remote] = f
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
			remoteFiles[f.Path] = f
		}
	}
	if inv := o.Prepared; inv != nil {
		if inv.local != local || inv.remote != remote || o.Pull {
			return plan, Invalid
		}
		localFiles = inv.items
	} else if localFiles == nil {
		// On a new root no remote digest can affect file selection. Hash
		// one window ahead of compression, after the file count check.
		o.pipeline = !o.ReuseFiles && listed.Revision == "0" && len(remoteFiles) == 0 && !o.Pull && !o.DryRun && o.ScanWorkers == 0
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
	var changed, remove []string
	compare := func(v, old File, exists bool) error {
		if exists && o.NoClobber && !v.Directory {
			return fs.ErrExist
		}
		if exists && old.Directory != v.Directory && (!o.Overwrite || o.Pull) {
			return errors.New("file and directory conflict")
		}
		// Verification records provenance, not a change to file contents.
		old.Verification = v.Verification
		if !exists || v != old || o.Overwrite {
			changed = append(changed, v.Path)
			plan.Bytes += v.Size
		}
		return nil
	}
	for k, v := range localFiles {
		r, ok := remoteFiles[k]
		if o.Pull {
			if !ok {
				if o.Delete && !protected[k] {
					remove = append(remove, k)
				}
				continue
			}
			e = compare(r, v.File, true)
		} else {
			e = compare(v.File, r, ok)
		}
		if e != nil {
			return plan, e
		}
	}
	if o.Pull || o.Delete || o.Overwrite {
		for k, r := range remoteFiles {
			if _, ok := localFiles[k]; ok {
				continue
			}
			if o.Pull {
				changed = append(changed, k)
				plan.Bytes += r.Size
			} else if !protected[k] {
				remove = append(remove, k)
			}
		}
	}
	slices.Sort(changed)
	slices.Sort(remove)
	plan.Added = len(changed)
	plan.Removed = len(remove)
	if len(changed)+len(remove) == 0 && !sameIndex(o, localFiles, listed) {
		c.remember(local, remote, o, localFiles, listed)
	}
	if o.DryRun && o.Pull || len(changed)+len(remove) == 0 {
		return plan, nil
	}
	if o.Pull {
		if o.CacheDir != "" && localFiles == nil {
			localFiles = make(map[string]*item, len(remoteFiles))
		}
		e = c.pull(ctx, local, remote, plan.Revision, remoteFiles, changed, remove, &plan, o, localFiles)
		if e == nil && o.CacheDir != "" {
			for _, k := range remove {
				delete(localFiles, k)
			}
			c.remember(local, remote, o, localFiles, listed)
		}
		return plan, e
	}
	if o.ReuseFiles {
		o.reuseSource = remoteFiles
	}
	result, err := c.push(ctx, local, remote, o, localFiles, changed, remove, plan)
	if err == nil && !o.DryRun && o.CacheDir != "" {
		if o.Mirror || o.Exclude == nil && (listed.Revision == "0" || o.Delete || o.Overwrite) {
			listed = Listing{Revision: result.Revision, Files: make([]File, 0, len(localFiles))}
			for k, v := range localFiles {
				if k != remote {
					f := v.File
					// A locally synthesized listing cannot attest the verification
					// mode of a multipart object. Do not use it as a copy source.
					if len(v.partHashes) > 1 || remoteFiles[k].Verification != "" {
						f.Verification = "unknown"
					}
					listed.Files = append(listed.Files, f)
				}
			}
		}
		c.remember(local, remote, o, localFiles, listed)
	}
	return result, err
}
func (c *Client) push(ctx context.Context, local, remote string, o Options, src map[string]*item, changed, remove []string, plan Plan) (Plan, error) {
	req := Upload{Paths: o.Paths, Reuse: true, Operation: Operation{Path: remote, Base: plan.Revision, Token: o.Token, Overwrite: o.Overwrite}, Remove: remove}
	if req.Token == "" {
		req.Token = Token()
	}
	if o.Overwrite {
		req.Remove = nil
	}
	var index map[string]FileCopy
	if o.ReuseFiles {
		index = fileIndex(o.reuseSource, remote, changed, src)
	}
	small := make([]item, 0, min(len(changed), MaxEntries))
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
		if index != nil && name != remote && v.Digest != "" && len(req.Copies) < MaxCopies {
			if copy, ok := index[v.Digest]; ok && copy.From != "" {
				copy.Path = name
				copy.Executable = v.Executable
				req.Copies = append(req.Copies, copy)
				plan.Reused++
				continue
			}
			// A trusted multipart writer may have supplied a digest the server
			// has not checked. Only advertise fully verified ticket sources.
			if _, ok := index[v.Digest]; ok && (v.Size <= SmallFile || v.Size <= v.partSize) {
				index[v.Digest] = FileCopy{From: name, Digest: v.Digest, Uploaded: true}
			}
		}
		if v.Size <= SmallFile {
			small = append(small, *v)
			continue
		}
		plan.Blobs += int((v.Size + v.partSize - 1) / v.partSize)
		if plan.Blobs > MaxParts {
			return plan, TooLarge
		}
		if !o.DryRun {
			split(&req, *v)
		}
	}
	blobs := plan.Blobs
	var groups [][]item
	var cached []packBuffer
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
		pipeline := o.pipeline && slices.ContainsFunc(group, func(v item) bool { return v.Digest == "" })
		p, e := encodePack(ctx, remote, group, &buf, pipeline)
		if e != nil {
			return plan, e
		}
		if pipeline && o.CacheDir != "" {
			for i := range group {
				v := &group[i]
				src[v.Path].Digest = v.Digest
			}
		}
		if buf.chunks != nil {
			budget = buf.left
		}
		cached = append(cached, buf)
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
	plan.Sent, e = c.sendFiles(ctx, ticket, req, src, journal, o.Workers, groups, cached)
	if e != nil {
		return plan, e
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
	if o.pending != nil {
		*o.pending = pendingCommit{id: ticket.ID, receipt: receipt, plan: plan}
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
