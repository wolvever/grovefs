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
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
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
	source := t
	if base != nil {
		// Immutable records can be read from the verified base. Inventory
		// still checks their presence in the authoritative store.
		prior.fallback = true
		source.DB = prior
	}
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
	add := func(key string, r io.Reader) error {
		w, err := z.CreateHeader(&zip.FileHeader{Name: key, Method: zip.Store})
		if err != nil {
			return err
		}
		hash := sha256.New()
		if _, err = io.Copy(io.MultiWriter(w, hash), r); err != nil {
			return err
		}
		sum := hex.EncodeToString(hash.Sum(nil))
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
	for _, k := range slices.Sorted(maps.Keys(live)) {
		if !metadataKey(k) {
			if blocked(k) {
				return errMetadata
			}
			continue
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if prior.objects[t.Key(k)] != nil {
			continue
		}
		r, _, e := t.DB.Get(ctx, t.Key(k), 0, -1)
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
	if _, current, _, err := store.ReadHead(ctx, t.DB, t.Key("head")); err != nil {
		return err
	} else if current != tag {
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
	fallback    bool
}

func (b backupReader) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	r := b.objects[key]
	if r == nil && b.fallback {
		return b.Store.Get(ctx, key, off, n)
	}
	if r == nil || off < 0 || off > r.Size() || n > r.Size()-off {
		return nil, "", errMetadata
	}
	if n < 0 {
		n = r.Size() - off
	}
	return io.NopCloser(io.NewSectionReader(r, off, n)), "", nil
}

func verifyObject(r io.Reader, digest string) error {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != digest {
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
	f, err := z.Open(manifestName)
	if err != nil {
		return b, m, err
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxManifest+1))
	f.Close()
	if err != nil || len(raw) > maxManifest || json.Unmarshal(raw, &m) != nil || len(m.Digests)+1 != len(z.File) {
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
	raw, _, err := store.Read(ctx, backup, t.Key("head"))
	if err != nil {
		return err
	}
	h, err := decodeHead(raw)
	if err != nil {
		return err
	}
	current, _, _, err := store.ReadHead(ctx, t.DB, t.Key("head"))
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
	var create []string
	_, local := t.DB.(store.Disk)
	synced := map[string]bool{}
	for k, digest := range m.Digests {
		if k == "head" {
			continue
		}
		if _, ok := live[k]; !ok {
			return errMetadata
		}
		delete(live, k)
		r, _, e := t.DB.Get(ctx, t.Key(k), 0, -1)
		if errors.Is(e, Missing) {
			create = append(create, k)
			continue
		}
		if e != nil {
			return e
		}
		e = verifyObject(r, digest)
		r.Close()
		if e != nil {
			return fmt.Errorf("existing metadata %q differs from backup: %w", k, e)
		}
		// A failed restore can leave a readable link before its directory
		// sync completes. Retry once per local directory before publication.
		if local {
			dir := path.Dir(k)
			if !synced[dir] {
				if err = store.SyncPublished(t.DB, t.Key(k)); err != nil {
					return err
				}
				synced[dir] = true
			}
		}
	}
	if len(live) > 0 {
		target := Tx{Tree: &t, ctx: ctx}
		if err = target.inventory(live, nil); err != nil {
			return err
		}
	}
	for _, k := range create {
		key := t.Key(k)
		r := backup.objects[key]
		if err = t.DB.Put(ctx, key, io.NewSectionReader(r, 0, r.Size()), r.Size(), ""); err != nil {
			return err
		}
	}
	if missing {
		return t.RestoreHead(ctx, raw)
	}
	if err = store.SyncPublished(t.DB, t.Key("head")); err != nil {
		return err
	}
	return t.Check(ctx)
}
