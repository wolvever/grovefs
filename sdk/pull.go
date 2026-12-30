package packfs

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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

// Keep small selection responses in memory. A full ZIP can be much larger
// than the checkout budget, so spill it before opening its central directory.
const zipChunk = 64 << 10

type zipBuffer struct {
	mem     [][]byte
	file    *os.File
	n       int64
	tempDir string
}

func (b *zipBuffer) Write(data []byte) (int, error) {
	if b.file == nil && b.n+int64(len(data)) > 8<<20 {
		f, err := os.CreateTemp(b.tempDir, "packfs-*.zip")
		if err != nil {
			return 0, err
		}
		b.file = f
		for _, block := range b.mem {
			if _, err = f.Write(block); err != nil {
				return 0, err
			}
		}
		b.mem = nil
	}
	if b.file != nil {
		n, err := b.file.Write(data)
		b.n += int64(n)
		return n, err
	}
	// Keep previous chunks in place when the response has no length hint.
	n := len(data)
	for len(data) != 0 {
		i := int(b.n / zipChunk)
		if i == len(b.mem) {
			b.mem = append(b.mem, make([]byte, 0, zipChunk))
		}
		take := min(len(data), zipChunk-len(b.mem[i]))
		b.mem[i] = append(b.mem[i], data[:take]...)
		b.n += int64(take)
		data = data[take:]
	}
	return n, nil
}

func (b *zipBuffer) ReadAt(dst []byte, off int64) (int, error) {
	if b.file != nil {
		return b.file.ReadAt(dst, off)
	}
	if off < 0 {
		return 0, Invalid
	}
	n := 0
	for n < len(dst) {
		if off >= b.n {
			return n, io.EOF
		}
		size := copy(dst[n:], b.mem[off/zipChunk][off%zipChunk:])
		off += int64(size)
		n += size
	}
	return n, nil
}

func (b *zipBuffer) close() {
	if b.file != nil {
		b.file.Close()
		os.Remove(b.file.Name())
	}
}

// Share scratch buffers between local hashing and ZIP extraction.
var copyBuffers = sync.Pool{New: func() any { return new([32 << 10]byte) }}

func runWorkers(ctx context.Context, count, limit int, fn func(context.Context, int) error) error {
	if count == 0 {
		return ctx.Err()
	}
	if limit <= 0 {
		limit = 4
	}
	group, ctx := errgroup.WithContext(ctx)
	var next atomic.Int64
	for range min(limit, count, 8) {
		group.Go(func() error {
			for ctx.Err() == nil {
				i := int(next.Add(1) - 1)
				if i >= count {
					return nil
				}
				if err := fn(ctx, i); err != nil {
					return err
				}
			}
			return ctx.Err()
		})
	}
	return group.Wait()
}

// The byte limit applies to direct downloads as well as ZIP entries.
type checkoutWriter struct {
	ctx  context.Context
	dst  io.Writer
	left int64
}

func (w *checkoutWriter) Write(p []byte) (int, error) {
	if e := w.ctx.Err(); e != nil {
		return 0, e
	}
	if int64(len(p)) > w.left {
		return 0, Invalid
	}
	n, e := w.dst.Write(p)
	w.left -= int64(n)
	return n, e
}

func isCaseInsensitiveDir(dir string) bool {
	probe := filepath.Join(dir, ".packfs-case-"+Token()[:12]+"-a")
	f, err := os.OpenFile(probe, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return false
	}
	f.Close()
	defer os.Remove(probe)
	upper := probe[:len(probe)-1] + "A"
	st1, e1 := os.Lstat(probe)
	st2, e2 := os.Lstat(upper)
	return e1 == nil && e2 == nil && os.SameFile(st1, st2)
}

func verifyNoSymlinkParents(baseDir, rel string) error {
	cur := baseDir
	dir := filepath.Dir(rel)
	if dir == "." || dir == "" {
		return nil
	}
	for part := range strings.SplitSeq(dir, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if err != nil {
			return err
		}
		if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
			return Invalid
		}
	}
	return nil
}

// A destination can appear after the scan. Publish without replacing it
// when the caller requested a new file.
func publishCheckoutFile(parent *os.Root, temp, name string, noClobber bool) error {
	if !noClobber {
		return parent.Rename(temp, name)
	}
	if err := parent.Link(temp, name); err != nil {
		return err
	}
	return parent.Remove(temp)
}

func (c *Client) pull(ctx context.Context, local, remote, rev string, src map[string]File, changed, remove []string, plan *Plan, o Options, cache map[string]*item) error {
	workers := o.Workers
	if workers <= 0 {
		workers = 4
	}
	workers = min(workers, 8)
	local = filepath.Clean(local)
	dir := local
	if !src[remote].Directory {
		dir = filepath.Dir(local)
	}
	// A new directory can publish once. Avoid a temp file, chmod and rename
	// per entry. Existing destinations retain atomic replacement per file.
	stage := ""
	if src[remote].Directory {
		if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
			if err = os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
				return err
			}
			stage, err = os.MkdirTemp(filepath.Dir(dir), ".packfs-checkout-")
			if err != nil {
				return err
			}
			defer func() {
				if stage != "" {
					os.RemoveAll(stage)
				}
			}()
			dir = stage
		}
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	relative := func(k string) string {
		if k == remote && !src[k].Directory {
			return filepath.Base(local)
		}
		if k == remote {
			return "."
		}
		return filepath.FromSlash(strings.TrimPrefix(strings.TrimPrefix(k, remote), "/"))
	}
	var aliases map[string]string
	if isCaseInsensitiveDir(dir) {
		folded := make(map[string]string, len(src))
		for k := range src {
			if k == remote {
				continue
			}
			fold := strings.ToLower(relative(k))
			if prev, dup := folded[fold]; dup && prev != k {
				return fmt.Errorf("case-insensitive path collision between %q and %q: %w", prev, k, Invalid)
			}
			folded[fold] = k
		}
		if o.NoClobber {
			for k := range cache {
				if next := folded[strings.ToLower(relative(k))]; next != "" && !src[next].Directory {
					return fs.ErrExist
				}
			}
		}
		// Both spellings name the same destination. Deleting the old
		// spelling after replacement would remove the new file too.
		for _, k := range remove {
			if next := folded[strings.ToLower(relative(k))]; next != "" {
				if prev := cache[k]; prev == nil || prev.Directory != src[next].Directory {
					return Invalid
				}
				if aliases == nil {
					aliases = make(map[string]string)
				}
				aliases[k] = next
			}
		}
	}
	var root *os.Root
	if stage == "" {
		var err error
		root, err = os.OpenRoot(dir)
		if err != nil {
			return err
		}
		defer root.Close()
		// The removal list is sorted parent first. Files get their new
		// spelling when their temporary file is published.
		if len(aliases) > 0 {
			for _, k := range remove {
				if next := aliases[k]; next != "" && src[next].Directory {
					if err := root.Rename(relative(k), relative(next)); err != nil {
						return err
					}
				}
			}
		}
	}

	var bases map[string]string
	want := make(map[string]bool, len(changed))
	var wantDirs []string
	var lastParent string
	var wantSymlinks []string
	var casHits []string
	for _, k := range changed {
		rel := relative(k)
		if !filepath.IsLocal(rel) {
			return Invalid
		}
		f := src[k]
		if f.Directory {
			if rel != "." {
				wantDirs = append(wantDirs, rel)
			}
			continue
		}
		// Some selections omit directory entries. A staged checkout only
		// needs to synthesize those parents, once per sorted group.
		if stage != "" {
			parent := path.Dir(k)
			if parent != lastParent && parent != remote && !src[parent].Directory {
				wantDirs = append(wantDirs, filepath.Dir(rel))
			}
			lastParent = parent
		}
		if f.Symlink != "" {
			if !SafeSymlink(remote, k, f.Symlink) {
				return Invalid
			}
			wantSymlinks = append(wantSymlinks, k)
			if o.CacheDir != "" {
				cache[k] = &item{File: f, partSize: PackLimit}
			}
			continue
		}
		want[k] = true
		if prior := cache[k]; prior != nil && f.Size > SmallFile && f.Size <= MaxChunkFile && prior.Size > SmallFile && prior.Size <= MaxChunkFile && prior.Symlink == "" {
			if bases == nil {
				bases = make(map[string]string)
			}
			bases[k] = prior.Digest
		}
		if o.CacheDir != "" {
			// A worker owns one slot. Never carry over old part checksums.
			cache[k] = &item{File: f, partSize: PackLimit}
		}
		if o.CASCache && o.CacheDir != "" && casLookup(o.CacheDir, f) != "" {
			casHits = append(casHits, k)
		}
	}

	// Only call MkdirAll on leaf directories; sorted order groups ancestors before descendants.
	sep := string(filepath.Separator)
	for i, rel := range wantDirs {
		if i+1 < len(wantDirs) && strings.HasPrefix(wantDirs[i+1], rel+sep) {
			continue
		}
		var err error
		if stage != "" {
			err = os.MkdirAll(filepath.Join(dir, rel), 0755)
		} else {
			err = root.MkdirAll(rel, 0755)
		}
		if err != nil {
			return err
		}
	}
	var err error
	if len(casHits) > 0 {
		reused := make([]bool, len(casHits))
		err = runWorkers(ctx, len(casHits), workers, func(ctx context.Context, i int) error {
			k := casHits[i]
			v := src[k]
			srcCAS := casPath(o.CacheDir, v.Digest)
			name := relative(k)
			dest := filepath.Join(dir, name)
			mode := fs.FileMode(0644)
			if v.Executable {
				mode = 0755
			}
			target := dest
			if stage == "" {
				if err := verifyNoSymlinkParents(dir, name); err != nil {
					return err
				}
				target = filepath.Join(filepath.Dir(dest), ".packfs-"+Token())
			}
			info, ok := casMaterialize(srcCAS, target, mode, v.Digest, v.Size, o.Verify)
			if !ok {
				return nil
			}
			if stage == "" {
				if err := publishCheckoutFile(root, filepath.Join(filepath.Dir(name), filepath.Base(target)), name, o.NoClobber); err != nil {
					_ = os.Remove(target)
					return err
				}
				if st, err := os.Stat(dest); err == nil {
					info = st
				}
			}
			if o.CacheDir != "" && info != nil && info.Size() == v.Size {
				entry := cache[k]
				entry.modified = info.ModTime().UnixNano()
				entry.identity = identity(info)
			}
			reused[i] = true
			return nil
		})
		if err != nil {
			return err
		}
		// Remove confirmed hits from want before planning network requests.
		for i, ok := range reused {
			if ok {
				delete(want, casHits[i])
				plan.Reused++
			}
		}
	}

	var slots chan struct{}
	var casStored atomic.Bool
	acquire := func(ctx context.Context) error {
		select {
		case slots <- struct{}{}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	write := func(ctx context.Context, k string, parent *os.Root, checked []byte, copyTo func(io.Writer) error) error {
		v := src[k]
		name := relative(k)
		relDir := ""
		if parent != root {
			relDir, name = filepath.Split(name)
		}
		temp := name
		mode := fs.FileMode(0644)
		if v.Executable {
			mode = 0755
		}
		createMode := mode
		if stage == "" {
			temp = filepath.Join(filepath.Dir(name), ".packfs-"+Token())
			createMode = 0600
		}
		var f *os.File
		var e error
		if stage != "" {
			f, e = os.OpenFile(filepath.Join(dir, temp), os.O_WRONLY|os.O_CREATE|os.O_EXCL, createMode)
		} else {
			f, e = parent.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, createMode)
		}
		if e != nil {
			return e
		}
		if checked != nil {
			_, e = f.Write(checked)
		} else {
			h := sha256.New()
			dst := checkoutWriter{ctx: ctx, dst: io.MultiWriter(f, h), left: v.Size}
			e = copyTo(&dst)
			if e == nil && dst.left != 0 {
				e = io.ErrUnexpectedEOF
			}
			if e == nil && hex.EncodeToString(h.Sum(nil)) != v.Digest {
				e = errors.New("download checksum mismatch")
			}
		}
		// Windows only honors the read-only bit. All modes above allow owner writes.
		if e == nil && stage == "" && runtime.GOOS != "windows" {
			e = f.Chmod(mode)
		}
		if e == nil {
			e = ctx.Err()
		}
		if e == nil && o.CacheDir != "" {
			// Only stamp the verified handle, never a replacement at its path.
			// If rename changes its identity the next scan safely rehashes it.
			if info, err := f.Stat(); err == nil && info.Size() == v.Size {
				entry := cache[k]
				entry.modified = info.ModTime().UnixNano()
				entry.identity = identity(info)
			} else {
				cache[k].Digest = ""
			}
		}
		if e == nil && o.CASCache && o.CacheDir != "" {
			casStore(o.CacheDir, v.Digest, filepath.Join(dir, relDir, temp), v.Size, o.CASMaxBytes)
			casStored.Store(true)
		}
		if closeErr := f.Close(); e == nil {
			e = closeErr
		}
		if stage == "" {
			if e == nil {
				e = publishCheckoutFile(parent, temp, name, o.NoClobber)
			}
			if e != nil {
				parent.Remove(temp)
			}
		}
		return e
	}
	var skipped int64
	for k, f := range src {
		if !f.Directory && f.Symlink == "" && !want[k] {
			skipped += f.Size
		}
	}
	full := o.Exclude == nil && len(want) > 8 && len(want)*4 >= len(src) && skipped <= plan.Bytes && skipped <= 8<<20
	// The server rebuilds a ZIP for ordinary revisions. Select just the
	// changed paths when a single request can omit more than one buffer.
	if len(bases) != 0 || len(want) <= MaxEntries && skipped > zipChunk {
		full = false
	}
	var direct []string
	var largeBytes int64
	if full {
		for k := range want {
			if src[k].Size > SmallFile {
				largeBytes += src[k].Size
			}
		}
	}
	if !full || largeBytes > 8<<20 {
		for k := range want {
			if src[k].Size > SmallFile {
				direct = append(direct, k)
				delete(want, k)
				full = false
			}
		}
	}
	// A private checkout can consume verified batches before the last
	// pack arrives. Keep a single ZIP for larger trees and mixed files.
	stageStream := full && stage != "" && workers > 1 && stageSelection(want, src)
	if full {
		// The map also tracks unchanged files in a full ZIP. Consume each
		// name once, even if its local copy needs no write.
		for k, f := range src {
			if !f.Directory && f.Symlink == "" && !want[k] {
				want[k] = false
			}
		}
	}
	if !full && len(want) < 3 {
		for k := range want {
			direct = append(direct, k)
		}
		want = nil
	}
	wire := make([]int64, len(direct))
	blobs := func(ctx context.Context, n int) error {
		return runWorkers(ctx, len(direct), n, func(ctx context.Context, i int) error {
			if slots != nil {
				if err := acquire(ctx); err != nil {
					return err
				}
				defer func() { <-slots }()
			}
			k := direct[i]
			return write(ctx, k, root, nil, func(w io.Writer) error {
				// Release a stale response before asking for another one.
				// The transport may allow only one connection per host.
				combined := o.changeDelta
				if combined != nil && combined.digest != bases[k] {
					combined.close()
					combined = nil
				}
				if digest, ok := bases[k]; ok && root != nil && validID(rev) {
					n, used, err := c.downloadDelta(ctx, root, relative(k), src[k], rev, o.previousRevision, digest, combined, w)
					if err != nil || used {
						wire[i] = n
						return err
					}
				}
				if combined != nil {
					combined.close()
				}
				wire[i] = src[k].Size
				return c.Download(ctx, k, rev, w)
			})
		})
	}
	tempDir := sdkTempDir(o.CacheDir)
	archives := func(ctx context.Context) error {
		extract := func(ctx context.Context, j pullJob, parent *os.Root) error {
			if slots != nil {
				if err := acquire(ctx); err != nil {
					return err
				}
				defer func() { <-slots }()
			}
			buf := copyBuffers.Get().(*[32 << 10]byte)
			defer copyBuffers.Put(buf)
			item := src[j.k]
			if j.file == nil {
				data, err := j.decode(buf[:item.Size])
				if err != nil {
					return err
				}
				if Hash(data) != item.Digest {
					return errors.New("download checksum mismatch")
				}
				return write(ctx, j.k, parent, data, nil)
			}
			r, e := j.file.Open()
			if e != nil {
				return e
			}
			defer r.Close()

			if item.Size >= 0 && item.Size < int64(len(buf)-bytes.MinRead) {
				// Validate small entries before opening a temporary file. Leave space
				// for ReadFrom to check the ZIP trailer without growing the buffer.
				data := bytes.NewBuffer(buf[:0])
				n, err := data.ReadFrom(io.LimitReader(r, item.Size+1))
				if err != nil {
					return err
				}
				if n != item.Size {
					return io.ErrUnexpectedEOF
				}
				if Hash(data.Bytes()) != item.Digest {
					return errors.New("download checksum mismatch")
				}
				return write(ctx, j.k, parent, data.Bytes(), nil)
			}
			return write(ctx, j.k, parent, nil, func(w io.Writer) error {
				_, e := io.CopyBuffer(w, io.LimitReader(r, item.Size+1), buf[:])
				return e
			})
		}
		siblings := func(ctx context.Context, jobs []pullJob) error {
			parent := root
			if d := filepath.Dir(relative(jobs[0].k)); stage == "" && d != "." {
				sub, err := root.OpenRoot(d)
				if err != nil {
					return err
				}
				defer sub.Close()
				parent = sub
			}
			for _, j := range jobs {
				if e := ctx.Err(); e != nil {
					return e
				}
				if e := extract(ctx, j, parent); e != nil {
					return e
				}
			}
			return nil

		}
		apply := func(ctx context.Context, jobs []pullJob) error {
			if stage == "" && len(jobs) >= 32 {
				ranges := siblingGroups(jobs, workers)
				return runWorkers(ctx, len(ranges), workers, func(ctx context.Context, i int) error {
					return siblings(ctx, ranges[i])
				})
			}
			return runWorkers(ctx, len(jobs), workers, func(ctx context.Context, i int) error {
				return extract(ctx, jobs[spread(i, len(jobs), workers)], root)
			})
		}
		receive := func(names []string) error {
			buf := zipBuffer{tempDir: tempDir}
			defer buf.close()
			var e error
			if full && !stageStream {
				e = c.Download(ctx, remote, rev, &buf)
			} else {
				s := Selection{Path: remote, Revision: rev, Paths: names}
				if stageStream || len(names) >= 128 && workers > 1 && len(direct) == 0 && stage == "" {
					n, used, err := c.streamSelection(ctx, s, stageStream, src, &buf, workers, siblings)
					if err != nil {
						return err
					}
					if used {
						plan.Sent += n
						for _, k := range names {
							delete(want, k)
						}
						return nil
					}
				} else {
					e = c.DownloadSelection(ctx, s, &buf)
				}
			}
			if e != nil {
				return e
			}
			plan.Sent += buf.n
			z, e := zip.NewReader(&buf, buf.n)
			if e != nil {
				return e
			}
			RegisterFastFlate(z)
			jobs := make([]pullJob, 0, len(z.File))
			for _, v := range z.File {
				if v.Mode().IsDir() || v.Mode()&fs.ModeSymlink != 0 {
					continue
				}
				if !v.Mode().IsRegular() || !Valid("/"+v.Name) {
					return Invalid
				}
				k := path.Join(remote, v.Name)
				changed, expected := want[k]
				if !expected || v.UncompressedSize64 != uint64(src[k].Size) {
					return Invalid
				}
				delete(want, k)
				if changed {
					jobs = append(jobs, pullJob{k: k, file: v})
				}
			}
			return apply(ctx, jobs)
		}
		if stageStream {
			names := make([]string, 0, len(want))
			for k := range want {
				names = append(names, k)
			}
			slices.Sort(names)
			if err := receive(names); err != nil {
				return err
			}
		} else if full {
			if err := receive(nil); err != nil {
				return err
			}
		} else {
			names := make([]string, 0, len(want))
			for k := range want {
				names = append(names, k)
			}
			slices.Sort(names)
			for len(names) > 0 {
				size, n := 0, 0
				for n < len(names) && n < MaxEntries && size+len(names[n]) <= 1<<20 {
					size += len(names[n])
					n++
				}
				if n == 0 {
					return Invalid
				}
				if err := receive(names[:n]); err != nil {
					return err
				}
				names = names[n:]
			}
		}
		if len(want) > 0 {
			return io.ErrUnexpectedEOF
		}
		return nil
	}
	if workers > 1 && len(direct) > 0 && len(want) > 0 {
		// Reserve one slot for each ZIP request. During extraction both
		// paths share the worker limit, even if the direct requests finish.
		slots = make(chan struct{}, workers)
		group, child := errgroup.WithContext(ctx)
		group.Go(func() error { return blobs(child, workers-1) })
		group.Go(func() error { return archives(child) })
		err = group.Wait()
	} else if err = blobs(ctx, workers); err == nil && len(want) > 0 {
		err = archives(ctx)
	}
	if err != nil {
		return err
	}
	if casStored.Load() {
		casPrune(o.CacheDir, casLimit(o.CASMaxBytes))
	}
	for _, n := range wire {
		plan.Sent += n
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	for i := len(remove) - 1; i >= 0; i-- {
		k := remove[i]
		if aliases[k] != "" {
			continue
		}
		if k == remote {
			return Invalid
		}
		if stage != "" {
			err = os.Remove(filepath.Join(dir, relative(k)))
		} else {
			err = root.Remove(relative(k))
		}
		if err != nil {
			return err
		}
	}
	// Materialize validated relative symlinks last, after all directories and files exist.
	for _, k := range wantSymlinks {
		rel := relative(k)
		target := filepath.FromSlash(src[k].Symlink)
		dst := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return err
		}
		if stage == "" {
			if err := verifyNoSymlinkParents(dir, rel); err != nil {
				return err
			}
		}
		if stage == "" && o.NoClobber {
			if err := root.Symlink(target, rel); err != nil {
				return err
			}
		} else if stage == "" {
			tmpLink := filepath.Join(filepath.Dir(dst), ".packfs-lnk-"+Token())
			if err := os.Symlink(target, tmpLink); err != nil {
				return err
			}
			if err := os.Rename(tmpLink, dst); err != nil {
				_ = os.Remove(tmpLink)
				return err
			}
		} else {
			if err := os.Symlink(target, dst); err != nil {
				return err
			}
		}
		if o.CacheDir != "" {
			if info, stErr := os.Lstat(dst); stErr == nil {
				cache[k].modified = info.ModTime().UnixNano()
				cache[k].identity = identity(info)
			}
		}
	}
	if stage != "" {
		if err = os.Chmod(stage, 0755); err != nil {
			return err
		}
		if err = os.Rename(stage, local); err != nil {
			return err
		}
		stage = ""
	}
	return nil
}
