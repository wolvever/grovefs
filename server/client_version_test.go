package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

// A server can withdraw the test API without breaking a checkout or restore.
func TestClientVersionIsolation(t *testing.T) {
	ctx := t.Context()
	for _, version := range []string{"v2", "v1"} {
		t.Run(version, func(t *testing.T) {
			t.Setenv("PACKFS_API_VERSION", "")
			s := Server{Token: packfs.Token(), DB: store.Disk(t.TempDir()), Prefix: "client", Keep: 1}
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.URL.Path, "/api/"+version+"/") || r.Header.Get("Version") != version {
					t.Errorf("unexpected %s %s with version %s", r.Method, r.URL.Path, r.Header.Get("Version"))
					http.NotFound(w, r)
					return
				}
				s.ServeHTTP(w, r)
			}))
			defer h.Close()
			var opts []packfs.ClientOption
			if version == "v1" {
				opts = append(opts, packfs.WithAPIVersion(version))
			}
			c, err := packfs.New(h.URL, s.Token, "/", opts...)
			must(t, err)
			if c.APIVersion() != version {
				t.Fatal(c.APIVersion())
			}
			// A process-level change must not switch a live client's requests.
			t.Setenv("PACKFS_API_VERSION", "invalid")
			dir := t.TempDir()
			file := filepath.Join(dir, "file")
			must(t, os.WriteFile(file, []byte("before"), 0600))
			initial, err := c.Sync(ctx, dir, "/src", packfs.Options{})
			must(t, err)
			archive, err := c.Freeze(ctx, initial.Revision)
			must(t, err)
			must(t, os.WriteFile(file, []byte("after"), 0600))
			updated, err := c.SyncChanges(ctx, dir, "/src", []string{"file"}, packfs.Options{Base: initial.Revision})
			must(t, err)
			_, err = c.Revision(ctx, initial.Revision)
			status(t, err, 404)
			_, id, err := c.StatWithRevision(ctx, "/src/file", archive.ID)
			must(t, err)
			if id != archive.ID {
				t.Fatal(id)
			}
			restored, err := c.Apply(ctx, "copy", packfs.Operation{Path: "/src", To: "/src", Revision: archive.ID, Base: updated.Revision, Overwrite: true})
			must(t, err)
			var content bytes.Buffer
			must(t, c.Download(ctx, "/src/file", restored.ID, false, &content))
			if content.String() != "before" {
				t.Fatal(content.String())
			}
		})
	}
}

func TestClientStagedUpload(t *testing.T) {
	t.Setenv("PACKFS_API_VERSION", "")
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
	must(t, reader.Download(ctx, file.Path, revision.ID, false, &out))
	if !bytes.Equal(data, out.Bytes()) {
		t.Fatal("staged content changed")
	}
}
