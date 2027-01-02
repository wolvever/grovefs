package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
	"golang.org/x/sync/errgroup"
)

// This format versions the backup envelope independently of the stored
// records. Copy immutable objects verbatim, including grouped page ranges.
type backupManifest struct {
	Format  int               `json:"formatVersion"`
	Root    string            `json:"root"`
	Prefix  string            `json:"prefix,omitempty"`
	Base    string            `json:"baseManifestSHA256,omitempty"`
	Digests map[string]string `json:"sha256"`
}

const manifestName = "packfs.json"
const maxManifest = 64 << 20

func metadataKey(k string) bool {
	if objectID(k, "views/") || objectID(k, "pages/") || objectID(k, "history/") {
		return true
	}
	if rest, ok := strings.CutPrefix(k, "uploads/"); ok && blocked(k) {
		folder, id, ok := strings.Cut(rest, "/")
		return ok && revisionID(folder) && revisionID(strings.TrimSuffix(id, ".blocks"))
	}
	return false
}

// BackupMetadata writes a ZIP of the working root's retained metadata.
// Keep the corresponding payload objects separately. Discard output on error.
func (t Tree) BackupMetadata(ctx context.Context, dst io.Writer) error {
	return t.BackupMetadataSince(ctx, dst, nil)
}

// BackupMetadataSince writes only the head and retained metadata absent
// from one verified full backup. Each differential stands on that base alone.
func (t Tree) BackupMetadataSince(ctx context.Context, dst io.Writer, base *io.SectionReader) error {
	return t.BackupMetadataAt(ctx, dst, base, nil)
}

// BackupMetadataAt refuses a head change since Checkpoint, including a
// rollback between checking the previous archive and opening the next.
func (t Tree) BackupMetadataAt(ctx context.Context, dst io.Writer, base *io.SectionReader, expected *BackupCheckpoint) error {
	t.Cache = nil
	prior, _, err := t.fullBase(ctx, base, "")
	if err != nil {
		return err
	}
	raw, tag, digest, err := store.ReadHead(ctx, t.DB, t.Key("head"))
	if err != nil {
		return err
	}
	if expected != nil && (digest != expected.HeadDigest || prior.manifestSHA != expected.base) {
		return Conflict
	}
	h, err := decodeHead(raw)
	if err != nil {
		return err
	}
	// Keep small immutable records from this scan only. Reuse them after
	// both metadata validation and the authoritative listing succeed.
	source := t
	prior.Store = t.DB
	prior.capture = NewCache(4 << 20)
	source.DB = prior
	x := &Tx{Tree: &source, ctx: ctx, Head: h}
	live := retainedObjects{}
	if err = x.mark(live); err != nil {
		return err
	}
	// List the authoritative store even when a base supplies the metadata.
	target := Tx{Tree: &t, ctx: ctx}
	if err = target.inventory(live, nil); err != nil {
		return err
	}
	prefix, root := backupLocation(t.Root)
	m := backupManifest{Format: 2, Root: root, Prefix: prefix, Digests: make(map[string]string)}
	if base != nil {
		m.Format, m.Base = 3, prior.manifestSHA
	}
	z := zip.NewWriter(dst)
	hash := sha256.New()
	scratch := zipScratch.Get().(*[64 << 10]byte)
	defer zipScratch.Put(scratch)
	add := func(key string, r io.Reader) error {
		w, err := z.CreateHeader(&zip.FileHeader{Name: key, Method: zip.Store})
		if err != nil {
			return err
		}
		hash.Reset()
		if _, err = io.CopyBuffer(io.MultiWriter(w, hash), r, scratch[:]); err != nil {
			return err
		}
		sum := hex.EncodeToString(hash.Sum(scratch[:0]))
		if expected != nil && key != "head" {
			if old, ok := expected.digests[key]; ok && old != sum {
				return fmt.Errorf("retained metadata %q changed since the last backup: %w", key, errMetadata)
			}
		}
		m.Digests[key] = sum
		return nil
	}
	if err = add("head", bytes.NewReader(raw)); err != nil {
		return err
	}
	var keys []string
	for k := range live {
		if !metadataKey(k) {
			if blocked(k) {
				return errMetadata
			}
			continue
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if prior.objects == nil || prior.objects[t.Key(k)] == nil {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		key := t.Key(k)
		if data := prior.capture.residentBytes(key); data != nil {
			if err := add(k, bytes.NewReader(data)); err != nil {
				return err
			}
			continue
		}
		r, _, e := t.DB.Get(ctx, key, 0, -1)
		if e != nil {
			return e
		}
		err = add(k, r)
		closeErr := r.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	data := JSON(m)
	if len(data) > maxManifest {
		return errors.New("metadata backup manifest exceeds 64 MiB")
	}
	w, err := z.Create(manifestName)
	if err != nil {
		return err
	}
	if _, err = w.Write(data); err != nil {
		return err
	}
	if _, current, sum, err := store.ReadHead(ctx, t.DB, t.Key("head")); err != nil {
		return err
	} else if current != tag || sum != digest {
		return Conflict
	}
	return z.Close()
}

// Read metadata directly from stored ZIP members. The normal retained-tree
// validator sees exactly the backup, even if the live root has cached pages.
type backupReader struct {
	store.Store
	objects     map[string]*io.SectionReader
	manifestSHA string
	capture     *Cache
}

// Capture only complete successful reads. A large record still streams
// through without retaining a second copy of the object.
type backupCapture struct {
	io.ReadCloser
	ctx      context.Context
	cache    *Cache
	key      string
	data     []byte
	complete bool
}

func (r *backupCapture) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if r.cache != nil {
		if n > (64<<10)-len(r.data) || err != nil && err != io.EOF {
			r.cache, r.data = nil, nil
		} else {
			r.data = append(r.data, p[:n]...)
			r.complete = err == io.EOF
		}
	}
	return n, err
}

func (r *backupCapture) Close() error {
	err := r.ReadCloser.Close()
	if err == nil && r.complete && r.cache != nil {
		memo(r.cache, r.ctx, r.key, func() ([]byte, int, error) {
			return r.data, cap(r.data), nil
		})
	}
	return err
}

func (b backupReader) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	r := b.objects[key]
	if r == nil && b.capture != nil {
		body, tag, err := b.Store.Get(ctx, key, off, n)
		if err == nil && off == 0 && n < 0 {
			body = &backupCapture{ReadCloser: body, ctx: ctx, cache: b.capture, key: key}
		}
		return body, tag, err
	}
	if r == nil || off < 0 || off > r.Size() || n > r.Size()-off {
		return nil, "", errMetadata
	}
	if n < 0 {
		n = r.Size() - off
	}
	return io.NopCloser(io.NewSectionReader(r, off, n)), "", nil
}

// A ReaderAt can change after the ZIP members pass their initial check.
// Verify the exact head bytes used for rollback detection and publication.
func (b backupReader) head(ctx context.Context, key, digest string) (Head, error) {
	raw, _, err := store.Read(ctx, b, key)
	if err != nil {
		return Head{}, err
	}
	if api.Hash(raw) != digest {
		return Head{}, errMetadata
	}
	return decodeHead(raw)
}

func verifyObject(r io.Reader, digest string) error {
	// Section readers otherwise allocate a 32 KiB copy buffer per record.
	scratch := zipScratch.Get().(*[64 << 10]byte)
	defer zipScratch.Put(scratch)
	h := sha256.New()
	if _, err := io.CopyBuffer(h, r, scratch[:]); err != nil {
		return err
	}
	var actual [sha256.Size * 2]byte
	hex.Encode(actual[:], h.Sum(scratch[:0]))
	if string(actual[:]) != digest {
		return errMetadata
	}
	return nil
}

// A physical prefix can change during an offline move. The hash identifying
// the logical root must always match, even for an explicit relocation.
func backupLocation(key string) (string, string) {
	if pos := strings.LastIndexByte(key, '/'); pos > 0 && validDigest(key[pos+1:]) {
		return key[:pos], key[pos+1:]
	}
	return "", key
}

func ValidPrefix(prefix string) bool {
	return prefix != "" && !strings.HasPrefix(prefix, "/") && api.Valid("/"+prefix)
}

func (t Tree) fullBase(ctx context.Context, src *io.SectionReader, sourcePrefix string) (backupReader, backupManifest, error) {
	if src == nil {
		return backupReader{}, backupManifest{}, nil
	}
	return t.readBackup(ctx, src, src.Size(), sourcePrefix, "")
}

func (t Tree) readBackup(ctx context.Context, src io.ReaderAt, size int64, sourcePrefix, baseSHA string) (backupReader, backupManifest, error) {
	b := backupReader{Store: t.DB, objects: make(map[string]*io.SectionReader)}
	var m backupManifest
	z, err := zip.NewReader(src, size)
	if err != nil {
		return b, m, err
	}
	// Open the one manifest directly. Reader.Open builds and sorts a second
	// directory index for the whole archive.
	var manifest *zip.File
	for _, file := range z.File {
		if file.Name == manifestName {
			if manifest != nil {
				return b, m, errMetadata
			}
			manifest = file
		}
	}
	if manifest == nil {
		return b, m, errMetadata
	}
	f, err := manifest.Open()
	if err != nil {
		return b, m, err
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxManifest+1))
	closeErr := f.Close()
	if err != nil || closeErr != nil || len(raw) > maxManifest || json.Unmarshal(raw, &m) != nil || len(m.Digests)+1 != len(z.File) {
		return b, m, errMetadata
	}
	prefix, root := backupLocation(t.Root)
	if sourcePrefix != "" {
		if !ValidPrefix(sourcePrefix) || prefix == "" || sourcePrefix == prefix {
			return b, m, errMetadata
		}
		prefix = sourcePrefix
	}
	b.manifestSHA = api.Hash(raw)
	if m.Base != baseSHA {
		return b, m, errors.New("metadata backup requires its matching full base")
	}
	if baseSHA != "" {
		if m.Format != 3 {
			return b, m, errMetadata
		}
	} else if m.Format == 1 && m.Prefix == "" {
		m.Prefix, m.Root = backupLocation(m.Root)
	} else if m.Format != 2 {
		return b, m, errMetadata
	}
	if m.Root != root || m.Prefix != prefix {
		return b, m, errMetadata
	}
	for _, file := range z.File {
		if err = ctx.Err(); err != nil {
			return b, m, err
		}
		if file.Name == manifestName {
			continue
		}
		k := t.Key(file.Name)
		if file.Method != zip.Store || file.CompressedSize64 != file.UncompressedSize64 || b.objects[k] != nil || file.Name != "head" && !metadataKey(file.Name) {
			return b, m, errMetadata
		}
		offset, e := file.DataOffset()
		if e != nil || offset < 0 || offset > size || file.UncompressedSize64 > uint64(size-offset) {
			return b, m, errMetadata
		}
		r := io.NewSectionReader(src, offset, int64(file.UncompressedSize64))
		if err = verifyObject(r, m.Digests[file.Name]); err != nil {
			return b, m, fmt.Errorf("invalid backup member %q: %w", file.Name, err)
		}
		b.objects[k] = r
	}
	if len(b.objects) != len(m.Digests) || b.objects[t.Key("head")] == nil {
		return b, m, errMetadata
	}
	return b, m, nil
}

// RestoreMetadata can fill holes under the same published history. It never
// replaces an object. Stop writers and GC for the entire repair.
func (t Tree) RestoreMetadata(ctx context.Context, src io.ReaderAt, size int64) error {
	return t.RestoreMetadataFrom(ctx, src, size, "")
}

// RestoreMetadataFrom authorizes a different source prefix only when the
// operator names it. Move immutable objects first. Never infer a new root ID.
func (t Tree) RestoreMetadataFrom(ctx context.Context, src io.ReaderAt, size int64, sourcePrefix string) error {
	return t.RestoreMetadataWithBase(ctx, src, size, sourcePrefix, nil)
}

// RestoreMetadataWithBase validates both archives before creating anything.
// Only the differential's head and its reachable records may be published.
func (t Tree) RestoreMetadataWithBase(ctx context.Context, src io.ReaderAt, size int64, sourcePrefix string, base *io.SectionReader) error {
	t.Cache = nil
	prior, old, err := t.fullBase(ctx, base, sourcePrefix)
	if err != nil {
		return err
	}
	backup, m, err := t.readBackup(ctx, src, size, sourcePrefix, prior.manifestSHA)
	if err != nil {
		return err
	}
	for key, obj := range prior.objects {
		if key == t.Key("head") {
			continue
		}
		if backup.objects[key] != nil {
			return errMetadata
		}
		backup.objects[key] = obj
	}
	h, err := backup.head(ctx, t.Key("head"), m.Digests["head"])
	if err != nil {
		return err
	}
	current, _, headDigest, err := store.ReadHead(ctx, t.DB, t.Key("head"))
	missing := errors.Is(err, Missing)
	if err != nil && !missing {
		return err
	}
	if !missing {
		// Recovery creates a fresh epoch. A repeat may still repair the
		// same revisions without replacing that newer head.
		actual, e := decodeHead(current)
		if e != nil {
			return e
		}
		actual.Epoch, actual.Candidates = h.Epoch, h.Candidates
		if !bytes.Equal(encodeHead(actual), encodeHead(h)) {
			return Conflict
		}
	}
	check := t
	check.DB = backup
	tx := Tx{Tree: &check, ctx: ctx, Head: h}
	live := retainedObjects{}
	if err = tx.mark(live); err != nil {
		return err
	}
	// Retention may have dropped part of the base since the full backup.
	for k, digest := range old.Digests {
		if _, ok := live[k]; ok {
			m.Digests[k] = digest
		}
	}
	// Only reachable metadata may be restored. Check every existing object
	// and all payload references before the first create-only write.
	for k := range m.Digests {
		if k == "head" {
			continue
		}
		if _, ok := live[k]; !ok {
			return errMetadata
		}
		delete(live, k)
	}
	create, err := t.missingMetadata(ctx, m.Digests)
	if err != nil {
		return err
	}
	if len(live) > 0 {
		target := Tx{Tree: &t, ctx: ctx}
		if err = target.inventory(live, nil); err != nil {
			return err
		}
	}
	for _, k := range create {
		key := t.Key(k)
		if err = t.restoreMember(ctx, key, backup.objects[key], m.Digests[k]); err != nil {
			return err
		}
	}
	if missing {
		return t.restoreHead(ctx, h, m.Digests)
	}
	if err = store.SyncPublished(t.DB, t.Key("head")); err != nil {
		return err
	}
	// A valid but different head during repair is still a conflict.
	return t.CheckAgainst(ctx, &BackupCheckpoint{HeadDigest: headDigest, digests: m.Digests}, false)
}

// The archive can change after preflight. Verify a private copy before
// the create-only PUT. A bad object would block a retry with a good ZIP.
func (t Tree) restoreMember(ctx context.Context, key string, member *io.SectionReader, digest string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r := io.NewSectionReader(member, 0, member.Size())
	if r.Size() <= 64<<10 {
		buf := zipScratch.Get().(*[64 << 10]byte)
		defer zipScratch.Put(buf)
		data := bytes.NewBuffer(buf[:0])
		if err := verifyObject(io.TeeReader(r, data), digest); err != nil {
			return err
		}
		return store.Save(ctx, t.DB, key, data.Bytes(), "")
	}
	f, err := os.CreateTemp(store.TempDir(t.DB), "packfs-repair-*")
	if err != nil {
		return err
	}
	defer closeTemp(f)
	if err := verifyObject(io.TeeReader(r, f), digest); err != nil {
		return err
	}
	return t.DB.Put(ctx, key, io.NewSectionReader(f, 0, r.Size()), r.Size(), "")
}

func (t Tree) missingMetadata(ctx context.Context, digests map[string]string) ([]string, error) {
	return missingRecords(ctx, t, digests, func(ctx context.Context, k, digest string) (bool, error) {
		r, _, err := t.DB.Get(ctx, t.Key(k), 0, -1)
		if errors.Is(err, Missing) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		err = verifyObject(r, digest)
		closeErr := r.Close()
		if err != nil {
			return false, fmt.Errorf("existing metadata %q differs from backup: %w", k, err)
		}
		return true, closeErr
	})
}

// Check immutable records before creating anything. Only remote probes
// overlap. Directory syncs on disk stay serial and run once per directory.
func missingRecords[V any](ctx context.Context, t Tree, records map[string]V, check func(context.Context, string, V) (bool, error)) ([]string, error) {
	var mu sync.Mutex
	var create []string
	_, local := t.DB.(store.Disk)
	synced := map[string]bool{}
	verify := func(ctx context.Context, k string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		found, err := check(ctx, k, records[k])
		if err != nil {
			return err
		}
		if !found {
			mu.Lock()
			create = append(create, k)
			mu.Unlock()
			return nil
		}
		// An interrupted restore can leave a link before its directory sync.
		if local {
			dir := path.Dir(k)
			if !synced[dir] {
				if err = store.SyncPublished(t.DB, t.Key(k)); err != nil {
					return err
				}
				synced[dir] = true
			}
		}
		return nil
	}
	if _, remote := t.DB.(store.Direct); !remote {
		for k := range records {
			if k != "head" {
				if err := verify(ctx, k); err != nil {
					return nil, err
				}
			}
		}
		return create, nil
	}
	g, child := errgroup.WithContext(ctx)
	g.SetLimit(6)
	for k := range records {
		if child.Err() != nil {
			break
		}
		if k != "head" {
			g.Go(func() error { return verify(child, k) })
		}
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return create, ctx.Err()
}
