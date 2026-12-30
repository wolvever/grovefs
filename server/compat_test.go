package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/testfs"
	"github.com/wolvever/packfs/sdk"
)

type treeEntry struct {
	kind   string // "file", "dir", "symlink"
	sha256 string
	exec   bool
	target string
}

func snapshotDir(t *testing.T, root string, skipUnsafe bool) map[string]treeEntry {
	t.Helper()
	out := map[string]treeEntry{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		mode := d.Type()
		if mode.IsDir() {
			out[rel] = treeEntry{kind: "dir"}
			return nil
		}
		if mode&fs.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			target = filepath.ToSlash(target)
			if skipUnsafe && !packfs.SafeSymlink("/", "/"+rel, target) {
				return nil
			}
			out[rel] = treeEntry{kind: "symlink", target: target}
			return nil
		}
		if !mode.IsRegular() {
			if skipUnsafe {
				return nil
			}
			return fmt.Errorf("unexpected non-regular entry %q: %v", rel, mode)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		out[rel] = treeEntry{
			kind:   "file",
			sha256: hex.EncodeToString(sum[:]),
			exec:   info.Mode()&0111 != 0,
		}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return out
}

func assertTreesEqual(t *testing.T, label string, want, got map[string]treeEntry) {
	t.Helper()
	var diffs []string
	for k, w := range want {
		actual, ok := got[k]
		if !ok {
			diffs = append(diffs, fmt.Sprintf("missing %s (%s)", k, w.kind))
			continue
		}
		if actual != w {
			diffs = append(diffs, fmt.Sprintf("mismatch %s: want=%+v got=%+v", k, w, actual))
		}
	}
	for k, actual := range got {
		if _, ok := want[k]; !ok {
			diffs = append(diffs, fmt.Sprintf("extra %s (%s)", k, actual.kind))
		}
	}
	if len(diffs) > 0 {
		sort.Strings(diffs)
		limit := min(len(diffs), 20)
		t.Fatalf("%s: %d tree differences:\n%s", label, len(diffs), strings.Join(diffs[:limit], "\n"))
	}
}

func TestPureFileCompatibilityCorpus(t *testing.T) {
	ctx := t.Context()
	s, writer, reader := nodes(t, 32)
	src := t.TempDir()

	writeFile := func(rel string, data []byte, mode fs.FileMode) {
		p := filepath.Join(src, filepath.FromSlash(rel))
		must(t, os.MkdirAll(filepath.Dir(p), 0755))
		must(t, os.WriteFile(p, data, mode))
	}

	// Weird clean filenames.
	writeFile("file with spaces.txt", []byte("spaces\n"), 0644)
	writeFile("two  spaces.txt", []byte("double\n"), 0644)
	writeFile("--flag.txt", []byte("leading double dash\n"), 0644)
	writeFile("-f", []byte("single dash\n"), 0644)
	writeFile(".hidden", []byte("dotfile\n"), 0644)
	writeFile("a..b", []byte("double dots\n"), 0644)
	writeFile("caf\u00e9.txt", []byte("nfc unicode\n"), 0644)
	writeFile("中文文件.txt", []byte("cjk content\n"), 0644)
	writeFile("rocket_🚀.txt", []byte("emoji content\n"), 0644)
	writeFile("d1/d2/d3/d4/d5/d6/d7/d8/deep.txt", []byte("deeply nested\n"), 0644)

	// File shapes and sizes.
	writeFile("empty.txt", nil, 0644)
	must(t, os.MkdirAll(filepath.Join(src, "empty-dir", "nested"), 0755))
	writeFile("script.sh", []byte("#!/bin/sh\necho hi\n"), 0755)
	writeFile("plain.txt", []byte("non-executable\n"), 0644)

	rng := rand.New(rand.NewPCG(1337, 4242))
	randBin := make([]byte, 64<<10)
	for i := range randBin {
		randBin[i] = byte(rng.UintN(256))
	}
	writeFile("random.bin", randBin, 0644)
	writeFile("compressible.log", bytes.Repeat([]byte("line of compressible log text\n"), 4400), 0644)

	large := make([]byte, packfs.SmallFile+65537)
	for i := range large {
		large[i] = byte((i*31 + 7) & 0xff)
	}
	writeFile("large.bin", large, 0644)

	// Safe internal relative symlinks.
	writeFile("COPYING", []byte("MIT License\n"), 0644)
	writeFile("sub/leaf.txt", []byte("leaf\n"), 0644)
	must(t, os.Symlink("COPYING", filepath.Join(src, "LICENSE")))
	must(t, os.Symlink("../COPYING", filepath.Join(src, "sub", "up")))
	must(t, os.Symlink("./leaf.txt", filepath.Join(src, "sub", "dot")))
	must(t, os.Symlink("../future.txt", filepath.Join(src, "sub", "dangling")))

	// Out-of-scope entries that must be skipped without aborting.
	must(t, os.Symlink("/usr/bin/env", filepath.Join(src, "ext_abs")))
	must(t, os.Symlink("../../outside", filepath.Join(src, "ext_escape")))
	wantSkipped := 2
	if testfs.FIFO(filepath.Join(src, "named.pipe")) {
		wantSkipped++
	}

	want := snapshotDir(t, src, true)
	cacheDir := t.TempDir()

	// 1. Push -> fresh pull.
	first, err := writer.Sync(ctx, src, "/corpus", packfs.Options{CacheDir: cacheDir})
	must(t, err)
	if first.Skipped != wantSkipped {
		t.Fatalf("got Skipped=%d, want %d", first.Skipped, wantSkipped)
	}
	dstFresh := filepath.Join(t.TempDir(), "fresh")
	_, err = reader.Sync(ctx, dstFresh, "/corpus", packfs.Options{Pull: true, Revision: first.Revision})
	must(t, err)
	assertTreesEqual(t, "sync-pull", want, snapshotDir(t, dstFresh, false))

	// 2. Unchanged re-sync.
	same, err := writer.Sync(ctx, src, "/corpus", packfs.Options{CacheDir: cacheDir})
	must(t, err)
	if same.Added != 0 || same.Removed != 0 || same.Revision != first.Revision || same.Skipped != wantSkipped {
		t.Fatalf("expected no-op resync, got %+v", same)
	}

	// 3. ZIP export -> import -> pull.
	zipFile := filepath.Join(t.TempDir(), "corpus.zip")
	zf, err := os.Create(zipFile)
	must(t, err)
	must(t, reader.Download(ctx, "/corpus", first.Revision, true, zf))
	must(t, zf.Close())
	imp, err := writer.Import(ctx, zipFile, "/imported", packfs.Options{})
	must(t, err)
	dstZip := filepath.Join(t.TempDir(), "imported")
	_, err = reader.Sync(ctx, dstZip, "/imported", packfs.Options{Pull: true, Revision: imp.Revision})
	must(t, err)
	assertTreesEqual(t, "zip-export-import", want, snapshotDir(t, dstZip, false))

	// 4. Freeze -> pull archived revision.
	arc, err := reader.Freeze(ctx, first.Revision)
	must(t, err)
	dstArc := filepath.Join(t.TempDir(), "frozen")
	_, err = reader.Sync(ctx, dstArc, "/corpus", packfs.Options{Pull: true, Revision: arc.ID})
	must(t, err)
	assertTreesEqual(t, "freeze-archive", want, snapshotDir(t, dstArc, false))

	// 5. CAS-cached pull (prime + warm hit).
	casCache := t.TempDir()
	dstCAS1 := filepath.Join(t.TempDir(), "cas1")
	_, err = reader.Sync(ctx, dstCAS1, "/corpus", packfs.Options{Pull: true, Revision: first.Revision, CacheDir: casCache, CASCache: true})
	must(t, err)
	assertTreesEqual(t, "cas-prime", want, snapshotDir(t, dstCAS1, false))

	dstCAS2 := filepath.Join(t.TempDir(), "cas2")
	planCAS, err := reader.Sync(ctx, dstCAS2, "/corpus", packfs.Options{Pull: true, Revision: first.Revision, CacheDir: casCache, CASCache: true})
	must(t, err)
	if planCAS.Reused == 0 {
		t.Fatalf("expected warm CAS checkout to reuse files, got %+v", planCAS)
	}
	assertTreesEqual(t, "cas-warm", want, snapshotDir(t, dstCAS2, false))

	// 6. SyncChanges (edit, chmod, symlink target update, delete) -> incremental pull.
	writeFile("plain.txt", []byte("updated and executable\n"), 0755)
	must(t, os.Chmod(filepath.Join(src, "script.sh"), 0644))
	must(t, os.Remove(filepath.Join(src, "sub", "up")))
	must(t, os.Symlink("./leaf.txt", filepath.Join(src, "sub", "up")))
	must(t, os.Remove(filepath.Join(src, "a..b")))

	second, err := writer.SyncChanges(ctx, src, "/corpus", []string{"plain.txt", "script.sh", "sub/up", "a..b"}, packfs.Options{
		Base:     imp.Revision,
		Delete:   true,
		CacheDir: cacheDir,
	})
	must(t, err)
	if second.Added != 3 || second.Removed != 1 {
		t.Fatalf("unexpected SyncChanges plan: %+v", second)
	}
	want2 := snapshotDir(t, src, true)
	_, err = reader.Sync(ctx, dstFresh, "/corpus", packfs.Options{Pull: true, Delete: true, Revision: second.Revision})
	must(t, err)
	assertTreesEqual(t, "sync-changes-incremental", want2, snapshotDir(t, dstFresh, false))

	must(t, s.Tree("/apps/demo").Check(ctx))
}

func TestDifferentialSyncStateMachine(t *testing.T) {
	ctx := t.Context()
	s, writer, reader := nodes(t, 128)
	refDir := t.TempDir()
	incPull := t.TempDir()
	writeCache := t.TempDir()
	pullCache := t.TempDir()

	rng := rand.New(rand.NewPCG(42, 99))
	dirPool := []string{"alpha", "beta", "gamma", "alpha/sub", "beta/deep/nested"}
	fileNames := []string{"main.go", "notes.txt", "run.sh", "file with space.md", "caf\u00e9.txt", "--dash"}
	linkNames := []string{"lnk_a", "alpha/lnk_b", "beta/lnk_c"}

	listFiles := func() []string {
		var files []string
		for rel, ent := range snapshotDir(t, refDir, false) {
			if ent.kind == "file" {
				files = append(files, rel)
			}
		}
		sort.Strings(files)
		return files
	}
	listDirs := func() []string {
		var dirs []string
		for rel, ent := range snapshotDir(t, refDir, false) {
			if ent.kind == "dir" {
				dirs = append(dirs, rel)
			}
		}
		sort.Strings(dirs)
		return dirs
	}
	listLinks := func() []string {
		var links []string
		for rel, ent := range snapshotDir(t, refDir, false) {
			if ent.kind == "symlink" {
				links = append(links, rel)
			}
		}
		sort.Strings(links)
		return links
	}
	randomBytes := func() []byte {
		switch rng.IntN(5) {
		case 0:
			return nil
		case 1:
			return bytes.Repeat([]byte("abcde"), rng.IntN(40)+1)
		default:
			b := make([]byte, rng.IntN(4096)+1)
			for i := range b {
				b[i] = byte(rng.UintN(256))
			}
			return b
		}
	}

	// Seed initial tree so mutations have targets from step 0.
	must(t, os.MkdirAll(filepath.Join(refDir, "alpha", "sub"), 0755))
	must(t, os.WriteFile(filepath.Join(refDir, "seed.txt"), []byte("seed\n"), 0644))
	plan, err := writer.Sync(ctx, refDir, "/tree", packfs.Options{Delete: true, CacheDir: writeCache})
	must(t, err)
	rev := plan.Revision

	for step := range 60 {
		var leafChanges []string
		leafOnly := false

		switch rng.IntN(8) {
		case 0, 1: // Create or overwrite regular file.
			dir := ""
			if rng.IntN(4) > 0 {
				dir = dirPool[rng.IntN(len(dirPool))]
			}
			name := fileNames[rng.IntN(len(fileNames))]
			rel := name
			if dir != "" {
				rel = dir + "/" + name
			}
			full := filepath.Join(refDir, filepath.FromSlash(rel))
			parent := filepath.Dir(full)
			_, parentExists := os.Stat(parent)
			must(t, os.MkdirAll(parent, 0755))
			mode := fs.FileMode(0644)
			if rng.IntN(3) == 0 {
				mode = 0755
			}
			// Do not replace an existing symlink with a write directly.
			if st, e := os.Lstat(full); e == nil && st.Mode()&fs.ModeSymlink != 0 {
				must(t, os.Remove(full))
			}
			must(t, os.WriteFile(full, randomBytes(), mode))
			if parentExists == nil {
				leafOnly = true
				leafChanges = []string{rel}
			}
		case 2: // Flip executable bit.
			files := listFiles()
			if len(files) == 0 {
				continue
			}
			rel := files[rng.IntN(len(files))]
			full := filepath.Join(refDir, filepath.FromSlash(rel))
			st, e := os.Lstat(full)
			must(t, e)
			mode := fs.FileMode(0755)
			if st.Mode()&0111 != 0 {
				mode = 0644
			}
			must(t, os.Chmod(full, mode))
			leafOnly = true
			leafChanges = []string{rel}
		case 3: // Truncate regular file to 0 bytes.
			files := listFiles()
			if len(files) == 0 {
				continue
			}
			rel := files[rng.IntN(len(files))]
			must(t, os.Truncate(filepath.Join(refDir, filepath.FromSlash(rel)), 0))
			leafOnly = true
			leafChanges = []string{rel}
		case 4: // Create nested directory.
			dir := dirPool[rng.IntN(len(dirPool))]
			must(t, os.MkdirAll(filepath.Join(refDir, filepath.FromSlash(dir)), 0755))
		case 5: // Remove file or directory.
			if rng.IntN(4) == 0 {
				dirs := listDirs()
				if len(dirs) > 0 {
					rel := dirs[rng.IntN(len(dirs))]
					must(t, os.RemoveAll(filepath.Join(refDir, filepath.FromSlash(rel))))
				}
			} else {
				files := listFiles()
				if len(files) > 0 {
					rel := files[rng.IntN(len(files))]
					must(t, os.Remove(filepath.Join(refDir, filepath.FromSlash(rel))))
					leafOnly = true
					leafChanges = []string{rel}
				}
			}
		case 6: // Rename regular file.
			files := listFiles()
			if len(files) == 0 {
				continue
			}
			srcRel := files[rng.IntN(len(files))]
			dstName := fmt.Sprintf("moved_%d.txt", step)
			dstRel := dstName
			if parent := filepath.ToSlash(filepath.Dir(filepath.FromSlash(srcRel))); parent != "." {
				dstRel = parent + "/" + dstName
			}
			must(t, os.Rename(
				filepath.Join(refDir, filepath.FromSlash(srcRel)),
				filepath.Join(refDir, filepath.FromSlash(dstRel)),
			))
		case 7: // Create, retarget, or delete safe relative symlink.
			links := listLinks()
			if len(links) > 0 && rng.IntN(3) == 0 {
				rel := links[rng.IntN(len(links))]
				must(t, os.Remove(filepath.Join(refDir, filepath.FromSlash(rel))))
				leafOnly = true
				leafChanges = []string{rel}
			} else {
				rel := linkNames[rng.IntN(len(linkNames))]
				full := filepath.Join(refDir, filepath.FromSlash(rel))
				parent := filepath.Dir(full)
				_, parentExists := os.Stat(parent)
				must(t, os.MkdirAll(parent, 0755))
				_ = os.Remove(full)
				target := "seed.txt"
				if strings.Contains(rel, "/") {
					target = "../seed.txt"
					if rng.IntN(2) == 0 {
						target = "./missing_local.txt"
					}
				} else if rng.IntN(2) == 0 {
					target = "future_target.txt"
				}
				must(t, os.Symlink(target, full))
				if parentExists == nil {
					leafOnly = true
					leafChanges = []string{rel}
				}
			}
		}

		if leafOnly && len(leafChanges) > 0 && step%2 == 0 {
			p, err := writer.SyncChanges(ctx, refDir, "/tree", leafChanges, packfs.Options{
				Base:     rev,
				Delete:   true,
				CacheDir: writeCache,
			})
			must(t, err)
			rev = p.Revision
		} else {
			p, err := writer.Sync(ctx, refDir, "/tree", packfs.Options{
				Delete:   true,
				CacheDir: writeCache,
			})
			must(t, err)
			rev = p.Revision
		}

		if (step+1)%5 == 0 || step == 59 {
			want := snapshotDir(t, refDir, false)
			fresh := filepath.Join(t.TempDir(), "fresh")
			_, err := reader.Sync(ctx, fresh, "/tree", packfs.Options{Pull: true, Revision: rev})
			must(t, err)
			assertTreesEqual(t, fmt.Sprintf("step-%d-fresh", step), want, snapshotDir(t, fresh, false))

			_, err = reader.Sync(ctx, incPull, "/tree", packfs.Options{Pull: true, Delete: true, Revision: rev, CacheDir: pullCache})
			must(t, err)
			assertTreesEqual(t, fmt.Sprintf("step-%d-incremental", step), want, snapshotDir(t, incPull, false))
		}
	}

	must(t, s.Tree("/apps/demo").Check(ctx))
}
