package server

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wolvever/packfs/sdk"
)

// Use the wire protocol independently of directory scan checks.
func TestLimitsAndNames(t *testing.T) {
	ctx := t.Context()
	_, a, b := nodes(t, 5)
	u := packfs.Upload{Operation: packfs.Operation{Path: "/"}, FileCount: 400000}
	_, e := a.Begin(ctx, u)
	status(t, e, 413)
	u.FileCount = 0
	u.Parts = []packfs.Part{{Kind: "blob", Size: 1, Digest: packfs.Hash(nil), File: &packfs.File{Path: "/large", Size: packfs.MaxFileSize + 1}}}
	_, e = a.Begin(ctx, u)
	status(t, e, 413)
	names := []string{"中 文/雪❄️ ?#%+.txt", "trailing.", "+plus/%2F", "a&b={c}", "dir/" + strings.Repeat("a", 1050), strings.Repeat("x", 2047)}
	files := map[string][]byte{}
	for _, n := range names {
		files[n] = []byte(n)
	}
	v, e := a.Seed(ctx, files)
	must(t, e)
	for _, name := range names {
		var out bytes.Buffer
		must(t, b.Download(ctx, "/"+name, v.ID, false, &out))
		if out.String() != name {
			t.Fatal("incorrect path round trip")
		}
	}
	for _, n := range []string{"/bad\tname", "/bad\x1f", "/a//b", "/x/../bad", "/" + strings.Repeat("x", 2048), "/bad:name", "/C:\\path"} {
		_, e = b.Apply(ctx, "create", packfs.Operation{Path: n})
		status(t, e, 400)
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for i := range 2 {
		w, e := z.Create(fmt.Sprint(i))
		must(t, e)
		_, e = w.Write([]byte("test"))
		must(t, e)
	}
	must(t, z.Close())
	u.FileCount = 1
	u.Parts = []packfs.Part{{Kind: "zip", Size: int64(buf.Len()), Digest: packfs.Hash(buf.Bytes())}}
	ticket, e := a.Begin(ctx, u)
	must(t, e)
	must(t, b.Put(ctx, ticket, 0, bytes.NewReader(buf.Bytes()), int64(buf.Len())))
	_, e = a.Commit(ctx, ticket.ID)
	status(t, e, 400)
	h, e := a.History(ctx)
	must(t, e)
	if len(h) != 1 || h[0].ID != v.ID {
		t.Fatal("rejected request changed the head")
	}
}

func TestImportExcludedTree(t *testing.T) {
	_, a, b := nodes(t, 4)
	ctx := t.Context()
	name := filepath.Join(t.TempDir(), "source.zip")
	f, e := os.Create(name)
	must(t, e)
	z := zip.NewWriter(f)
	for _, k := range []string{"src/app.js", "src/node_modules/pkg/lib.js"} {
		w, err := z.Create(k)
		must(t, err)
		_, err = w.Write([]byte(k))
		must(t, err)
	}
	must(t, z.Close())
	must(t, f.Close())
	p, e := a.Import(ctx, name, "/", packfs.Options{Exclude: func(name string) bool {
		return name == "src/node_modules"
	}})
	must(t, e)
	page, e := b.Walk(ctx, "/", p.Revision)
	must(t, e)
	if p.Packs != 1 || len(page.Files) != 2 || page.Files[1].Path != "/src/app.js" {
		t.Fatal("import did not respect the excluded directory")
	}
}

func TestImportAndParallelCommit(t *testing.T) {
	ctx := t.Context()
	_, a, b := nodes(t, 4)
	zipPath := filepath.Join(t.TempDir(), "tree.zip")
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	_, err := z.Create("empty/")
	must(t, err)
	for i := range 130 {
		header := &zip.FileHeader{Name: fmt.Sprintf("src/f%03d", i), Method: zip.Deflate}
		if i == 0 {
			header.SetMode(0755)
		}
		if i == 129 {
			header.Method = zip.Store
		}
		dst, e := z.CreateHeader(header)
		must(t, e)
		_, e = fmt.Fprintf(dst, "body-%03d", i)
		must(t, e)
	}
	must(t, z.Close())
	must(t, os.WriteFile(zipPath, buf.Bytes(), 0600))
	opts := packfs.Options{CacheDir: t.TempDir()}
	p, err := a.Import(ctx, zipPath, "/work", opts)
	must(t, err)
	v, err := b.Stat(ctx, "/work/src/f000", p.Revision)
	must(t, err)
	if !v.Executable || v.Digest != packfs.Hash([]byte("body-000")) {
		t.Fatal(v)
	}
	v, err = b.Stat(ctx, "/work/empty", p.Revision)
	must(t, err)
	if !v.Directory {
		t.Fatal(v)
	}
	again, err := a.Import(ctx, zipPath, "/work", opts)
	must(t, err)
	if again.Sent != 0 || again.Revision != p.Revision {
		t.Fatal("repeat import", again)
	}
	// Change the last stored entry without updating its CRC.
	corrupted := bytes.Replace(buf.Bytes(), []byte("body-129"), []byte("body-128"), 1)
	must(t, os.WriteFile(zipPath, corrupted, 0600))
	if _, err = a.Import(ctx, zipPath, "/bad", opts); err == nil {
		t.Fatal("import accepted a corrupt entry")
	}
	// Supply only regular files to the wire protocol. The final entry must
	// fail even if earlier workers have already verified their own files.
	buf.Reset()
	z = zip.NewWriter(&buf)
	for i := range 130 {
		w, e := z.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("item%d", i), Method: zip.Store})
		must(t, e)
		_, e = fmt.Fprintf(w, "body-%03d", i)
		must(t, e)
	}
	must(t, z.Close())
	corrupted = bytes.Replace(buf.Bytes(), []byte("body-129"), []byte("body-128"), 1)
	size := int64(len(corrupted))
	ticket, err := b.Begin(ctx, packfs.Upload{Operation: packfs.Operation{Path: "/target", Base: p.Revision}, FileCount: 130, Parts: []packfs.Part{{Kind: "zip", Size: size, Digest: packfs.Hash(corrupted)}}})
	must(t, err)
	must(t, a.Put(ctx, ticket, 0, bytes.NewReader(corrupted), size))
	_, err = b.Commit(ctx, ticket.ID)
	status(t, err, 400)
	history, err := a.History(ctx)
	must(t, err)
	if len(history) != 1 || history[0].ID != p.Revision {
		t.Fatal("failed upload published a revision")
	}
}

func TestImportConflictingPaths(t *testing.T) {
	_, client, _ := nodes(t, 2)
	name := filepath.Join(t.TempDir(), "input.zip")
	for _, names := range [][]string{{"x", "x"}, {"x", "x/y"}, {"x/y", "x"}, {"empty/", "empty"}, {"../a"}, {"a/../b"}} {
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		for _, name := range names {
			_, err := z.Create(name)
			must(t, err)
		}
		must(t, z.Close())
		must(t, os.WriteFile(name, buf.Bytes(), 0600))
		if _, err := client.Import(t.Context(), name, "/src", packfs.Options{}); err == nil {
			t.Fatal("accepted paths", names)
		}
	}
}

func TestStress(t *testing.T) {
	dir := os.Getenv("PACKFS_STRESS")
	if dir == "" {
		t.Skip("provide a test directory with more than 200000 files")
	}
	ctx := t.Context()
	_, a, b := nodes(t, 5)
	start := time.Now()
	_, e := a.Sync(ctx, dir, "/all", packfs.Options{})
	if !errors.Is(e, packfs.TooManyFiles) {
		t.Fatal(e)
	}
	t.Log("SDK reject", time.Since(start))
	h, e := a.History(ctx)
	must(t, e)
	if len(h) != 0 {
		t.Fatal("unexpected upload")
	}
	start = time.Now()
	p, e := a.Sync(ctx, dir, "/all", packfs.Options{Exclude: func(s string) bool { return s == "node_modules" }})
	must(t, e)
	if p.Packs != 1 || p.Added != 2 {
		t.Fatal(p)
	}
	t.Log("excluded", p, time.Since(start))
	// Omit the count as a legacy client might. Reject the actual ZIP contents.
	u := packfs.Upload{Operation: packfs.Operation{Path: "/all"}}
	var payload [][]byte
	start = time.Now()
	for i := range 40 {
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		for j := range packfs.MaxEntries {
			_, e = z.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("node_modules/d%02d/p%05d.js", i, j)})
			must(t, e)
		}
		must(t, z.Close())
		payload = append(payload, buf.Bytes())
		u.Parts = append(u.Parts, packfs.Part{Kind: "zip", Size: int64(buf.Len()), Digest: packfs.Hash(buf.Bytes())})
	}
	ticket, e := a.Begin(ctx, u)
	must(t, e)
	var total int
	for i, d := range payload {
		must(t, b.Put(ctx, ticket, i, bytes.NewReader(d), int64(len(d))))
		total += len(d)
	}
	commit := time.Now()
	_, e = b.Commit(ctx, ticket.ID)
	status(t, e, 413)
	t.Log("server reject 400000", total, "bytes", time.Since(start), "commit", time.Since(commit))
	h, e = b.History(ctx)
	must(t, e)
	if len(h) != 1 || h[0].ID != p.Revision {
		t.Fatal("rejected upload published")
	}
}

func TestHugeBlob(t *testing.T) {
	if os.Getenv("PACKFS_BLOB") == "" {
		t.Skip("requires 32 GiB free space")
	}
	srv, c, r := nodes(t, 4)
	ctx := t.Context()
	name := filepath.Join(t.TempDir(), "data")
	f, e := os.Create(name)
	must(t, e)
	size := int64(10<<30) + 17
	zip64 := os.Getenv("PACKFS_BLOB") == "zip64"
	if zip64 {
		size = int64(4<<30) + 17
	}
	for _, off := range []int64{0, 1 << 20, (64 << 20) - 2, (4 << 30) - 2, size - 5} {
		_, e = f.WriteAt([]byte("hello"), off)
		must(t, e)
	}
	must(t, f.Close())
	start := time.Now()
	p, e := c.Sync(ctx, name, "/data", packfs.Options{})
	must(t, e)
	t.Log("push", time.Since(start), p)
	if p.Blobs != int((size+packfs.PackLimit-1)/packfs.PackLimit) || p.Packs != 0 || p.Sent != size {
		t.Fatal(p)
	}
	tx, e := srv.Tree("/apps/demo").Open(ctx, p.Revision)
	must(t, e)
	stored, e := tx.Lookup("/data")
	must(t, e)
	if len(stored.Data) != 1 || stored.Data[0].Length != size || stored.Data[0].Offset != 0 {
		t.Fatal("large file was not consolidated")
	}
	t.Log("stored objects", len(stored.Data))
	s, e := r.Stat(ctx, "/data", p.Revision)
	must(t, e)
	h := sha256.New()
	start = time.Now()
	must(t, r.Download(ctx, "/data", p.Revision, false, h))
	t.Log("download", time.Since(start))
	if s.Size != size || s.Digest != hex.EncodeToString(h.Sum(nil)) {
		t.Fatal("blob mismatch")
	}
	if zip64 {
		start = time.Now()
		v, e := c.Freeze(ctx, p.Revision)
		must(t, e)
		t.Log("freeze", time.Since(start))
		target := filepath.Join(t.TempDir(), "source.zip")
		f, e := os.Create(target)
		must(t, e)
		start = time.Now()
		must(t, r.Download(ctx, "/", v.ID, true, f))
		must(t, f.Close())
		t.Log("zip download", time.Since(start))
		z, e := zip.OpenReader(target)
		must(t, e)
		defer z.Close()
		if len(z.File) != 1 || z.File[0].Name != "data" || z.File[0].UncompressedSize64 != uint64(size) {
			t.Fatal("unexpected ZIP64 record")
		}
		payload, e := z.File[0].Open()
		must(t, e)
		h.Reset()
		n, e := io.Copy(h, payload)
		must(t, e)
		must(t, payload.Close())
		if n != size || hex.EncodeToString(h.Sum(nil)) != s.Digest {
			t.Fatal("ZIP64 content mismatch")
		}
		t.Log("ZIP64 verified", n)
		return
	}
	start = time.Now()
	f, e = os.OpenFile(name, os.O_WRONLY, 0)
	must(t, e)
	_, e = f.WriteAt([]byte{1}, 4<<30)
	must(t, e)
	must(t, f.Close())
	p, e = c.Sync(ctx, name, "/data", packfs.Options{DryRun: true})
	must(t, e)
	t.Log("one byte edit dry run", p, time.Since(start))
	if p.Bytes != size || p.Blobs != int((size+packfs.PackLimit-1)/packfs.PackLimit) || p.Packs != 0 || p.Sent != 0 {
		t.Fatal("missed large file edit")
	}
}
func TestAutomaticPacks(t *testing.T) {
	ctx := t.Context()
	_, a, b := nodes(t, 4)
	files := make(map[string][]byte)
	for i := 0; i <= packfs.MaxEntries; i++ {
		files[fmt.Sprintf("dir/%05d", i)] = []byte("test")
	}
	v, e := a.Seed(ctx, files)
	must(t, e)
	page, e := b.Walk(ctx, "/", v.ID)
	must(t, e)
	if len(page.Files) != packfs.MaxEntries+2 {
		t.Fatal("missing files in second pack")
	}
	small := t.TempDir()
	must(t, os.WriteFile(filepath.Join(small, "x"), []byte("x"), 0644))
	must(t, os.WriteFile(filepath.Join(small, "y"), bytes.Repeat([]byte("y"), packfs.SmallFile+1), 0644))
	p, e := a.Sync(ctx, small, "/dir2", packfs.Options{DryRun: true})
	must(t, e)
	if p.Packs != 1 || p.Blobs != 1 || p.Sent != 0 || p.Revision != v.ID {
		t.Fatal(p)
	}
	after, e := b.Sync(ctx, small, "/dir2", packfs.Options{})
	must(t, e)
	if after.Packs != p.Packs || after.Blobs != p.Blobs || after.Sent == 0 {
		t.Fatal(after)
	}
}
func TestBalancedDirectoryGrowth(t *testing.T) {
	s, c, other := nodes(t, 12)
	ctx := t.Context()
	files := map[string][]byte{}
	for i := range 512 {
		files[fmt.Sprintf("p%04d", i)] = []byte{byte(i)}
	}
	first, e := c.Seed(ctx, files)
	must(t, e)
	for _, name := range []string{"/a", "/b", "/c"} {
		_, e := other.Apply(ctx, "create", packfs.Operation{Path: name})
		must(t, e)
	}
	tree := s.Tree("/apps/demo")
	x, e := tree.Open(ctx, "")
	must(t, e)
	if len(x.Pages) != 2 || x.Counts.Files != 515 {
		t.Fatalf("unexpected page growth: %d pages, %d files", len(x.Pages), x.Counts.Files)
	}
	_, e = c.Apply(ctx, "move", packfs.Operation{Path: "/a", To: "/nested/renamed"})
	must(t, e)
	_, e = other.Apply(ctx, "copy", packfs.Operation{Path: "/b", To: "/nested/copy"})
	must(t, e)
	x, e = tree.Open(ctx, "")
	must(t, e)
	if x.Counts.Files != 516 || x.Counts.Directories != 1 {
		t.Fatal(x.Counts)
	}
	_, e = c.Apply(ctx, "delete", packfs.Operation{Path: "/nested", Recursive: true})
	must(t, e)
	x, e = tree.Open(ctx, "")
	must(t, e)
	if x.Counts.Files != 514 || x.Counts.Directories != 0 {
		t.Fatal(x.Counts)
	}
	original, e := other.Walk(ctx, "/", first.ID)
	must(t, e)
	if len(original.Files) != 512 {
		t.Fatal("original tree changed")
	}
}

// Run this separately from the Git trace. It includes the SDK's local file scan.
func TestFullDirectory(t *testing.T) {
	if os.Getenv("PACKFS_FULL_DIR") == "" {
		t.Skip("creates 200000 hard links on a local filesystem")
	}
	ctx := t.Context()
	_, a, b := nodes(t, 5)
	dir := t.TempDir()
	for i := 0; i < packfs.MaxFiles/500; i++ {
		sub := filepath.Join(dir, fmt.Sprintf("dep%04d", i))
		must(t, os.Mkdir(sub, 0755))
		seed := filepath.Join(sub, "0.js")
		must(t, os.WriteFile(seed, []byte(fmt.Sprintf("export default %d", i)), 0644))
		for j := 1; j < 500; j++ {
			must(t, os.Link(seed, filepath.Join(sub, fmt.Sprintf("%d.js", j))))
		}
	}
	upload := func(label string, count, packs int) packfs.Plan {
		start := time.Now()
		p, err := a.Sync(ctx, dir, "/", packfs.Options{})
		must(t, err)
		t.Log(label, time.Since(start), p)
		if p.Added != count || p.Packs != packs || p.Blobs != 0 || p.Removed != 0 {
			t.Fatal(p)
		}
		return p
	}
	first := upload("first", packfs.MaxFiles+packfs.MaxFiles/500+1, packfs.MaxFiles/packfs.MaxEntries)
	if v := upload("unchanged", 0, 0); v.Sent != 0 || v.Revision != first.Revision {
		t.Fatal("no-op changed revision")
	}
	name := "dep0399/499.js"
	file := filepath.Join(dir, name)
	must(t, os.Remove(file))
	must(t, os.WriteFile(file, []byte("changed"), 0644))
	after := upload("edit", 1, 1)
	_, err := b.Apply(ctx, "create", packfs.Operation{Path: "/extra.js"})
	status(t, err, 413)
	for rev, want := range map[string]string{first.Revision: "export default 399", after.Revision: "changed", "": "changed"} {
		var out bytes.Buffer
		must(t, b.Download(ctx, "/"+name, rev, false, &out))
		if out.String() != want {
			t.Fatal("unexpected content at", rev)
		}
	}
}
