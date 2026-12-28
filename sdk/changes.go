package packfs

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// SyncChanges publishes a batch of known regular-file edits at a fixed base.
// With Delete, a missing leaf deletes only a regular file confirmed at Base.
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
			if st.IsDir() && rel == name {
				return p, os.ErrNotExist
			}
			if st.Mode()&os.ModeSymlink != 0 {
				return p, Invalid
			}
		}
		if skip {
			continue
		}
		v := item{File: File{Path: key}, local: file}
		if e := v.inspectFile(!o.DryRun, stamp{}, o.PartMiB, false); e != nil {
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
	return c.push(ctx, local, remote, o, src, changed, removed, p)
}
