package tree

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

func TestDifferentialBackup(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(1)
	tr := Tree{DB: db, Root: "app", Keep: 38, GroupPages: true}
	head := "0"
	write := func(i int) {
		r, err := tr.WriteContent(ctx, "/a", head, fmt.Sprint(i), false, strings.NewReader(fmt.Sprint(i)))
		ok(t, err)
		head = r.ID
	}
	for i := range 37 {
		write(i)
	}
	var base, delta, full bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &base))
	asBase := func(b *bytes.Buffer) *io.SectionReader {
		return io.NewSectionReader(bytes.NewReader(b.Bytes()), 0, int64(b.Len()))
	}
	old, err := tr.Open(ctx, "")
	ok(t, err)
	oldHistory, err := old.History()
	ok(t, err)
	for i := 37; i < 43; i++ {
		write(i)
	}
	gets := db.Gets
	ok(t, tr.BackupMetadata(ctx, &full))
	fullGets := db.Gets - gets
	gets = db.Gets
	ok(t, tr.BackupMetadataSince(ctx, &delta, asBase(&base)))
	diffGets := db.Gets - gets
	t.Logf("full bytes=%d GET=%d delta bytes=%d GET=%d", full.Len(), fullGets, delta.Len(), diffGets)
	if diffGets >= fullGets/2 || delta.Len() >= full.Len()/2 {
		t.Fatal("copied immutable metadata twice")
	}
	racing := tr
	racing.DB = &headChanged{Store: db}
	if err = racing.BackupMetadataSince(ctx, io.Discard, asBase(&base)); !errors.Is(err, Conflict) {
		t.Fatal("accepted concurrent publication", err)
	}
	if err = tr.BackupMetadataSince(ctx, io.Discard, asBase(&delta)); err == nil {
		t.Fatal("accepted a differential as a base")
	}
	dst := store.NewSimStore(2)
	target := Tree{DB: dst, Root: tr.Root}
	ok(t, db.Walk(ctx, tr.Key("uploads/"), func(k string, _ time.Time) error {
		data, _, e := store.Read(ctx, db, k)
		if e != nil {
			return e
		}
		return store.Save(ctx, dst, k, data, "")
	}))
	restore := func(b *io.SectionReader, d []byte) error {
		return target.RestoreMetadataWithBase(ctx, bytes.NewReader(d), int64(len(d)), "", b)
	}
	corrupt := func(b *bytes.Buffer) []byte {
		data := bytes.Clone(b.Bytes())
		z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		ok(t, err)
		for _, m := range z.File {
			if strings.HasPrefix(m.Name, "views/") {
				off, err := m.DataOffset()
				ok(t, err)
				data[off] ^= 1
				return data
			}
		}
		t.Fatal("no view")
		return nil
	}
	writes := dst.Puts
	for _, b := range []*io.SectionReader{nil, asBase(&full), asBase(bytes.NewBuffer(corrupt(&base)))} {
		if restore(b, delta.Bytes()) == nil {
			t.Fatal("accepted invalid or missing base")
		}
	}
	if restore(asBase(&base), full.Bytes()) == nil || restore(asBase(&base), corrupt(&delta)) == nil || dst.Puts != writes {
		t.Fatal("wrote before validating both archives")
	}
	ok(t, restore(asBase(&base), delta.Bytes()))
	ok(t, restore(asBase(&base), delta.Bytes()))
	now, err := target.Open(ctx, "")
	ok(t, err)
	history, err := now.History()
	ok(t, err)
	if now.ID != head || len(history) != 38 {
		t.Fatal("incorrect retention")
	}
	for i, r := range history {
		tx, err := target.Open(ctx, r.ID)
		ok(t, err)
		verifyDiskFile(t, tx, "/a", []byte(fmt.Sprint(42-i)))
	}
	key := target.Key("views/" + oldHistory[len(oldHistory)-1].ID)
	if _, _, err = store.Read(ctx, dst, key); !errors.Is(err, Missing) {
		t.Fatal("revived expired base metadata")
	}
	_, err = target.WriteContent(ctx, "/a", head, "later", false, strings.NewReader("later"))
	ok(t, err)
	if !errors.Is(restore(asBase(&base), delta.Bytes()), Conflict) {
		t.Fatal("replaced newer history")
	}
}
