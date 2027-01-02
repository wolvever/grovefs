package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestSnapshotSpill(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	t.Setenv("PACKFS_TMPDIR", tmp)
	tr, _, _ := mappedTree(t, false)
	root := t.TempDir()
	tr.SourceDB = store.Disk(root)
	// Repeated references exercise raw ZIP members without a large input.
	var pack bytes.Buffer
	z := zip.NewWriter(&pack)
	w, err := z.CreateHeader(&zip.FileHeader{Name: "base", Method: zip.Store})
	ok(t, err)
	payload := bytes.Repeat([]byte{17}, 1<<20)
	_, err = w.Write(payload)
	ok(t, err)
	ok(t, z.Close())
	base, err := tr.WriteContent(ctx, "/", "0", "seed", true, &pack)
	ok(t, err)
	x, err := tr.Open(ctx, base.ID)
	ok(t, err)
	v, err := x.Lookup("/base")
	ok(t, err)
	count := snapshotBlock/len(payload) + 1
	if os.Getenv("PACKFS_BENCH") != "" {
		count = api.PackLimit/len(payload) + 1
	}
	for i := 1; i < count; i++ {
		v.Path = fmt.Sprintf("/file%d", i)
		ok(t, x.Set(v))
	}
	rev, err := x.Commit("copies", api.Hash([]byte("copies")))
	ok(t, err)
	r, err := tr.ExportSnapshot(ctx, rev.ID, "release")
	ok(t, err)
	again, err := tr.ExportSnapshot(ctx, rev.ID, "release")
	ok(t, err)
	if r != again {
		t.Fatal("retry receipt differs")
	}
	if _, err := tr.ExportSnapshot(ctx, base.ID, "release"); !errors.Is(err, Conflict) {
		t.Fatal("replaced a release", err)
	}
	files, err := os.ReadDir(tmp)
	ok(t, err)
	if len(files) != 0 {
		t.Fatal("left temporary files")
	}
	f, err := os.Open(filepath.Join(root, r.Key))
	ok(t, err)
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	ok(t, err)
	if n <= int64(count*len(payload)) || hex.EncodeToString(h.Sum(nil)) != r.SHA256 {
		t.Fatal("incorrect output length or hash", n)
	}
	zr, err := zip.NewReader(f, n)
	ok(t, err)
	if len(zr.File) != count {
		t.Fatal("missing members")
	}
	for _, member := range zr.File {
		stream, err := member.Open()
		ok(t, err)
		h.Reset()
		_, err = io.Copy(h, stream)
		ok(t, stream.Close())
		ok(t, err)
		if hex.EncodeToString(h.Sum(nil)) != v.Digest {
			t.Fatal("wrong member", member.Name)
		}
	}
	t.Logf("verified %d members and %d ZIP bytes", count, n)
}

func TestSnapshotSpillFailure(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("PACKFS_TMPDIR", tmp)
	var b snapshotBuffer
	b.sums = make([][sha256.Size]byte, snapshotLimit/snapshotBlock)
	if _, err := b.Write([]byte{0}); !errors.Is(err, api.TooLarge) {
		t.Fatal("output limit", err)
	}
	payload := make([]byte, snapshotBlock)
	db := store.Disk(t.TempDir())
	for _, mode := range []string{"changed", "truncated", "closed", "canceled"} {
		var out snapshotBuffer
		defer out.discard()
		_, err := out.Write(payload)
		ok(t, err)
		if out.file != nil {
			t.Fatal("early spill")
		}
		_, err = out.Write([]byte("end"))
		ok(t, err)
		if out.file == nil {
			t.Fatal("missing spill")
		}
		info, err := out.file.Stat()
		ok(t, err)
		if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
			t.Fatal("temporary file is not private")
		}
		ctx, cancel := context.WithCancel(t.Context())
		switch mode {
		case "changed":
			_, err = out.file.WriteAt([]byte{1}, snapshotBlock-1)
		case "truncated":
			err = out.file.Truncate(1)
		case "closed":
			err = out.file.Close()
		case "canceled":
			cancel()
		}
		ok(t, err)
		_, err = out.publish(ctx, db, "release.zip", nil)
		cancel()
		if err == nil {
			t.Fatal("published bad spill", mode)
		}
		out.discard()
		if _, err = os.Stat(filepath.Join(string(db), "release.zip")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("visible partial release", mode)
		}
	}
	files, err := os.ReadDir(tmp)
	ok(t, err)
	if len(files) != 0 {
		t.Fatal("left failed spill")
	}
}
