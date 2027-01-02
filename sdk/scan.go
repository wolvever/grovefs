package packfs

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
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
	"sync/atomic"

	"golang.org/x/sync/errgroup"
)

type item struct {
	matched     bool
	checkSource bool
	archive     *zip.File
	chunks      *chunkedPlan
	checksum    *uint32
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
	items   []item
	files   int
	skipped int
}

func (b *scanBatch) check(pull bool, pending int) error {
	if b.files > MaxFiles && !pull {
		return TooManyFiles
	}
	if len(b.items)+pending-b.files > MaxDirectories+1 {
		return TooManyDirs
	}
	return nil
}

func (b *scanBatch) add(scope, local, remote string, d fs.DirEntry, isRoot bool) error {
	if !Valid(remote) {
		return Invalid
	}
	if d.IsDir() {
		b.items = append(b.items, item{File: File{Path: remote, Directory: true}, local: local})
		return nil
	}
	if d.Type().IsRegular() {
		b.files++
		b.items = append(b.items, item{File: File{Path: remote}, local: local})
		return nil
	}
	if isRoot {
		return Invalid
	}
	if d.Type()&fs.ModeSymlink != 0 {
		target, err := os.Readlink(local)
		if err != nil {
			return err
		}
		target = filepath.ToSlash(target)
		if SafeSymlink(scope, remote, target) {
			b.files++
			b.items = append(b.items, item{
				File:  File{Path: remote, Symlink: target, Digest: Hash([]byte(target))},
				local: local,
			})
			return nil
		}
	}
	b.skipped++
	return nil
}

func inspect(ctx context.Context, local, remote string, o Options) (map[string]*item, int, error) {
	return inspectSized(ctx, local, remote, o, len(o.pullTargets))
}

func inspectSized(ctx context.Context, local, remote string, o Options, entries int) (map[string]*item, int, error) {
	// Stamps omit directories. Use the listing only as a size hint and
	// bound it by the local file count for sparse or missing checkouts.
	capacity := 1 + max(len(o.previous), min(entries, 2*len(o.previous)))
	batch := scanBatch{items: make([]item, 0, capacity)}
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
			if e = batch.add(remote, p, path.Join(remote, rel), d, rel == "."); e != nil {
				return e
			}
			return batch.check(o.Pull, 0)
		})
	} else {
		err = batch.walkDirs(ctx, local, remote, o)
	}
	if err != nil {
		return nil, batch.skipped, err
	}
	// A short tree cannot keep the lookahead workers busy. Hash those
	// files in the existing inspection pool and avoid another handoff.
	o.pipeline = o.pipeline && batch.files > smallPackEntries
	items, err := inspectEntries(ctx, batch.items, o)
	return items, batch.skipped, err
}

// Read directory entries in batches. Each worker owns its pending stack and
// only takes the lock when it has a batch to append. Sort at plan time.
func (b *scanBatch) walkDirs(ctx context.Context, local, remote string, o Options) error {
	st, err := os.Lstat(local)
	if err != nil {
		return err
	}
	if err = b.add(remote, local, remote, fs.FileInfoToDirEntry(st), true); err != nil || !st.IsDir() {
		return err
	}
	workers := o.ScanWorkers
	if workers <= 0 {
		workers = 8
	}
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(min(workers, 16))
	// Fill any capacity reserved from the last scan. Keep further
	// batches intact until we know the exact size of the whole tree.
	var overflow [][]item
	var extra int
	var mu sync.Mutex
	type dir struct{ local, remote string }
	var walk func(dir) error
	walk = func(start dir) error {
		const batchSize = 256
		var batch scanBatch
		flush := func() error {
			mu.Lock()
			defer mu.Unlock()
			if len(batch.items) <= cap(b.items)-len(b.items) {
				b.items = append(b.items, batch.items...)
				batch.items = batch.items[:0]
			} else {
				overflow = append(overflow, batch.items)
				extra += len(batch.items)
				batch.items = nil
			}
			b.files += batch.files
			b.skipped += batch.skipped
			batch.files = 0
			batch.skipped = 0
			return b.check(o.Pull, extra)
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
				batch.items = slices.Grow(batch.items, min(len(children), batchSize-len(batch.items)))
				for _, d := range children {
					next := dir{filepath.Join(cur.local, d.Name()), prefix + d.Name()}
					if err = batch.add(remote, next.local, next.remote, d, false); err != nil {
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
	if err := group.Wait(); err != nil {
		return err
	}
	b.items = slices.Grow(b.items, extra)
	for _, items := range overflow {
		b.items = append(b.items, items...)
	}
	return nil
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
	var planned atomic.Int64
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
					if e := v.inspectFile(ctx, &o, o.previous[v.Path], &planned); e != nil {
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

func (v *item) inspectFile(ctx context.Context, o *Options, prior stamp, planned *atomic.Int64) error {
	if v.Symlink != "" {
		if v.archive != nil && v.local == "" {
			return nil
		}
		st, e := os.Lstat(v.local)
		if e != nil {
			return e
		}
		if st.Mode()&os.ModeSymlink == 0 {
			return errors.New("source changed during scan")
		}
		v.modified = st.ModTime().UnixNano()
		v.identity = identity(st)
		target, e := os.Readlink(v.local)
		if e != nil {
			return e
		}
		if filepath.ToSlash(target) != v.Symlink {
			return errors.New("source changed during scan")
		}
		return nil
	}
	if v.archive != nil && v.local == "" {
		r, err := openMember(v.archive)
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
	return v.inspectRegular(ctx, st, o, prior, planned)
}

// Keep a bounded amount of planning data across scan workers. A large
// file that takes the ordinary path must not consume the remaining budget.
func reserveChunkPlan(planned *atomic.Int64, size int64) bool {
	const limit = 256 << 20
	for {
		used := planned.Load()
		if size > limit-used {
			return false
		}
		if planned.CompareAndSwap(used, used+size) {
			return true
		}
	}
}

func (v *item) inspectRegular(ctx context.Context, st os.FileInfo, o *Options, prior stamp, planned *atomic.Int64) error {
	// Chunk uploads still verify the complete file, but use rolling chunk
	// hashes instead of multipart hashes and compute their own CRC.
	planParts := !o.Pull && !o.DryRun && !(o.ChunkFiles && st.Size() <= MaxChunkFile)
	partMiB := o.PartMiB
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
	if reuseStamp(v, st, prior, planParts) {
		return nil
	}
	if o.pipeline && v.Size <= SmallFile {
		// No digest yet. Bind the eventual pack read to this file and mode.
		v.checkSource = true
		return nil
	}
	// Different sizes already require replacement. Large files still need
	// the local digest to request a delta from the correct base.
	if o.Pull && !o.Verify && v.Size <= SmallFile {
		if dst, ok := o.pullTargets[v.Path]; ok && !dst.Directory && dst.Symlink == "" &&
			dst.Size >= 0 && dst.Size <= SmallFile && dst.Size != v.Size {
			return nil
		}
	}
	f, e := os.Open(v.local)
	if e != nil {
		return e
	}
	defer f.Close()
	// Plan only expected changes. An unchanged or uncached existing tree
	// still pays just the digest check. Limit input bytes across workers
	// to bound the retained descriptors and TAR header patches.
	dirty := o.chunkCandidate
	if prior.Digest != "" {
		dirty = dirty || prior.Size != v.Size || prior.Modified != v.modified || prior.Identity != v.identity
	}
	// Creation time on Windows does not change on an in-place rewrite.
	// Require a change timestamp with subsecond precision before relying
	// on a retained plan. Otherwise push recomputes and checks the digest.
	canRetain := (runtime.GOOS == "linux" || runtime.GOOS == "darwin") && v.identity[3] != 0
	if dirty && canRetain && v.archive == nil && !o.Verify && !o.Pull && !o.DryRun &&
		v.chunkUpload(o) && reserveChunkPlan(planned, v.Size) {
		plan, err := scanChunkPlan(ctx, io.LimitReader(f, v.Size+1))
		if err != nil {
			return err
		}
		if plan.size != v.Size || v.checkOpenFile(f) != nil {
			return errors.New("source changed during chunking")
		}
		v.Digest = plan.digest
		plan.source = st
		v.chunks = &plan
		return nil
	}
	if !planParts || v.Size <= v.partSize {
		v.Digest, e = digest(f)
		return e
	}
	// Hash both the file and its transfer parts during the same scan.
	h := sha256.New()
	crc := crc32.NewIEEE()
	part := sha256.New()
	dst := io.MultiWriter(h, part, crc)
	buf := copyBuffers.Get().(*[32 << 10]byte)
	defer copyBuffers.Put(buf)
	v.partHashes = make([]string, 0, (v.Size+v.partSize-1)/v.partSize)
	for left := v.Size; left > 0; left -= v.partSize {
		part.Reset()
		size := min(left, v.partSize)
		n, err := io.CopyBuffer(dst, io.LimitReader(f, size), buf[:])
		if err != nil {
			return err
		}
		if n != size {
			return io.EOF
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
