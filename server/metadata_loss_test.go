package server

import (
	"bytes"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	base "github.com/wolvever/base-go/sdk"
	"github.com/wolvever/packfs/internal/store"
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
			unavailable(c.Download(ctx, "/file", rev.ID, &b))
			must(t, tr.RestoreMetadata(ctx, bytes.NewReader(backup.Bytes()), int64(backup.Len())))
			b.Reset()
			must(t, r.Download(ctx, "/file", rev.ID, &b))
			if b.String() != "keep" {
				t.Fatal("recovery lost bytes")
			}
		})
	}
}

// Check the length before restore. A later truncation or same-size
// replacement must still fail both preview and checkout.
func TestRecoveredRootRequiresPayloadVerification(t *testing.T) {
	ctx := t.Context()
	s, _, reader := nodes(t, 2)
	tr := s.Tree("/apps/demo")
	data := []byte("trusted")
	rev, err := tr.WriteContent(ctx, "/index", "0", packfs.Token(), false, bytes.NewReader(data))
	must(t, err)
	x, err := tr.Open(ctx, rev.ID)
	must(t, err)
	entry, err := x.Lookup("/index")
	must(t, err)
	key := tr.Key(entry.Data[0].Key)
	var backup bytes.Buffer
	must(t, tr.BackupMetadata(ctx, &backup))
	replace := func(b []byte) {
		t.Helper()
		must(t, tr.DB.Delete(ctx, key))
		must(t, tr.DB.Put(ctx, key, bytes.NewReader(b), int64(len(b)), ""))
	}
	dest := filepath.Join(t.TempDir(), "checkout")
	pull := func() error {
		_, err := reader.Sync(ctx, dest, "/", packfs.Options{Pull: true, Revision: rev.ID})
		return err
	}
	for _, bad := range [][]byte{[]byte("changed"), data[:3]} {
		must(t, tr.DB.Delete(ctx, tr.Key("head")))
		replace(bad)
		restore := func() error {
			return tr.RestoreMetadata(ctx, bytes.NewReader(backup.Bytes()), int64(backup.Len()))
		}
		if len(bad) < len(data) {
			if err := restore(); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatal("expected short object", err)
			}
			if _, _, err := store.Read(ctx, tr.DB, tr.Key("head")); !errors.Is(err, store.Missing) {
				t.Fatal("unexpected head", err)
			}
			replace(data)
			must(t, restore())
			replace(bad)
			if !errors.Is(tr.Check(ctx), io.ErrUnexpectedEOF) {
				t.Fatal("missed truncation after recovery")
			}
		} else {
			must(t, restore())
			must(t, tr.Check(ctx))
		}
		if tr.CheckContent(ctx) == nil {
			t.Fatal("verified damaged content")
		}
		req := httptest.NewRequest("GET", "/api/v2/files/content?path=/index", nil)
		req.Header.Set("X-PackFS-Root", "/apps/demo")
		req.Header.Set("Authorization", "Bearer "+s.Token)
		req.Header.Set("Range", "bytes=0-0")
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != 500 {
			t.Fatalf("preview of damaged file returned %d", rec.Code)
		}
		if pull() == nil {
			t.Fatal("accepted damaged payload")
		}
		if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("partial checkout visible", err)
		}
	}
	replace(data)
	must(t, pull())
	got, err := os.ReadFile(filepath.Join(dest, "index"))
	must(t, err)
	if !bytes.Equal(got, data) {
		t.Fatal("repaired payload differs from original")
	}
}
