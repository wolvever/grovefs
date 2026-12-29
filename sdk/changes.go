package packfs

import (
	"context"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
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

	src := map[string]*item{}
	var changed, removed []string
	seen := map[string]bool{}
	baseChecked := false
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
		for _, component := range strings.Split(name, "/") {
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
				// Do not turn an unknown directory removal into a recursive
				// delete. The base check also fences a concurrent replacement.
				if o.Base != "0" {
					old, statErr := c.Stat(ctx, key, o.Base)
					if missing(statErr) {
						// The same 404 also indicates an expired base. Do not
						// report a successful no-op on an unavailable revision.
						if !baseChecked {
							if _, err := c.Revision(ctx, o.Base); err != nil {
								return p, err
							}
							baseChecked = true
						}
						skip = true
						break
					}
					if statErr != nil {
						return p, statErr
					}
					if old.Directory || old.Path != key {
						return p, e
					}
					removed = append(removed, key)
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
		}
		if skip {
			continue
		}
		var prior stamp
		if hasCache {
			prior = state.Local[key]
		}
		v := item{File: File{Path: key}, local: file}
		if e := v.inspectFile(!o.DryRun, prior, o.PartMiB, false); e != nil {
			return p, e
		}
		src[key] = &v
		changed = append(changed, key)
		p.Bytes += v.Size
	}
	if len(changed)+len(removed) == 0 {
		return p, nil
	}
	slices.Sort(changed)
	slices.Sort(removed)
	p.Removed = len(removed)
	p.Added = len(changed)
	res, err := c.push(ctx, local, remote, o, src, changed, removed, p)
	if err == nil && !o.DryRun && hasCache && !o.Paths {
		remoteMap := make(map[string]File, len(state.Remote.Files)+len(changed))
		for _, f := range state.Remote.Files {
			remoteMap[f.Path] = f
		}
		for _, k := range removed {
			delete(remoteMap, k)
			delete(state.Local, k)
		}
		for _, k := range changed {
			v := src[k]
			f := v.File
			if len(v.partHashes) > 1 {
				f.Verification = "unknown"
			}
			remoteMap[k] = f
			state.Local[k] = stamp{v.partSize, v.checksum, v.Size, v.modified, v.identity, v.Digest, v.Symlink, v.partHashes}
		}
		state.Remote = Listing{Revision: res.Revision, Files: slices.Collect(maps.Values(remoteMap))}
		_ = saveLocal(cacheKey, &state)
	}
	return res, err
}
