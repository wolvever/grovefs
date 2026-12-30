package tree

import (
	"archive/zip"
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func TestTicketAndAtomicPublish(t *testing.T) {
	ctx := t.Context()
	tr := &Tree{DB: store.Disk(t.TempDir()), Root: "write-v2", Keep: 8}
	base, err := tr.WriteContent(ctx, "/tree/original", "0", "first", false, strings.NewReader("original"))
	ok(t, err)
	payload := []byte("new content")
	digest := packfs.Hash(payload)
	upload := packfs.Upload{
		Operation: packfs.Operation{Path: "/tree/staged"},
		Parts: []packfs.Part{{
			Kind: "blob", Size: int64(len(payload)), Digest: digest,
			File: &packfs.File{Path: "/tree/staged", Size: int64(len(payload)), Digest: digest},
		}},
	}
	ticket, err := tr.StartUpload(ctx, upload, "")
	ok(t, err)
	ok(t, tr.Put(ctx, ticket.ID, 0, bytes.NewReader(payload)))
	syncPlan, err := tr.StartUpload(ctx, upload, "sync")
	ok(t, err)
	ok(t, tr.Put(ctx, syncPlan.ID, 0, bytes.NewReader(payload)))
	_, err = tr.Publish(ctx, base.ID, "wrong-plan", packfs.RevisionRequest{Operations: []packfs.RevisionOperation{
		{Op: "write", Path: upload.Path, UploadID: syncPlan.ID},
	}})
	if !errors.Is(err, Missing) {
		t.Fatalf("batch accepted a sync plan: %v", err)
	}
	if _, err := tr.Finish(ctx, ticket.ID); !errors.Is(err, Missing) {
		t.Fatalf("sync commit accepted staged ticket: %v", err)
	}
	head, err := tr.Open(ctx, "")
	ok(t, err)
	if head.ID != base.ID {
		t.Fatalf("staged upload advanced revision: %s", head.ID)
	}
	request := packfs.RevisionRequest{Operations: []packfs.RevisionOperation{
		{Op: "write", Path: "/tree/staged", UploadID: ticket.ID},
		{Op: "move", Path: "/tree/new", From: &packfs.RevisionSource{Path: "/tree/staged"}},
		{Op: "delete", Path: "/absent"},
	}}
	if _, err := tr.Publish(ctx, base.ID, "batch", request); !errors.Is(err, Missing) {
		t.Fatalf("failed operation must fail publication: %v", err)
	}
	head, err = tr.Open(ctx, "")
	ok(t, err)
	if head.ID != base.ID {
		t.Fatal("a failed operation published a partial batch")
	}
	request.Operations[2].Path = "/tree/original"
	rev, err := tr.Publish(ctx, base.ID, "batch", request)
	ok(t, err)
	replay, err := tr.Publish(ctx, base.ID, "batch", request)
	ok(t, err)
	if rev.ID != replay.ID || rev.Parent != base.ID {
		t.Fatalf("unexpected publication or retry: %+v %+v", rev, replay)
	}
	head, err = tr.Open(ctx, "")
	ok(t, err)
	v, err := head.Lookup("/tree/new")
	ok(t, err)
	var result bytes.Buffer
	ok(t, head.File(&result, v))
	if result.String() != string(payload) {
		t.Fatalf("moved content: %q", result.String())
	}
	for _, p := range []string{"/tree/original", "/tree/staged"} {
		if _, err := head.Lookup(p); !errors.Is(err, Missing) {
			t.Fatalf("expected removal of %s: %v", p, err)
		}
	}
}

func TestDirectoryRoundTripAndReplace(t *testing.T) {
	ctx := t.Context()
	tr := &Tree{DB: store.Disk(t.TempDir()), Root: "zip-v2"}
	base, err := tr.WriteContent(ctx, "/tree/previous", "0", "previous", false, strings.NewReader("replace this"))
	ok(t, err)
	var source bytes.Buffer
	z := zip.NewWriter(&source)
	zipFile, err := z.Create("large")
	ok(t, err)
	large := bytes.Repeat([]byte{33}, packfs.SmallFile+1)
	_, err = zipFile.Write(large)
	ok(t, err)
	_, err = z.Create("empty/")
	ok(t, err)
	ok(t, z.Close())
	rev, err := tr.WriteContent(ctx, "/tree", base.ID, "replace", true, bytes.NewReader(source.Bytes()))
	ok(t, err)
	replay, err := tr.WriteContent(ctx, "/tree", base.ID, "replace", true, bytes.NewReader(source.Bytes()))
	ok(t, err)
	if rev.ID != replay.ID {
		t.Fatal("directory replacement retry created another revision")
	}
	x, err := tr.Open(ctx, rev.ID)
	ok(t, err)
	if _, err := x.Lookup("/tree/previous"); !errors.Is(err, Missing) {
		t.Fatalf("directory replacement left a prior file: %v", err)
	}
	empty, err := x.Lookup("/tree/empty")
	ok(t, err)
	if !empty.Directory {
		t.Fatal("ZIP import lost the empty directory")
	}
	file, err := x.Lookup("/tree/large")
	ok(t, err)
	var output bytes.Buffer
	ok(t, x.File(&output, file))
	if !bytes.Equal(output.Bytes(), large) {
		t.Fatal("import changed file bytes")
	}
	restored, err := tr.Publish(ctx, rev.ID, "restore", packfs.RevisionRequest{
		Operations: []packfs.RevisionOperation{{
			Op: "copy", From: &packfs.RevisionSource{Path: "/tree", Revision: base.ID},
			Path: "/tree", Overwrite: true,
		}},
	})
	ok(t, err)
	x, err = tr.Open(ctx, restored.ID)
	ok(t, err)
	if restored.Parent != rev.ID {
		t.Fatal("restore must advance the current head")
	}
	if _, err := x.Lookup("/tree/large"); !errors.Is(err, Missing) {
		t.Fatalf("restore must remove paths absent from its source: %v", err)
	}
	_, err = x.Lookup("/tree/previous")
	ok(t, err)
}
