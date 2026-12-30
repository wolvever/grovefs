package server

import (
	"bytes"
	"testing"

	"github.com/wolvever/packfs/sdk"
)

// Staged bytes must stay private until the caller publishes a revision.
func TestClientStagedUpload(t *testing.T) {
	ctx := t.Context()
	_, writer, reader := nodes(t, 3)
	data := []byte("staged content")
	file := packfs.File{Path: "/sub/file", Size: int64(len(data)), Digest: packfs.Hash(data)}
	plan := packfs.Upload{Operation: packfs.Operation{Path: file.Path}, Parts: []packfs.Part{
		{Kind: "blob", Size: file.Size, Digest: file.Digest, File: &file},
	}}
	initial, err := writer.BeginUpload(ctx, plan)
	must(t, err)
	resumed, err := reader.ResumeUpload(ctx, initial.ID, plan)
	must(t, err)
	_, err = reader.PutPart(ctx, resumed, 0, bytes.NewReader(data), file.Size)
	must(t, err)
	_, err = writer.Stat(ctx, file.Path, "")
	status(t, err, 404)
	revision, err := writer.Publish(ctx, "0", packfs.Token(), packfs.RevisionRequest{Operations: []packfs.RevisionOperation{
		{Op: "write", Path: file.Path, UploadID: initial.ID},
	}})
	must(t, err)
	children, err := reader.ListPage(ctx, "/", revision.ID, "", false, 10)
	must(t, err)
	if len(children.Files) != 1 || children.Files[0].Path != "/sub" {
		t.Fatal(children)
	}
	var out bytes.Buffer
	must(t, reader.Download(ctx, file.Path, revision.ID, &out))
	if !bytes.Equal(data, out.Bytes()) {
		t.Fatal("staged content changed")
	}
}
