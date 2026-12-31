package packfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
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
	Symlink        string
	Parts          []string
}

func sdkTempDir(cacheDir string) string {
	if d := os.Getenv("PACKFS_TMPDIR"); d != "" {
		return d
	}
	if cacheDir != "" {
		d := filepath.Join(cacheDir, "tmp")
		if os.MkdirAll(d, 0700) == nil {
			return d
		}
	}
	return ""
}

type diskIndex struct {
	VerifiedSources bool
	Local           map[string]stamp
	Remote          Listing
}

const (
	indexMagic = "PKIX1"
	maxEntries = MaxFiles + MaxDirectories + 64
)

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
	prefix := c.prefix
	return filepath.Join(dir, Hash([]byte(strings.Join([]string{"index2", prefix, c.root, a, remote}, "\x00"))))
}

func appendStr(dst []byte, s string) []byte {
	dst = binary.AppendUvarint(dst, uint64(len(s)))
	return append(dst, s...)
}

func readStr(src []byte) (string, []byte, bool) {
	n, k := binary.Uvarint(src)
	if k <= 0 || n > uint64(len(src)-k) {
		return "", nil, false
	}
	return string(src[k : k+int(n)]), src[k+int(n):], true
}

func readUvarint(src []byte) (uint64, []byte, bool) {
	v, k := binary.Uvarint(src)
	if k <= 0 {
		return 0, nil, false
	}
	return v, src[k:], true
}

func readVarint(src []byte) (int64, []byte, bool) {
	v, k := binary.Varint(src)
	if k <= 0 {
		return 0, nil, false
	}
	return v, src[k:], true
}

func encodeDiskIndex(v *diskIndex) []byte {
	est := 64 + len(v.Local)*160 + len(v.Remote.Files)*120
	dst := make([]byte, 0, est)
	dst = append(dst, indexMagic...)
	var flags byte
	if v.VerifiedSources {
		flags = 1
	}
	dst = append(dst, flags)

	dst = binary.AppendUvarint(dst, uint64(len(v.Local)))
	for k, st := range v.Local {
		dst = appendStr(dst, k)
		dst = binary.AppendVarint(dst, st.PartSize)
		if st.Checksum != nil {
			dst = append(dst, 1)
			dst = binary.LittleEndian.AppendUint32(dst, *st.Checksum)
		} else {
			dst = append(dst, 0)
		}
		dst = binary.AppendVarint(dst, st.Size)
		dst = binary.AppendVarint(dst, st.Modified)
		for _, id := range st.Identity {
			dst = binary.LittleEndian.AppendUint64(dst, id)
		}
		dst = appendStr(dst, st.Digest)
		dst = appendStr(dst, st.Symlink)
		dst = binary.AppendUvarint(dst, uint64(len(st.Parts)))
		for _, p := range st.Parts {
			dst = appendStr(dst, p)
		}
	}

	dst = appendStr(dst, v.Remote.Revision)
	dst = appendStr(dst, v.Remote.Next)
	dst = binary.AppendUvarint(dst, uint64(len(v.Remote.Files)))
	for _, f := range v.Remote.Files {
		dst = appendStr(dst, f.Path)
		var ff byte
		if f.Directory {
			ff |= 1
		}
		if f.Executable {
			ff |= 2
		}
		dst = append(dst, ff)
		dst = binary.AppendVarint(dst, f.Size)
		dst = appendStr(dst, f.Digest)
		dst = appendStr(dst, f.Symlink)
		dst = appendStr(dst, f.Verification)
	}
	return dst
}

func decodeDiskIndex(src []byte, out *diskIndex) bool {
	if len(src) < len(indexMagic)+1 || string(src[:len(indexMagic)]) != indexMagic {
		return false
	}
	src = src[len(indexMagic):]
	flags := src[0]
	if flags > 1 {
		return false
	}
	src = src[1:]
	var res diskIndex
	res.VerifiedSources = flags == 1

	localCount, src, ok := readUvarint(src)
	if !ok || localCount > maxEntries {
		return false
	}
	res.Local = make(map[string]stamp, min(localCount, 1<<18))
	for range localCount {
		var k string
		var st stamp
		var hasCRC byte
		var partCount uint64
		if k, src, ok = readStr(src); !ok {
			return false
		}
		if st.PartSize, src, ok = readVarint(src); !ok {
			return false
		}
		if len(src) < 1 {
			return false
		}
		hasCRC, src = src[0], src[1:]
		if hasCRC == 1 {
			if len(src) < 4 {
				return false
			}
			crc := binary.LittleEndian.Uint32(src[:4])
			st.Checksum = &crc
			src = src[4:]
		} else if hasCRC != 0 {
			return false
		}
		if st.Size, src, ok = readVarint(src); !ok {
			return false
		}
		if st.Modified, src, ok = readVarint(src); !ok {
			return false
		}
		if len(src) < 40 {
			return false
		}
		for j := range st.Identity {
			st.Identity[j] = binary.LittleEndian.Uint64(src[j*8 : j*8+8])
		}
		src = src[40:]
		if st.Digest, src, ok = readStr(src); !ok {
			return false
		}
		if st.Symlink, src, ok = readStr(src); !ok {
			return false
		}
		if partCount, src, ok = readUvarint(src); !ok || partCount > MaxParts {
			return false
		}
		if partCount > 0 {
			st.Parts = make([]string, partCount)
			for j := range partCount {
				if st.Parts[j], src, ok = readStr(src); !ok {
					return false
				}
			}
		}
		res.Local[k] = st
	}

	if res.Remote.Revision, src, ok = readStr(src); !ok {
		return false
	}
	if res.Remote.Next, src, ok = readStr(src); !ok {
		return false
	}
	fileCount, src, ok := readUvarint(src)
	if !ok || fileCount > maxEntries {
		return false
	}
	res.Remote.Files = make([]File, fileCount)
	for i := range fileCount {
		var f File
		var ff byte
		if f.Path, src, ok = readStr(src); !ok {
			return false
		}
		if len(src) < 1 {
			return false
		}
		ff, src = src[0], src[1:]
		if ff > 3 {
			return false
		}
		f.Directory = ff&1 != 0
		f.Executable = ff&2 != 0
		if f.Size, src, ok = readVarint(src); !ok {
			return false
		}
		if f.Digest, src, ok = readStr(src); !ok {
			return false
		}
		if f.Symlink, src, ok = readStr(src); !ok {
			return false
		}
		if f.Verification, src, ok = readStr(src); !ok {
			return false
		}
		res.Remote.Files[i] = f
	}
	if len(src) != 0 {
		return false
	}
	*out = res
	return true
}

func writeAtomicWithDigest(name string, payload []byte) error {
	d := filepath.Dir(name)
	if e := os.MkdirAll(d, 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(d, ".packfs-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	sum := sha256.Sum256(payload)
	if _, e = f.Write(sum[:]); e == nil {
		_, e = f.Write(payload)
	}
	if err := f.Close(); e == nil {
		e = err
	}
	if e != nil {
		return e
	}
	return os.Rename(f.Name(), name)
}

func readVerifiedPayload(name string) ([]byte, bool) {
	b, e := os.ReadFile(name)
	if e != nil || len(b) < sha256.Size {
		return nil, false
	}
	sum := sha256.Sum256(b[sha256.Size:])
	if !bytes.Equal(sum[:], b[:sha256.Size]) {
		return nil, false
	}
	return b[sha256.Size:], true
}

func saveLocal(name string, v *diskIndex) error {
	return writeAtomicWithDigest(name, encodeDiskIndex(v))
}

func readLocal(name string, v *diskIndex) bool {
	payload, ok := readVerifiedPayload(name)
	return ok && decodeDiskIndex(payload, v)
}

func saveJSONFile(name string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	return writeAtomicWithDigest(name, b)
}

func readJSONFile(name string, v any) bool {
	payload, ok := readVerifiedPayload(name)
	return ok && json.Unmarshal(payload, v) == nil
}

// An ordinary cached push can inspect local files while the server reads
// the head. A strict cached edit can check the base at publication.
// Filters run in order and can track excluded paths, so keep them serial.
func (c *Client) inventory(ctx context.Context, local, remote string, o *Options) (Listing, map[string]*item, int, error) {
	list := func(ctx context.Context, p, rev, cursor string, limit int) (Listing, error) {
		return c.syncPage(ctx, p, rev, cursor, limit, o)
	}
	var state diskIndex
	if o.CacheDir == "" || o.Verify || !readLocal(c.localKey(o.CacheDir, local, remote), &state) {
		listing, err := walk(ctx, remote, o.Revision, list)
		return listing, nil, 0, err
	}
	o.previous = state.Local
	if !validID(state.Remote.Revision) || o.ReuseFiles && !state.VerifiedSources {
		listing, err := walk(ctx, remote, o.Revision, list)
		return listing, nil, 0, err
	}
	// This listing describes the caller's exact base, not the current head.
	// A conditional PATCH checks it atomically. A no-op or a ticket still
	// needs a fresh head check before success or any staged upload.
	if !o.Pull && !o.DryRun && !o.Overwrite && !o.NoClobber && !o.ChunkFiles && !o.ReuseFiles &&
		o.Token == "" && o.pending == nil && o.Prepared == nil && o.Exclude == nil &&
		o.Base == state.Remote.Revision && state.Remote.Next == "" && len(state.Remote.Files) > 0 {
		o.checkBase = true
		o.previousRevision = o.Base
		return state.Remote, nil, 0, nil
	}
	var items map[string]*item
	var skipped int
	var scanErr error
	var scan sync.WaitGroup
	// On pull the checkout could move while Changes waits for storage.
	// Inspect it after that response so an absent root gets a full tree.
	if !o.Pull && o.Prepared == nil && o.Exclude == nil && o.Base == "" {
		opts := *o
		scan.Go(func() { items, skipped, scanErr = inspectSized(ctx, local, remote, opts, len(state.Remote.Files)) })
	}
	d, err := c.checkoutChanges(ctx, remote, state.Remote, o)
	scan.Wait()
	if err != nil {
		if !missing(err) {
			return Listing{}, nil, skipped, err
		}
		listing, err := walk(ctx, remote, o.Revision, list)
		if err != nil {
			return Listing{}, nil, skipped, err
		}
		return listing, items, skipped, scanErr
	}
	// Changes must describe the whole transition to the requested revision.
	// Applying a partial response could turn a missing row into a deletion.
	if !matchesRevision(o.Revision, d.Revision) || d.Revision == "0" || d.Next != "" ||
		d.Revision == state.Remote.Revision && (len(d.Files) != 0 || len(d.Removed) != 0) {
		return Listing{}, nil, skipped, Invalid
	}
	o.previousRevision = state.Remote.Revision
	if d.Revision == state.Remote.Revision && len(d.Files) == 0 && len(d.Removed) == 0 {
		return state.Remote, items, skipped, scanErr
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
	return Listing{Revision: d.Revision, Files: slices.Collect(maps.Values(files))}, items, skipped, scanErr
}
func (c *Client) remember(local, remote string, o Options, items map[string]*item, listing Listing) {
	if o.CacheDir == "" || o.DryRun {
		return
	}
	state := diskIndex{VerifiedSources: true, Remote: listing, Local: make(map[string]stamp, len(items))}
	for k, v := range items {
		if !v.Directory {
			state.Local[k] = stamp{v.partSize, v.checksum, v.Size, v.modified, v.identity, v.Digest, v.Symlink, v.partHashes}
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
	Skipped       int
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
	// A prepared inventory must work with either transfer mode at publish time.
	o.ChunkFiles = false
	items, skipped, e := inspect(ctx, local, remote, o)
	if e != nil {
		return nil, e
	}
	if key != "" {
		(&Client{prefix: "prepare"}).remember(local, remote, o, items, Listing{})
	}
	inv := &Inventory{local: local, remote: remote, items: items, Skipped: skipped}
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
func racyGuardWindow(modified int64, id [5]uint64) time.Duration {
	if modified%1_000_000_000 != 0 || id[3] != 0 {
		return 50 * time.Millisecond
	}
	return 2 * time.Second
}

func reuseStamp(v *item, st os.FileInfo, prior stamp, parts bool) bool {
	v.modified = st.ModTime().UnixNano()
	v.identity = identity(st)
	if prior.Digest == "" || prior.Symlink != v.Symlink || prior.Size != v.Size || prior.Modified != v.modified || v.identity != prior.Identity || time.Since(st.ModTime()) < racyGuardWindow(v.modified, v.identity) {
		return false
	}
	if parts && v.Size > v.partSize && (prior.PartSize != v.partSize || prior.Checksum == nil || int64(len(prior.Parts)) != (v.Size+v.partSize-1)/v.partSize) {
		return false
	}
	v.Digest = prior.Digest
	if v.Size > v.partSize && prior.PartSize == v.partSize {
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
		if !ok || old.PartSize != v.partSize || old.Symlink != v.Symlink || old.Size != v.Size || old.Modified != v.modified || old.Identity != v.identity || old.Digest != v.Digest || !slices.Equal(old.Parts, v.partHashes) || (old.Checksum == nil) != (v.checksum == nil) || old.Checksum != nil && *old.Checksum != *v.checksum {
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
