package tree

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// The full backup covers A/B, the differential B/C. The primary advances
// to C/D while the replica still lacks B. Only the collector's clock moves.
func TestMinIOReplicaRetention(t *testing.T) {
	ctx := t.Context()
	primary, replica := localMinIO(t), localMinIO(t)
	source := Tree{DB: primary, Root: "workspace", Keep: 2}
	target := Tree{DB: replica, Root: source.Root, Keep: source.Keep}
	write := func(base, data string) (string, string) {
		t.Helper()
		r, err := source.WriteContent(ctx, "/main", base, data, false, strings.NewReader(data))
		ok(t, err)
		x, err := source.Open(ctx, r.ID)
		ok(t, err)
		return r.ID, source.Key(verifyDiskFile(t, x, "/main", []byte(data)))
	}
	copyPayload := func(key string) {
		t.Helper()
		data, _, err := store.Read(ctx, primary, key)
		ok(t, err)
		ok(t, store.Save(ctx, replica, key, data, ""))
	}
	backup := func(base *io.SectionReader) *io.SectionReader {
		t.Helper()
		var archive bytes.Buffer
		ok(t, source.BackupMetadataSince(ctx, &archive, base))
		return io.NewSectionReader(bytes.NewReader(archive.Bytes()), 0, int64(archive.Len()))
	}
	a, _ := write("0", "A")
	b, old := write(a, "B")
	full := backup(nil)
	c, latest := write(b, "C")
	now := time.Now().Add(3 * time.Hour)
	_, err := source.Collect(ctx, now)
	ok(t, err)
	delta := backup(full)
	want, err := source.History(ctx)
	ok(t, err)
	copyPayload(latest)
	write(c, "D")
	_, err = source.Collect(ctx, now.Add(3*time.Hour))
	ok(t, err)
	if _, _, err = source.Checkpoint(ctx, full, nil); err == nil {
		t.Fatal("automatically advanced an expired checkpoint")
	}
	restore := func(db store.Store, base *io.SectionReader) error {
		node := target
		node.DB = db
		return node.RestoreMetadataWithBase(ctx, delta, delta.Size(), "", base)
	}
	if err = restore(replica, full); !errors.Is(err, Missing) {
		t.Fatal("accepted a replica missing historical data", err)
	}
	// Copy B while it is still in the grace period. The newer full ZIP
	// contains C but cannot replace the differential's original base.
	copyPayload(old)
	if restore(replica, backup(nil)) == nil {
		t.Fatal("accepted a different full backup")
	}
	ok(t, replica.Walk(ctx, target.Key(""), func(key string, _ time.Time) error {
		if key != old && key != latest {
			t.Fatal("wrote before checking both archives and payloads", key)
		}
		return nil
	}))
	_, err = source.Collect(ctx, now.Add(28*time.Hour))
	ok(t, err)
	if _, _, err = store.Read(ctx, primary, old); !errors.Is(err, Missing) {
		t.Fatal("expected the primary to collect B", err)
	}
	ok(t, source.CheckContent(ctx))

	// Interrupt recovery and then lose C. A new writer must not treat
	// the partially restored replica as a new workspace.
	if err = restore(lostRepairReply{replica, target.Key("views/" + b)}, full); !errors.Is(err, store.ErrSimInjected) {
		t.Fatal("expected a lost reply while repairing B", err)
	}
	ok(t, replica.Delete(ctx, latest))
	if err = restore(replica, full); !errors.Is(err, Missing) {
		t.Fatal("accepted a second payload loss", err)
	}
	if _, err = target.WriteContent(ctx, "/main", "0", "fresh", false, strings.NewReader("fresh")); !IsMetadataError(err) {
		t.Fatal("partial recovery allowed a fresh write", err)
	}
	copyPayload(latest)
	ok(t, restore(replica, full))
	got, err := target.History(ctx)
	ok(t, err)
	if !slices.Equal(got, want) {
		t.Fatal("restored different receipts")
	}
	if _, _, err = store.Read(ctx, replica, target.Key("views/"+a)); !errors.Is(err, Missing) {
		t.Fatal("restored an expired base view", err)
	}
	for id, data := range map[string]string{b: "B", c: "C"} {
		x, err := target.Open(ctx, id)
		ok(t, err)
		if x.Head.Candidates != "" {
			t.Fatal("restored a deletion schedule from the primary")
		}
		verifyDiskFile(t, x, "/main", []byte(data))
	}
	cp, same, err := target.Checkpoint(ctx, delta, full)
	ok(t, err)
	if !same {
		t.Fatal("recovered history differs from the differential")
	}
	ok(t, target.CheckAgainst(ctx, cp, true))
}

// Every remaining member matches its digest and the live head. No archive
// can restore the root. Automatic rotation must refuse each one.
func TestMinIOCheckpointMembers(t *testing.T) {
	ctx := t.Context()
	tr := Tree{DB: localMinIO(t), Root: "workspace"}
	r, err := tr.WriteContent(ctx, "/main", "0", "seed", false, strings.NewReader("data"))
	ok(t, err)
	// Rotate one real block. Omit just one member at a time so a
	// missing view cannot hide a missing block or vice versa.
	for range historyEntries + 2 {
		tx, err := tr.Open(ctx, "")
		ok(t, err)
		r, err = tx.Commit(ID(), "request")
		ok(t, err)
	}
	var full bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &full))
	base := io.NewSectionReader(bytes.NewReader(full.Bytes()), 0, int64(full.Len()))
	prior, manifest, err := tr.fullBase(ctx, base, "")
	ok(t, err)
	for _, fault := range []string{"missing-view", "missing-block", "duplicate-base-view"} {
		t.Run(fault, func(t *testing.T) {
			m := backupManifest{Format: 2, Root: tr.Root, Digests: map[string]string{}}
			var b *io.SectionReader
			var keys []string
			if fault == "duplicate-base-view" {
				b = base
				m.Format, m.Base = 3, prior.manifestSHA
				keys = []string{"head", "views/" + r.ID}
			} else {
				for key := range manifest.Digests {
					if fault == "missing-view" && key == "views/"+r.ID ||
						fault == "missing-block" && strings.HasPrefix(key, "history/") {
						continue
					}
					keys = append(keys, key)
				}
				if len(keys) != len(manifest.Digests)-1 {
					t.Fatal("expected one missing member")
				}
			}
			var archive bytes.Buffer
			z := zip.NewWriter(&archive)
			add := func(key string, data []byte) {
				t.Helper()
				w, err := z.CreateHeader(&zip.FileHeader{Name: key, Method: zip.Store})
				ok(t, err)
				_, err = w.Write(data)
				ok(t, err)
			}
			for _, key := range keys {
				data, _, err := store.Read(ctx, prior, tr.Key(key))
				ok(t, err)
				m.Digests[key] = api.Hash(data)
				add(key, data)
			}
			add(manifestName, JSON(m))
			ok(t, z.Close())
			top := io.NewSectionReader(bytes.NewReader(archive.Bytes()), 0, int64(archive.Len()))
			if err := tr.RestoreMetadataWithBase(ctx, top, top.Size(), "", b); !IsMetadataError(err) {
				t.Fatal("expected an unrestorable backup", err)
			}
			if _, _, err := tr.Checkpoint(ctx, top, b); !IsMetadataError(err) {
				t.Fatal("accepted an unrestorable checkpoint", err)
			}
		})
	}
}
