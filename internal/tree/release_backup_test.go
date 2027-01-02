package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// Lose the reply to a successful create, then fail the next create.
// A retry must leave the first claim untouched and finish the restore.
type lostReleaseWrite struct {
	store.Store
	attempts int
}

func (s *lostReleaseWrite) Put(ctx context.Context, key string, r io.Reader, n int64, match string) error {
	s.attempts++
	if s.attempts > 1 {
		return store.ErrSimInjected
	}
	if err := s.Store.Put(ctx, key, r, n, match); err != nil {
		return err
	}
	return store.ErrSimInjected
}

func TestMinIOReleaseBackup(t *testing.T) {
	db := localMinIO(t)
	exerciseReleaseBackup(t, db, otherMinIOClient(t, db))
}

func TestReleaseBackup(t *testing.T) {
	db := store.NewSimStore(48)
	exerciseReleaseBackup(t, db, db)
}

func exerciseReleaseBackup(t *testing.T, db, peer store.Store) {
	t.Helper()
	ctx := t.Context()
	const prefix = "private/v1"
	target, err := NewSnapshotTarget("projects/{version_id}.zip", prefix, "local", "", false)
	ok(t, err)
	src := store.NewSimStore(49)
	a := Tree{Root: prefix + "/" + api.Hash([]byte("/a")), DB: db, SourceDB: src, Snapshot: target}
	b := a
	b.Root = prefix + "/" + api.Hash([]byte("/b"))
	b.DB = peer
	first, err := a.WriteContent(ctx, "/main", "0", "seed", false, strings.NewReader("first"))
	ok(t, err)
	other, err := b.WriteContent(ctx, "/main", "0", "seed", false, strings.NewReader("first"))
	ok(t, err)
	export := func(tr Tree, id, version string) string {
		t.Helper()
		receipt, err := tr.ExportSnapshot(ctx, id, version)
		ok(t, err)
		return prefix + "/releases/" + api.Hash([]byte("local\x00"+receipt.Key))
	}
	foreign := export(b, other.ID, "foreign")
	key1 := export(a, first.ID, "one")
	var full, delta bytes.Buffer
	base := func() *io.SectionReader {
		return io.NewSectionReader(bytes.NewReader(full.Bytes()), 0, int64(full.Len()))
	}
	// No mapping, head or source bucket is needed for the backup path.
	admin := Tree{Root: a.Root, DB: peer}
	ok(t, admin.BackupReleases(ctx, &full, nil))
	key2 := export(a, first.ID, "two")
	gets, puts := src.Gets, src.Puts
	ok(t, admin.BackupReleases(ctx, &delta, base()))
	var later bytes.Buffer
	ok(t, admin.BackupReleases(ctx, &later, nil))
	restore := func(tr Tree, parent *io.SectionReader) error {
		return tr.RestoreReleases(ctx, bytes.NewReader(delta.Bytes()), int64(delta.Len()), parent)
	}
	for _, key := range []string{foreign, key1, key2} {
		ok(t, db.Delete(ctx, key))
	}
	if admin.BackupReleases(ctx, io.Discard, base()) == nil || admin.BackupReleases(ctx, io.Discard, nil) == nil {
		t.Fatal("accepted loss of all release records")
	}
	wrong := io.NewSectionReader(bytes.NewReader(later.Bytes()), 0, int64(later.Len()))
	if restore(admin, nil) == nil || restore(admin, wrong) == nil || restore(b, base()) == nil {
		t.Fatal("accepted missing base, wrong full backup or wrong root")
	}
	if admin.RestoreReleases(ctx, bytes.NewReader(delta.Bytes()), int64(delta.Len()-1), base()) == nil {
		t.Fatal("accepted a truncated differential")
	}
	bad := admin
	bad.Root = "different/v1/" + api.Hash([]byte("/a"))
	if restore(bad, base()) == nil {
		t.Fatal("accepted prefix relocation")
	}
	checkAbsent := func(key string) {
		t.Helper()
		if _, _, err := store.Read(ctx, db, key); !errors.Is(err, Missing) {
			t.Fatal("unexpected restored key", key, err)
		}
	}
	checkAbsent(key1)
	checkAbsent(key2)
	ok(t, store.Save(ctx, db, key2, []byte("occupied"), ""))
	if restore(admin, base()) == nil {
		t.Fatal("accepted an occupied key")
	}
	checkAbsent(key1)
	got, _, err := store.Read(ctx, db, key2)
	ok(t, err)
	if string(got) != "occupied" {
		t.Fatal("overwrote another claim")
	}
	ok(t, db.Delete(ctx, key2))
	interrupted := admin
	outage := &lostReleaseWrite{Store: peer}
	interrupted.DB = outage
	if err := restore(interrupted, base()); !errors.Is(err, store.ErrSimInjected) || outage.attempts != 2 {
		t.Fatal("missed interrupted restore", err)
	}
	ok(t, restore(admin, base()))
	ok(t, restore(admin, base()))
	checkAbsent(foreign)
	if gets != src.Gets || puts != src.Puts {
		t.Fatal("recovery accessed external ZIP storage")
	}
	for _, version := range []string{"one", "two"} {
		receipt, err := a.VerifySnapshot(ctx, first.ID, version)
		ok(t, err)
		ok(t, src.Delete(ctx, receipt.Key))
		if _, err := b.ExportSnapshot(ctx, other.ID, version); !errors.Is(err, Conflict) {
			t.Fatal("lost owner after recovery", err)
		}
	}
}

func TestReleaseBackupFaults(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(50)
	const prefix = "private/v1"
	root := api.Hash([]byte("/app"))
	tr := Tree{Root: prefix + "/" + root, DB: db}
	claim := releaseRecord{1, root, ID(), api.Hash([]byte("data"))}
	id := api.Hash([]byte("name"))
	key := prefix + "/releases/" + id
	archive := func(record releaseRecord, base string, count int) *io.SectionReader {
		t.Helper()
		m := releaseManifest{1, prefix, root, base, map[string]releaseRecord{id: record}}
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		for range count {
			w, err := z.Create(releaseManifestName)
			ok(t, err)
			_, err = w.Write(checkedRecord(releaseManifestName, JSON(m)))
			ok(t, err)
		}
		ok(t, z.Close())
		return io.NewSectionReader(bytes.NewReader(buf.Bytes()), 0, int64(buf.Len()))
	}
	for _, bad := range []releaseRecord{
		{2, root, ID(), claim.Digest},
		{1, api.Hash([]byte("different")), ID(), claim.Digest},
		{1, root, "bad revision", claim.Digest},
		{1, root, ID(), "bad digest"},
	} {
		f := archive(bad, "", 1)
		if err := tr.RestoreReleases(ctx, f, f.Size(), nil); err == nil {
			t.Fatal("accepted invalid claim")
		}
	}
	full := archive(claim, "", 1)
	m := releaseManifest{1, prefix, root, "", map[string]releaseRecord{id: claim}}
	repeated := archive(claim, api.Hash(m.encode()), 1)
	if tr.RestoreReleases(ctx, repeated, repeated.Size(), full) == nil {
		t.Fatal("accepted duplicate claim across full and differential")
	}
	dup := archive(claim, "", 2)
	if err := tr.RestoreReleases(ctx, dup, dup.Size(), nil); err == nil || db.Puts != 0 {
		t.Fatal("accepted duplicate manifest or wrote before validation")
	}
	for _, raw := range [][]byte{JSON(claim), checkedRecord("wrong-key", JSON(claim)), checkedRecord(key, JSON(releaseRecord{2, root, ID(), claim.Digest}))} {
		ok(t, store.Save(ctx, db, key, raw, ""))
		if tr.BackupReleases(ctx, io.Discard, nil) == nil {
			t.Fatal("accepted missing checksum, swapped key or unknown version")
		}
		db.DeleteKeyRaw(key)
	}
	// The root itself and the release store can both be missing.
	ok(t, tr.RestoreReleases(ctx, full, full.Size(), nil))
	if db.ObjectCount(prefix+"/") != 1 || db.ObjectCount(key) != 1 {
		t.Fatal("restored a head or wrote beyond the private release key")
	}
	var noChanges bytes.Buffer
	ok(t, tr.BackupReleases(ctx, &noChanges, full))
	db.DeleteKeyRaw(key)
	ok(t, tr.RestoreReleases(ctx, bytes.NewReader(noChanges.Bytes()), int64(noChanges.Len()), full))
	body, _, err := store.Read(ctx, db, key)
	ok(t, err)
	if !bytes.Equal(body, checkedRecord(key, JSON(claim))) {
		t.Fatal("empty differential lost a base record")
	}
}

// Inject a bad body either during preflight or after an ambiguous PUT.
type badClaimStore struct {
	store.Store
	io.Reader
	closeErr error
	afterPut bool
	puts     int
}

func (s *badClaimStore) Close() error { return s.closeErr }

func (s *badClaimStore) Get(context.Context, string, int64, int64) (io.ReadCloser, string, error) {
	if s.afterPut && s.puts == 0 {
		return nil, "", Missing
	}
	return s, "", nil
}

func (s *badClaimStore) Put(context.Context, string, io.Reader, int64, string) error {
	s.puts++
	return store.ErrSimInjected
}

func TestReleaseBackupBoundedReads(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(52)
	root := api.Hash([]byte("/app"))
	tr := Tree{Root: "private/" + root, DB: db}
	key := "private/releases/" + api.Hash([]byte("name"))
	raw := checkedRecord(key, JSON(releaseRecord{1, root, ID(), api.Hash([]byte("data"))}))
	ok(t, store.Save(ctx, db, key, raw, ""))
	var full bytes.Buffer
	ok(t, tr.BackupReleases(ctx, &full, nil))
	for puts := range 2 {
		oversize := bytes.NewReader(append(raw, make([]byte, 4096)...))
		for _, fault := range []*badClaimStore{
			{Reader: oversize},
			{Reader: io.MultiReader(bytes.NewReader(raw), iotest.ErrReader(Missing))},
			{Reader: bytes.NewReader(raw), closeErr: Missing},
		} {
			fault.afterPut = puts != 0
			tr.DB = fault
			err := tr.RestoreReleases(ctx, bytes.NewReader(full.Bytes()), int64(full.Len()), nil)
			if err == nil || fault.puts != puts {
				t.Fatal("accepted broken record or attempted an unexpected write", err, fault.puts)
			}
			if fault.Reader == oversize {
				if !errors.Is(err, Conflict) || oversize.Len() != 4095 {
					t.Fatal("oversized claim was not rejected after one extra byte", err, oversize.Len())
				}
			} else if !errors.Is(err, Missing) {
				t.Fatal("lost terminal read or close error", err)
			}
		}
	}
}

// Both variants validate the same 1,000 claims. Only the last one is new.
func BenchmarkReleaseBackup(b *testing.B) {
	const count = 1000
	ctx := b.Context()
	db := store.NewSimStore(51)
	root := api.Hash([]byte("/app"))
	tr := Tree{Root: "private/" + root, DB: db}
	var full bytes.Buffer
	for i := range count {
		if i == count-1 {
			if err := tr.BackupReleases(ctx, &full, nil); err != nil {
				b.Fatal(err)
			}
		}
		name := strconv.Itoa(i)
		key := "private/releases/" + api.Hash([]byte("projects/"+name+".zip"))
		claim := releaseRecord{1, root, api.Hash([]byte(name))[:32], api.Hash([]byte("zip" + name))}
		if err := store.Save(ctx, db, key, checkedRecord(key, JSON(claim)), ""); err != nil {
			b.Fatal(err)
		}
	}
	bench := func(name string, base *io.SectionReader, want int) {
		b.Run(name, func(b *testing.B) {
			before, puts := db.Gets, db.Puts
			var buf bytes.Buffer
			b.ReportAllocs()
			for b.Loop() {
				buf.Reset()
				if err := tr.BackupReleases(ctx, &buf, base); err != nil {
					b.Fatal(err)
				}
			}
			if db.Gets-before != count*int64(b.N) || db.Puts != puts {
				b.Fatal("unexpected inventory reads or writes")
			}
			m, _, err := tr.releaseBase(ctx, base)
			if err != nil {
				b.Fatal(err)
			}
			claims, _, err := m.read(ctx, bytes.NewReader(buf.Bytes()), int64(buf.Len()), m.Base)
			if err != nil || len(claims) != want {
				b.Fatal("wrong backup contents", len(claims), err)
			}
			b.ReportMetric(float64(db.Gets-before)/float64(b.N), "GET/op")
			b.ReportMetric(float64(buf.Len()), "archiveB/op")
		})
	}
	bench("Full", nil, count)
	bench("Differential", io.NewSectionReader(bytes.NewReader(full.Bytes()), 0, int64(full.Len())), 1)
}
