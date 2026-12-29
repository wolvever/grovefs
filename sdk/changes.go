package packfs

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
)

// SyncChanges publishes a batch of known file or symlink edits at a fixed base.
// With Delete, a missing leaf deletes only a non-directory entry confirmed at Base.
// Directory events and missing parents require reconciliation with Sync.
func (c *Client) SyncChanges(ctx context.Context, local, remote string, names []string, o Options) (Plan, error) {
	p := Plan{Revision: o.Base}
	if !Valid(remote) || local == "" || (!validID(o.Base) && o.Base != "0") || o.Pull || o.NoClobber || o.Overwrite || o.Revision != "" {
		return p, Invalid
	}
	if o.Delete {
		st, err := os.Lstat(local)
		if err != nil {
			return p, err
		}
		if !st.IsDir() {
			return p, Invalid
		}
	}
	o.CacheDir = safeCache(o.CacheDir, local)
	var state diskIndex
	var cacheKey string
	hasCache := false
	if o.CacheDir != "" && !o.Verify {
		cacheKey = c.localKey(o.CacheDir, local, remote)
		hasCache = readLocal(cacheKey, &state) && state.Remote.Revision == o.Base && state.Local != nil
	}

	// Once one edit differs, the batch needs publication. Compute later
	// small-file digests during packing unless reuse needs them earlier.
	o.chunkCandidate = true
	var planned atomic.Int64
	knownChanged := false
	canDefer := !o.Verify && !o.DryRun && !o.ReuseFiles && len(names) > 1 &&
		(runtime.GOOS == "linux" || runtime.GOOS == "darwin")
	src := make(map[string]*item, min(len(names), MaxEntries))
	var changed, removed []string
	seen := make(map[string]bool, min(len(names), MaxEntries))
	var candidates []string
	for _, name := range names {
		if e := ctx.Err(); e != nil {
			return p, e
		}
		if !Valid("/"+name) || !filepath.IsLocal(filepath.FromSlash(name)) {
			return p, Invalid
		}
		key := path.Join(remote, name)
		if seen[key] {
			continue
		}
		seen[key] = true
		file := local
		rel := ""
		skip := false
		var leaf os.FileInfo
		for component := range strings.SplitSeq(name, "/") {
			rel = path.Join(rel, component)
			if o.Exclude != nil && o.Exclude(rel) {
				skip = true
				break
			}
			file = filepath.Join(file, component)
			st, e := os.Lstat(file)
			if e != nil {
				if !o.Delete || rel != name || !errors.Is(e, os.ErrNotExist) {
					return p, e
				}
				if o.Base != "0" {
					candidates = append(candidates, key)
				}
				skip = true
				break
			}
			if rel != name {
				if st.Mode()&os.ModeSymlink != 0 {
					return p, Invalid
				}
				continue
			}
			if st.IsDir() {
				return p, os.ErrNotExist
			}
			if st.Mode()&os.ModeSymlink != 0 {
				target, linkErr := os.Readlink(file)
				if linkErr != nil {
					return p, linkErr
				}
				target = filepath.ToSlash(target)
				if SafeSymlink(remote, key, target) {
					v := item{
						File:     File{Path: key, Symlink: target, Digest: Hash([]byte(target))},
						modified: st.ModTime().UnixNano(),
						identity: identity(st),
						local:    file,
					}
					src[key] = &v
					changed = append(changed, key)
				} else {
					p.Skipped++
				}
				skip = true
				break
			}
			if !st.Mode().IsRegular() {
				p.Skipped++
				skip = true
				break
			}
			leaf = st
		}
		if skip {
			continue
		}
		var prior stamp
		if hasCache {
			prior = state.Local[key]
		}
		v := item{File: File{Path: key}, local: file}
		// A named change overrides cached timestamps. Some filesystems can
		// preserve both modification time and size on an in-place rewrite.
		if e := v.inspectRegular(ctx, leaf, &o, stamp{}, &planned); e != nil {
			return p, e
		}
		v.checkSource = v.Digest == ""
		src[key] = &v
		changed = append(changed, key)
		p.Bytes += v.Size
		if v.Digest != "" && v.Digest != prior.Digest {
			knownChanged = prior.Digest != "" || knownChanged
			o.pipeline = canDefer
		}
	}
	if len(candidates) > 0 {
		var err error
		removed, err = c.removedFiles(ctx, remote, o.Base, candidates)
		if err != nil {
			return p, err
		}
	}
	if len(changed)+len(removed) == 0 {
		return p, nil
	}
	// A duplicate save can only be skipped at the current, strict base.
	// A stale writer must reach the original conflict or retry path.
	checkBase := len(removed) == 0 && !o.Paths && o.Base != "0" && !o.DryRun
	singleCapture := o.pending != nil && len(changed) == 1
	if checkBase && (singleCapture || hasCache && !knownChanged && state.matchesChanges(src)) {
		old, rev, e := c.StatWithRevision(ctx, changed[0])
		if e == nil && rev == o.Base && old == src[changed[0]].File {
			p.Bytes = 0
			return p, nil
		}
		if e != nil && !missing(e) {
			return p, e
		}
	}
	slices.Sort(changed)
	slices.Sort(removed)
	p.Removed = len(removed)
	p.Added = len(changed)
	res, err := c.push(ctx, local, remote, o, src, changed, removed, p)
	if err == nil && !o.DryRun && hasCache && !o.Paths {
		// Keep unchanged rows in place. Rebuilding a second full path map
		// and collecting its values dominates small edits on a large tree.
		clear(seen)
		for _, k := range removed {
			seen[k] = true
			delete(state.Local, k)
		}
		// The server creates missing ancestors for a new leaf. Retain them
		// in the listing so the next pull or delete sees the same tree.
		parents := make(map[string]bool)
		for _, k := range changed {
			for dir := path.Dir(k); dir != remote && dir != "/" && !parents[dir]; dir = path.Dir(dir) {
				parents[dir] = true
			}
		}
		files := slices.DeleteFunc(state.Remote.Files, func(f File) bool {
			if f.Directory {
				delete(parents, f.Path)
			}
			return seen[f.Path] || src[f.Path] != nil
		})
		for dir := range parents {
			files = append(files, File{Path: dir, Directory: true})
		}
		for _, k := range changed {
			v := src[k]
			f := v.File
			if len(v.partHashes) > 1 || v.chunkUpload(&o) {
				f.Verification = "unknown"
			}
			files = append(files, f)
			state.Local[k] = stamp{v.partSize, v.checksum, v.Size, v.modified, v.identity, v.Digest, v.Symlink, v.partHashes}
		}
		state.Remote = Listing{Revision: res.Revision, Files: files}
		_ = saveLocal(cacheKey, &state)
	}
	return res, err
}

// Only complete, verified rows from the same revision can suppress a
// batch. In particular, a multipart writer can supply an unverified hash.
func (s *diskIndex) matchesChanges(src map[string]*item) bool {
	if !s.VerifiedSources || s.Remote.Next != "" {
		return false
	}
	matched := 0
	for _, f := range s.Remote.Files {
		v := src[f.Path]
		if v == nil {
			continue
		}
		if v.matched || v.File != f {
			return false
		}
		v.matched = true
		matched++
	}
	return matched == len(src)
}

// A watcher can report a missing directory as a leaf. Never translate
// that into a recursive delete. Bound listing work for sparse batches.
func (c *Client) removedFiles(ctx context.Context, remote, base string, names []string) ([]string, error) {
	var listed map[string]bool
	var last string
	checked, complete := false, false
	if len(names) >= 16 {
		page, err := c.List(ctx, remote, base, "", min(10000, 2*len(names)))
		if err != nil && !missing(err) {
			return nil, err
		}
		if err == nil {
			checked, complete = true, page.Next == ""
			listed = make(map[string]bool, len(page.Files))
			for _, f := range page.Files {
				listed[f.Path] = f.Directory
				last = f.Path
			}
		}
	}
	out := names[:0]
	for _, key := range names {
		if complete || key <= last {
			dir, ok := listed[key]
			if !ok {
				continue
			}
			if dir {
				return nil, os.ErrNotExist
			}
		} else {
			old, err := c.Stat(ctx, key, base)
			if missing(err) {
				// A missing name and an expired revision both return 404.
				if !checked {
					if _, err := c.Revision(ctx, base); err != nil {
						return nil, err
					}
					checked = true
				}
				continue
			}
			if err != nil {
				return nil, err
			}
			if old.Directory || old.Path != key {
				return nil, os.ErrNotExist
			}
		}
		out = append(out, key)
	}
	return out, nil
}
