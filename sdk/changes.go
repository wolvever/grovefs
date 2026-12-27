package packfs

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// SyncChanges publishes a batch of known regular-file edits at a fixed base.
// Reconcile directory events, deletes and uncertain event histories with Sync.
func (c *Client) SyncChanges(ctx context.Context, local, remote string, names []string, o Options) (Plan, error) {
	p := Plan{Revision: o.Base}
	if !Valid(remote) || local == "" || (!validID(o.Base) && o.Base != "0") || o.Pull || o.NoClobber || o.Overwrite || o.Revision != "" {
		return p, Invalid
	}
	o.CacheDir = safeCache(o.CacheDir, local)
	src := map[string]item{}
	var changed []string
	for _, name := range names {
		if e := ctx.Err(); e != nil {
			return p, e
		}
		if !Valid("/"+name) || !filepath.IsLocal(filepath.FromSlash(name)) {
			return p, Invalid
		}
		key := path.Join(remote, name)
		if _, ok := src[key]; ok {
			continue
		}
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
				return p, e
			}
			if st.Mode()&os.ModeSymlink != 0 {
				return p, Invalid
			}
		}
		if skip {
			continue
		}
		v := item{File: File{Path: key}, local: file}
		if e := v.inspectFile(!o.DryRun, stamp{}); e != nil {
			return p, e
		}
		src[key] = v
		changed = append(changed, key)
		p.Bytes += v.Size
	}
	if len(changed) == 0 {
		return p, nil
	}
	slices.Sort(changed)
	p.Added = len(changed)
	return c.push(ctx, local, remote, o, src, changed, nil, p)
}
