package server

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	base "github.com/wolvever/base-go/sdk"
	"github.com/wolvever/packfs/sdk"
)

func TestMissingRetainedMetadata(t *testing.T) {
	for _, kind := range []string{"head", "view", "page"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			s, c, r := nodes(t, 1)
			tr := s.Tree("/apps/demo")
			rev, err := c.Seed(ctx, map[string][]byte{"file": []byte("keep")})
			must(t, err)
			arc, err := c.Freeze(ctx, rev.ID)
			must(t, err)
			x, err := tr.Open(ctx, "")
			must(t, err)
			_, err = r.Stat(ctx, "/absent", "")
			status(t, err, 404)
			var backup bytes.Buffer
			must(t, tr.BackupMetadata(ctx, &backup))
			key := map[string]string{"head": "head", "view": "views/" + rev.ID, "page": x.Pages[0].Key}[kind]
			must(t, tr.DB.Delete(ctx, tr.Key(key)))
			unavailable := func(e error) {
				t.Helper()
				var api *base.APIError
				if !errors.As(e, &api) || api.StatusCode != 500 || api.Code != "MetadataUnavailable" {
					t.Fatalf("expected explicit storage failure, got %v", e)
				}
			}
			_, err = r.Stat(ctx, "/file", "")
			unavailable(err)
			_, err = c.WriteContent(ctx, "/file", rev.ID, packfs.Token(), false, bytes.NewBufferString("other"), 5)
			unavailable(err)
			local := t.TempDir()
			path := filepath.Join(local, "local")
			must(t, os.WriteFile(path, []byte("local"), 0600))
			_, err = r.Sync(ctx, local, "/", packfs.Options{Pull: true, Delete: true})
			unavailable(err)
			got, err := os.ReadFile(path)
			must(t, err)
			if string(got) != "local" {
				t.Fatal("changed local data")
			}
			var b bytes.Buffer
			must(t, c.Download(ctx, "/file", arc.ID, false, &b))
			if b.String() != "keep" {
				t.Fatal("archive unreadable")
			}
			must(t, tr.RestoreMetadata(ctx, bytes.NewReader(backup.Bytes()), int64(backup.Len())))
			b.Reset()
			must(t, r.Download(ctx, "/file", rev.ID, false, &b))
			if b.String() != "keep" {
				t.Fatal("recovery lost bytes")
			}
		})
	}
}
