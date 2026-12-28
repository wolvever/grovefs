package packfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
)

// A disposable index, scoped to the local directory and logical remote prefix.
type stamp struct {
	PartSize       int64
	Checksum       *uint32
	Size, Modified int64
	Identity       [5]uint64
	Digest         string
	Parts          []string
}

// All files from one OS normally share one stat layout. Cache the field
// offsets instead of resolving five field names for every inspected file.
var layouts sync.Map

func statFields(t reflect.Type) [5]int {
	if cached, ok := layouts.Load(t); ok {
		return cached.([5]int)
	}
	var fields [5]int
	for i, name := range []string{"Dev", "Ino", "Ctim", "Ctimespec", "CreationTime"} {
		if f, ok := t.FieldByName(name); ok && len(f.Index) == 1 {
			fields[i] = f.Index[0] + 1
		}
	}
	layouts.Store(t, fields)
	return fields
}

func identity(info os.FileInfo) (out [5]uint64) {
	v := reflect.Indirect(reflect.ValueOf(info.Sys()))
	if !v.IsValid() || v.Kind() != reflect.Struct {
		return
	}
	for i, pos := range statFields(v.Type()) {
		if pos == 0 {
			continue
		}
		f := v.Field(pos - 1)
		if f.Kind() == reflect.Struct && f.NumField() >= 2 {
			a, b := f.Field(0), f.Field(1)
			if a.CanInt() && b.CanInt() {
				out[2], out[3] = uint64(a.Int()), uint64(b.Int())
			}
			if a.CanUint() && b.CanUint() {
				out[4] = a.Uint() | (b.Uint() << 32)
			}
		} else if f.CanUint() {
			out[i] = f.Uint()
		}
	}
	return
}

type diskIndex struct {
	VerifiedSources bool
	Local           map[string]stamp
	Remote          Listing
}

func DefaultCacheDir() string {
	if d := os.Getenv("PACKFS_CACHE_DIR"); d != "" {
		return d
	}
	if d, e := os.UserCacheDir(); e == nil {
		return filepath.Join(d, "packfs")
	}
	return ""
}
func safeCache(dir, local string) string {
	if dir == "" {
		return ""
	}
	a, e := filepath.Abs(local)
	if e != nil {
		return ""
	}
	b, e := filepath.Abs(dir)
	if e != nil {
		return ""
	}
	if r, e := filepath.Rel(a, b); e == nil && (r == "." || filepath.IsLocal(r)) {
		return ""
	}
	return b
}
func (c *Client) localKey(dir, local, remote string) string {
	a, _ := filepath.Abs(local)
	return filepath.Join(dir, Hash([]byte(strings.Join([]string{"index1", c.prefix, c.root, a, remote}, "\x00"))))
}
func saveLocal(name string, v any) error {
	var buf bytes.Buffer
	if e := gob.NewEncoder(&buf).Encode(v); e != nil {
		return e
	}
	d := filepath.Dir(name)
	if e := os.MkdirAll(d, 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(d, ".packfs-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	sum := sha256.Sum256(buf.Bytes())
	if _, e = f.Write(sum[:]); e == nil {
		_, e = buf.WriteTo(f)
	}
	if err := f.Close(); e == nil {
		e = err
	}
	if e != nil {
		return e
	}
	return os.Rename(f.Name(), name)
}
func readLocal(name string, v any) bool {
	b, e := os.ReadFile(name)
	if e != nil || len(b) < 32 {
		return false
	}
	sum := sha256.Sum256(b[32:])
	return bytes.Equal(sum[:], b[:32]) && gob.NewDecoder(bytes.NewReader(b[32:])).Decode(v) == nil
}

// An ordinary cached push can inspect local files while the server reads
// the head. Wait for a base check before scanning a conditional push.
// Filters run in order and can track excluded paths, so keep them serial.
func (c *Client) inventory(ctx context.Context, local, remote string, o *Options) (Listing, map[string]*item, error) {
	var state diskIndex
	if o.CacheDir == "" || o.Verify || !readLocal(c.localKey(o.CacheDir, local, remote), &state) {
		listing, err := c.Walk(ctx, remote, o.Revision)
		return listing, nil, err
	}
	o.previous = state.Local
	if !validID(state.Remote.Revision) || o.ReuseFiles && !state.VerifiedSources {
		listing, err := c.Walk(ctx, remote, o.Revision)
		return listing, nil, err
	}
	var items map[string]*item
	var scanErr error
	var scan sync.WaitGroup
	if !o.Pull && o.Prepared == nil && o.Exclude == nil && o.Base == "" {
		opts := *o
		scan.Go(func() { items, scanErr = inspect(ctx, local, remote, opts) })
	}
	d, err := c.Changes(ctx, remote, state.Remote.Revision, o.Revision)
	scan.Wait()
	if err != nil {
		if !missing(err) {
			return Listing{}, nil, err
		}
		listing, err := c.Walk(ctx, remote, o.Revision)
		if err != nil {
			return Listing{}, nil, err
		}
		return listing, items, scanErr
	}
	o.previousRevision = state.Remote.Revision
	if d.Revision == state.Remote.Revision && len(d.Files) == 0 && len(d.Removed) == 0 {
		return state.Remote, items, scanErr
	}
	files := make(map[string]File, len(state.Remote.Files))
	for _, f := range state.Remote.Files {
		files[f.Path] = f
	}
	for _, p := range d.Removed {
		delete(files, p)
	}
	for _, f := range d.Files {
		if f.Path != remote {
			files[f.Path] = f
		}
	}
	return Listing{Revision: d.Revision, Files: slices.Collect(maps.Values(files))}, items, scanErr
}
func (c *Client) remember(local, remote string, o Options, items map[string]*item, listing Listing) {
	if o.CacheDir == "" || o.DryRun {
		return
	}
	state := diskIndex{VerifiedSources: true, Remote: listing, Local: make(map[string]stamp, len(items))}
	for k, v := range items {
		if !v.Directory {
			state.Local[k] = stamp{v.partSize, v.checksum, v.Size, v.modified, v.identity, v.Digest, v.partHashes}
		}
	}
	_ = saveLocal(c.localKey(o.CacheDir, local, remote), &state)
}

// Inventory binds workflow identity and upload to the same hashed inputs.
type Inventory struct {
	local, remote string
	items         map[string]*item
	Digest        string
	Files         int
}

func Prepare(ctx context.Context, local, remote string, o Options) (*Inventory, error) {
	if !Valid(remote) || local == "" || o.Pull || o.DryRun {
		return nil, Invalid
	}
	o.CacheDir = safeCache(o.CacheDir, local)
	var key string
	if o.CacheDir != "" {
		key = (&Client{prefix: "prepare"}).localKey(o.CacheDir, local, remote)
		if !o.Verify {
			var state diskIndex
			if readLocal(key, &state) {
				o.previous = state.Local
			}
		}
	}
	items, e := inspect(ctx, local, remote, o)
	if e != nil {
		return nil, e
	}
	if key != "" {
		(&Client{prefix: "prepare"}).remember(local, remote, o, items, Listing{})
	}
	inv := &Inventory{local: local, remote: remote, items: items}
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, name := range slices.Sorted(maps.Keys(items)) {
		v := items[name]
		if !v.Directory {
			inv.Files++
		}
		if e := enc.Encode(v.File); e != nil {
			return nil, e
		}
	}
	inv.Digest = hex.EncodeToString(h.Sum(nil))
	return inv, nil
}
func reuseStamp(v *item, st os.FileInfo, prior stamp, parts bool) bool {
	v.modified = st.ModTime().UnixNano()
	v.identity = identity(st)
	if prior.Digest == "" || prior.Size != v.Size || prior.Modified != v.modified || v.identity != prior.Identity || time.Since(st.ModTime()) < 2*time.Second {
		return false
	}
	if parts && v.Size > v.partSize && (prior.PartSize != v.partSize || prior.Checksum == nil || int64(len(prior.Parts)) != (v.Size+v.partSize-1)/v.partSize) {
		return false
	}
	v.Digest = prior.Digest
	if v.Size > v.partSize {
		v.partHashes = prior.Parts
		v.checksum = prior.Checksum
	}
	return true
}

// A matched revision alone is insufficient. A local touch or a changed
// selection may require a new stamp even when the content is identical.
func sameIndex(o Options, items map[string]*item, listing Listing) bool {
	if o.previous == nil || listing.Revision != o.previousRevision || o.Verify {
		return false
	}
	files := 0
	for k, v := range items {
		if v.Directory {
			continue
		}
		files++
		old, ok := o.previous[k]
		if !ok || old.PartSize != v.partSize || old.Size != v.Size || old.Modified != v.modified || old.Identity != v.identity || old.Digest != v.Digest || !slices.Equal(old.Parts, v.partHashes) || (old.Checksum == nil) != (v.checksum == nil) || old.Checksum != nil && *old.Checksum != *v.checksum {
			return false
		}
	}
	return files == len(o.previous)
}

// A warm scan owns these items. Check both membership and metadata before
// skipping the remote map, including duplicate paths and empty directories.
func cachedMatch(o Options, items map[string]*item, remote string, listing Listing) bool {
	if items == nil || o.Overwrite || o.NoClobber || o.previousRevision == "" ||
		listing.Revision != o.previousRevision || len(items) != len(listing.Files)+1 {
		return false
	}
	if root := items[remote]; root == nil || !root.Directory {
		return false
	}
	for _, f := range listing.Files {
		v := items[f.Path]
		if v == nil || v.matched || f.Path == remote {
			return false
		}
		f.Verification = v.Verification
		if f != v.File {
			return false
		}
		v.matched = true
	}
	return sameIndex(o, items, listing)
}
