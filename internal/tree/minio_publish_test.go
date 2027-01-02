package tree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

// Alter a newly repaired object or rewind the root just before the
// verification pass. Both replacements pass structural validation.
type changeAfterRepair struct {
	*store.S3
	view, key string
	data      []byte
}

func (s changeAfterRepair) Put(ctx context.Context, key string, r io.Reader, n int64, match string) error {
	if err := s.S3.Put(ctx, key, r, n, match); err != nil || key != s.view {
		return err
	}
	_, tag, err := store.Read(ctx, s.S3, s.key)
	if err != nil {
		return err
	}
	return store.Save(ctx, s.S3, s.key, s.data, tag)
}

func TestMinIORepairPublication(t *testing.T) {
	db := localMinIO(t)
	ctx := t.Context()
	for _, fault := range []string{"changed-view", "rollback"} {
		t.Run(fault, func(t *testing.T) {
			tr := Tree{DB: db, Root: fault, Keep: 4}
			first, err := tr.WriteContent(ctx, "/main", "0", "one", false, strings.NewReader("first"))
			ok(t, err)
			head := tr.Key("head")
			before, _, err := store.Read(ctx, db, head)
			ok(t, err)
			tip, err := tr.WriteContent(ctx, "/main", first.ID, "two", false, strings.NewReader("next"))
			ok(t, err)
			var backup bytes.Buffer
			ok(t, tr.BackupMetadata(ctx, &backup))
			view := tr.Key("views/" + tip.ID)
			swap := changeAfterRepair{S3: db, view: view, key: head, data: before}
			if fault == "changed-view" {
				x, err := tr.Open(ctx, "")
				ok(t, err)
				swap.key = view
				swap.data = checkedRecord("view", append([]byte(" "), encodeView(x.View)...))
				var check View
				ok(t, decodeView(swap.data, tip.ID, &check))
				ok(t, db.Delete(ctx, head))
			}
			ok(t, db.Delete(ctx, view))
			tr.DB = swap
			err = tr.RestoreMetadata(ctx, bytes.NewReader(backup.Bytes()), int64(backup.Len()))
			if fault == "rollback" {
				if !errors.Is(err, Conflict) {
					t.Fatal("head changed during repair", err)
				}
				got, _, err := store.Read(ctx, db, head)
				ok(t, err)
				if !bytes.Equal(got, before) {
					t.Fatal("replaced a competing head")
				}
			} else {
				if !IsMetadataError(err) {
					t.Fatal("accepted rewritten view", err)
				}
				if _, _, err = store.Read(ctx, db, head); !errors.Is(err, Missing) {
					t.Fatal("published a damaged root", err)
				}
			}
		})
	}
}

// The archive changes between the ZIP member check and the head decode.
type changingArchive struct {
	*bytes.Reader
	offset int64
	change []byte
	reads  int
}

func (a *changingArchive) ReadAt(p []byte, off int64) (int, error) {
	if off == a.offset {
		a.reads++
		if a.reads > 1 {
			return bytes.NewReader(a.change).ReadAt(p, 0)
		}
	}
	return a.Reader.ReadAt(p, off)
}

func TestMinIOCheckpointChangedArchive(t *testing.T) {
	db := localMinIO(t)
	ctx := t.Context()
	tr := Tree{DB: db, Root: "archive"}
	_, err := tr.WriteContent(ctx, "/main", "0", "one", false, strings.NewReader("data"))
	ok(t, err)
	var archive bytes.Buffer
	ok(t, tr.BackupMetadata(ctx, &archive))
	head := tr.Key("head")
	raw, tag, err := store.Read(ctx, db, head)
	ok(t, err)
	h, err := decodeHead(raw)
	ok(t, err)
	h.History[0].Token = "two"
	replacement := storedHead(h)
	off := bytes.Index(archive.Bytes(), raw)
	if off < 0 || len(raw) != len(replacement) {
		t.Fatal("invalid fixture")
	}
	ok(t, store.Save(ctx, db, head, replacement, tag))
	changing := &changingArchive{Reader: bytes.NewReader(archive.Bytes()), offset: int64(off), change: replacement}
	_, _, err = tr.Checkpoint(ctx, io.NewSectionReader(changing, 0, changing.Size()), nil)
	if !IsMetadataError(err) || changing.reads < 2 {
		t.Fatal("accepted changed archive", err, changing.reads)
	}
}
