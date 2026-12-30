package tree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func ok(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

func uploadParts(data []byte) packfs.Upload {
	file := &packfs.File{Path: "/large", Size: int64(len(data)), Digest: packfs.Hash(data)}
	u := packfs.Upload{Operation: packfs.Operation{Path: "/", Base: "0", Token: packfs.Token()}, FileCount: 1}
	for _, chunk := range [][]byte{data[:5<<20], data[5<<20:]} {
		u.Parts = append(u.Parts, packfs.Part{Kind: "blob", File: file, Size: int64(len(chunk)), Digest: packfs.Hash(chunk)})
	}
	return u
}

func TestStagedFile(t *testing.T) {
	ctx := t.Context()
	db := store.Disk(t.TempDir())
	a := &Tree{DB: db, Root: "root", Keep: 4}
	b := *a
	data := bytes.Repeat([]byte("x"), (5<<20)+1)
	u := uploadParts(data)
	ticket, e := a.Begin(ctx, u)
	ok(t, e)
	ok(t, a.Put(ctx, ticket.ID, 1, bytes.NewReader(data[5<<20:])))
	if _, e = b.Finish(ctx, ticket.ID); !errors.Is(e, Missing) {
		t.Fatalf("missing part: %v", e)
	}
	ok(t, a.Put(ctx, ticket.ID, 0, bytes.NewReader(data[:5<<20])))
	v, e := b.Finish(ctx, ticket.ID)
	ok(t, e)
	retry, e := a.Finish(ctx, ticket.ID)
	ok(t, e)
	if v.ID != retry.ID {
		t.Fatal("changed revision")
	}
	x, e := a.Open(ctx, v.ID)
	ok(t, e)
	f, e := x.Lookup("/large")
	ok(t, e)
	if len(f.Data) != 1 || f.Data[0].Offset != 0 || f.Data[0].Length != int64(len(data)) {
		t.Fatal("fragmented final file")
	}
	for i := range u.Parts {
		if _, _, e = db.Get(ctx, a.Key(partKey(ticket.ID, i)), 0, -1); !errors.Is(e, Missing) {
			t.Fatal("staging file left")
		}
	}
	_, e = a.Collect(ctx, time.Now().Add(48*time.Hour))
	ok(t, e)
	var buf bytes.Buffer
	ok(t, x.File(&buf, f))
	if !bytes.Equal(buf.Bytes(), data) {
		t.Fatal("wrong content after GC")
	}
}

type mockMultipart struct {
	store.Disk
	data               []byte
	failedSign         bool
	aborted, completed int
}

func (m *mockMultipart) Sign(context.Context, string, int64) (store.SignedURL, error) {
	return store.SignedURL{URL: "https://example.invalid/plain"}, nil
}
func (m *mockMultipart) Start(_ context.Context, key string) (string, error) { return "mp-" + key, nil }
func (m *mockMultipart) SignPart(_ context.Context, key, id string, i int, n int64) (store.SignedURL, error) {
	if m.failedSign && i == 2 {
		return store.SignedURL{}, Bad
	}
	if id != "mp-"+key || n < 1 {
		return store.SignedURL{}, Bad
	}
	return store.SignedURL{URL: "https://example.invalid/part/" + strconv.Itoa(i)}, nil
}
func (m *mockMultipart) Abort(_ context.Context, key, id string) error {
	if id != "mp-"+key {
		return Bad
	}
	m.aborted++
	return nil
}
func (m *mockMultipart) Complete(ctx context.Context, key, id string, parts []store.UploadPart) error {
	if id != "mp-"+key || len(parts) != 2 {
		return Bad
	}
	m.completed++
	if m.completed == 1 {
		if err := store.Save(ctx, m.Disk, key, m.data, ""); err != nil {
			return err
		}
		return io.ErrUnexpectedEOF // completion succeeded but the response was lost
	}
	return store.Missing
}
func (m *mockMultipart) SignGet(_ context.Context, key string) (store.SignedURL, error) {
	return store.SignedURL{URL: "https://example.invalid/" + key}, nil
}

func TestNativeFile(t *testing.T) {
	ctx := t.Context()
	data := bytes.Repeat([]byte("a"), (5<<20)+9)
	db := &mockMultipart{Disk: store.Disk(t.TempDir()), data: data, failedSign: true}
	a := &Tree{DB: db, Root: "root"}
	u := uploadParts(data)
	if _, e := a.Begin(ctx, u); e == nil || db.aborted != 1 {
		t.Fatal("abandoned provider upload")
	}
	db.failedSign = false
	u.FileCount = 2
	u.Parts = append([]packfs.Part{{Kind: "blob", Size: 1, Digest: packfs.Hash(data[:1]), File: &packfs.File{Path: "/plain", Size: 1, Digest: packfs.Hash(data[:1])}}}, u.Parts...)
	ticket, e := a.Begin(ctx, u)
	ok(t, e)
	if len(ticket.Targets) != 3 || ticket.Targets[1].URL != "https://example.invalid/part/1" {
		t.Fatal("part numbering")
	}
	ok(t, store.Save(ctx, db, a.Key(partKey(ticket.ID, 0)), data[:1], ""))
	b := &Tree{DB: db, Root: "root"}
	if _, e = b.Finish(ctx, ticket.ID); !errors.Is(e, io.ErrUnexpectedEOF) {
		t.Fatal(e)
	}
	x, e := a.Open(ctx, "")
	ok(t, e)
	if x.ID != "0" {
		t.Fatal("published before verification")
	}
	v, e := a.Finish(ctx, ticket.ID)
	ok(t, e)
	x, e = b.Open(ctx, v.ID)
	ok(t, e)
	d, e := x.Direct("/large")
	ok(t, e)
	if d.URL != "https://example.invalid/"+a.Key(blobKey(ticket.ID, 1)) {
		t.Fatal("wrong download object")
	}
	if _, e = b.Finish(ctx, ticket.ID); e != nil || db.completed != 2 {
		t.Fatal("commit receipt not reused")
	}
}

func TestRejectedMultipart(t *testing.T) {
	ctx := t.Context()
	db := &mockMultipart{Disk: store.Disk(t.TempDir())}
	tr := &Tree{DB: db, Root: "root"}
	u := uploadParts(make([]byte, (5<<20)+1))
	u.Parts[0], u.Parts[1] = u.Parts[1], u.Parts[0]
	if _, err := tr.Begin(ctx, u); !errors.Is(err, Bad) {
		t.Fatal("short non-final part accepted", err)
	}
	u.Parts[0], u.Parts[1] = u.Parts[1], u.Parts[0]
	u.Base = "stale"
	ticket, e := tr.Begin(ctx, u)
	ok(t, e)
	if _, e = tr.Finish(ctx, ticket.ID); !errors.Is(e, Conflict) || db.aborted != 1 || db.completed != 0 {
		t.Fatal("stale upload was not aborted", e)
	}
}

func TestCorruptOrIncompleteBlob(t *testing.T) {
	ctx := t.Context()
	data := bytes.Repeat([]byte("a"), (5<<20)+9)
	db := &mockMultipart{Disk: store.Disk(t.TempDir()), data: data, completed: 1}
	tr := &Tree{DB: db, Root: "root"}
	for _, payload := range [][]byte{data[1:], append(data, 0), bytes.Repeat([]byte("b"), len(data))} {
		u := uploadParts(data)
		ticket, e := tr.Begin(ctx, u)
		ok(t, e)
		ok(t, store.Save(ctx, db, tr.Key(blobKey(ticket.ID, 0)), payload, ""))
		if _, e = tr.Finish(ctx, ticket.ID); !errors.Is(e, Bad) {
			t.Fatal("invalid blob accepted", e)
		}
	}
	x, e := tr.Open(ctx, "")
	ok(t, e)
	if x.ID != "0" {
		t.Fatal("bad upload modified head")
	}
}

func TestReadOldSegments(t *testing.T) {
	ctx := t.Context()
	db := &mockMultipart{Disk: store.Disk(t.TempDir())}
	tr := &Tree{DB: db, Root: "root"}
	x, e := tr.Open(ctx, "")
	ok(t, e)
	file := Entry{File: packfs.File{Path: "/legacy", Size: 6, Digest: packfs.Hash([]byte("abcdef"))}}
	for i, data := range []string{"abc", "def"} {
		key := partKey("old", i)
		ok(t, store.Save(ctx, db, tr.Key(key), []byte(data), ""))
		file.Data = append(file.Data, Segment{Key: key, Length: 3})
	}
	ok(t, x.Set(file))
	rev, e := x.Commit("", "")
	ok(t, e)
	x, e = tr.Open(ctx, rev.ID)
	ok(t, e)
	d, e := x.Direct(file.Path)
	ok(t, e)
	if d.URL != "" {
		t.Fatal("signed only part of an old file")
	}
	f, e := x.Lookup(file.Path)
	ok(t, e)
	var buf bytes.Buffer
	ok(t, x.File(&buf, f))
	if buf.String() != "abcdef" {
		t.Fatal("legacy read")
	}
}

func TestArchiveCopyRanges(t *testing.T) {
	var w literals
	const start = 5 << 20
	const size = (6 << 30) + 17
	w.copyRange("blob", start, size, start)
	off := int64(start)
	for _, p := range w.parts {
		if p.Key != "blob" || p.Off != off || p.Size < start || p.Size > 1<<30 {
			t.Fatal(p)
		}
		off += p.Size
	}
	if off != start+size {
		t.Fatal(off)
	}
}

type tailCopy struct {
	*mockMultipart
	src string
}

func (m *tailCopy) CopyPart(_ context.Context, _ string, _ string, part int, src store.Part) (string, error) {
	if src.Key != m.src || part != 2 || src.Off != 5<<20 || src.Size != 9 {
		return "", Bad
	}
	return "copied-tail", nil
}

func TestReuseFiveMiBParts(t *testing.T) {
	ctx := t.Context()
	data := bytes.Repeat([]byte("x"), (5<<20)+9)
	db := &mockMultipart{Disk: store.Disk(t.TempDir()), completed: 1}
	tr := &Tree{DB: db, Root: "root"}
	u := uploadParts(data)
	ticket, err := tr.Begin(ctx, u)
	ok(t, err)
	src := tr.Key(blobKey(ticket.ID, 0))
	ok(t, store.Save(ctx, db, src, data, ""))
	base, err := tr.Finish(ctx, ticket.ID)
	ok(t, err)
	tr.DB = &tailCopy{db, src}
	data[0]++
	next := uploadParts(data)
	next.Base = base.ID
	next.Reuse = true
	changed, err := tr.Begin(ctx, next)
	ok(t, err)
	if changed.Targets[0].URL == "" || !changed.Targets[1].Copied || changed.Targets[1].URL != "" {
		t.Fatal("wrong ranges", changed.Targets)
	}
}

func TestVerifiedPartBoundaries(t *testing.T) {
	data := []byte("abc")
	part := packfs.Part{Size: 3, Digest: packfs.Hash(data)}
	for _, raw := range []string{"", "ab", "abc", "abcd", "abd"} {
		b, e := verifiedPart(bytes.NewReader([]byte(raw)), part)
		if raw == "abc" {
			if e != nil || !bytes.Equal(b, data) {
				t.Fatal(raw, e)
			}
		} else if !errors.Is(e, Bad) {
			t.Fatal(raw, e)
		}
	}
}
