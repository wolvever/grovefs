package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// Count store calls, including misses and conflicts. Byte totals cover GET
// bodies consumed and successful PUTs, excluding LIST responses and headers.
type releaseMeter struct {
	*store.S3
	get, sourceGet, ranges, readBytes atomic.Int64
	put, sourcePut, storedBytes, list atomic.Int64
}

func (m *releaseMeter) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	m.get.Add(1)
	if off != 0 || n >= 0 {
		m.ranges.Add(1)
	}
	if strings.HasPrefix(key, "source_code/") {
		m.sourceGet.Add(1)
	}
	r, tag, err := m.S3.Get(ctx, key, off, n)
	if err != nil {
		return nil, tag, err
	}
	return meteredBody{r, &m.readBytes}, tag, nil
}

func (m *releaseMeter) Put(ctx context.Context, key string, r io.Reader, n int64, match string) error {
	_, err := m.PutTagged(ctx, key, r, n, match)
	return err
}

func (m *releaseMeter) PutTagged(ctx context.Context, key string, r io.Reader, n int64, match string) (string, error) {
	m.put.Add(1)
	if strings.HasPrefix(key, "source_code/") {
		m.sourcePut.Add(1)
	}
	tag, err := m.S3.PutTagged(ctx, key, r, n, match)
	if err == nil {
		m.storedBytes.Add(n)
	}
	return tag, err
}

func (m *releaseMeter) Walk(ctx context.Context, prefix string, fn func(string, time.Time) error) error {
	m.list.Add(1)
	return m.S3.Walk(ctx, prefix, fn)
}

func (m *releaseMeter) report(t *testing.T, phase string, index, files int, hash string, start time.Time) {
	ms := float64(time.Since(start)) / float64(time.Millisecond)
	public := m.sourcePut.Swap(0)
	t.Logf("RELEASE %s", JSON(map[string]any{
		"phase": phase, "index": index, "files": files, "inputSHA256": hash, "ms": ms,
		"get": m.get.Swap(0), "sourceGet": m.sourceGet.Swap(0), "ranges": m.ranges.Swap(0),
		"readBytes": m.readBytes.Swap(0), "put": m.put.Swap(0), "sourcePut": public,
		"storedBytes": m.storedBytes.Swap(0), "list": m.list.Swap(0),
	}))
	if public != 0 && phase != "export" && phase != "retry" {
		t.Fatal("unexpected public write")
	}
}

func releaseInput(t *testing.T, paths []string, index int) []byte {
	if len(paths) != 0 {
		info, err := os.Lstat(paths[index])
		ok(t, err)
		if info.Name() != fmt.Sprintf("%03d.zip", index) || !info.Mode().IsRegular() || info.Size() > api.PackLimit {
			t.Fatal("expected consecutive regular ZIPs up to 64 MiB from 000.zip")
		}
		raw, err := os.ReadFile(paths[index])
		ok(t, err)
		return raw
	}
	var raw bytes.Buffer
	w := zip.NewWriter(&raw)
	// Interleave eight directories so different metadata pages share ranges.
	for i := index; i < 4*pageSize+32+index; i++ {
		f, err := w.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("d%d/f%05d", i%8, i), Method: zip.Store})
		ok(t, err)
		edit := 0
		if i%1024 == 7 {
			edit = index
		}
		_, err = fmt.Fprintf(f, "content %d edit %d", i, edit)
		ok(t, err)
	}
	ok(t, w.Close())
	return raw.Bytes()
}

type releaseFile struct {
	digest     [sha256.Size]byte
	executable bool
}

// Independently decode all regular files. A non-nil previous index requests
// an incremental upload with changed ZIP members and explicit removals.
func releaseIndex(t *testing.T, raw []byte, previous map[string]releaseFile) (map[string]releaseFile, []byte, []string) {
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	ok(t, err)
	files := make(map[string]releaseFile)
	var patch bytes.Buffer
	w := zip.NewWriter(&patch)
	var total uint64
	for _, f := range z.File {
		if f.Mode().IsDir() {
			continue
		}
		if _, dup := files[f.Name]; dup || !f.Mode().IsRegular() || f.UncompressedSize64 > api.PackLimit-total {
			t.Fatal("invalid release member or decoded source exceeds 64 MiB")
		}
		total += f.UncompressedSize64
		r, err := f.Open()
		ok(t, err)
		body, err := io.ReadAll(r)
		ok(t, r.Close())
		ok(t, err)
		value := releaseFile{sha256.Sum256(body), f.Mode()&0111 != 0}
		files[f.Name] = value
		if previous != nil && previous[f.Name] != value {
			if len(body) > api.SmallFile {
				t.Fatal("changed member exceeds 1 MiB incremental ZIP limit")
			}
			ok(t, w.Copy(f))
		}
	}
	ok(t, w.Close())
	var remove []string
	for name := range previous {
		if _, found := files[name]; !found {
			remove = append(remove, "/"+name)
		}
	}
	slices.Sort(remove)
	return files, patch.Bytes(), remove
}

// PACKFS_TEST_PUBLIC_SOURCE may point at 000.zip, 001.zip, ... with one
// complete public Git tree per first-parent commit. No files are extracted.
func TestMinIOReleaseCost(t *testing.T) {
	db := localMinIO(t)
	peer := otherMinIOClient(t, db)
	ctx := t.Context()
	const prefix = "source_code/projects/app/"
	const original = prefix + "original.zip"
	const key = prefix + "v7.zip"
	const origin = "https://example.invalid"
	target, err := NewSnapshotTarget(prefix+"{version_id}.zip", "packfs/v1", "loopback", origin, false)
	ok(t, err)
	var paths []string
	count := 3
	if dir := os.Getenv("PACKFS_TEST_PUBLIC_SOURCE"); dir != "" {
		paths, err = filepath.Glob(filepath.Join(dir, "*.zip"))
		ok(t, err)
		count = len(paths)
		if count < 2 || count > 201 {
			t.Fatal("expected 2 to 201 public source ZIPs")
		}
	}
	raw := releaseInput(t, paths, 0)
	seed := api.Hash(raw)
	initial, _, _ := releaseIndex(t, raw, nil)
	ok(t, store.Save(ctx, db, original, raw, ""))
	node := func(m *releaseMeter) Tree {
		return Tree{Root: "packfs/v1/" + api.Hash([]byte("/team/app")), DB: m, SourceDB: m,
			Snapshot: target, SourceZIPs: map[string]string{seed: original}, GroupPages: true,
			Cache: NewCache(8 << 20), Keep: 256}
	}
	m := &releaseMeter{S3: db}
	writer := node(m)
	start := time.Now()
	first, err := writer.LinkZIP(ctx, "0", seed)
	ok(t, err)
	m.report(t, "link", 0, len(initial), seed, start)
	revs := []api.Revision{first}
	files := initial
	var sum string
	for i := 1; i < count; i++ {
		raw = releaseInput(t, paths, i)
		sum = api.Hash(raw)
		next, patch, remove := releaseIndex(t, raw, files)
		req := api.Upload{Operation: api.Operation{Path: "/", Base: revs[i-1].ID, Token: fmt.Sprintf("edit-%d", i)},
			Remove: remove, Parts: []api.Part{{Kind: "zip", Size: int64(len(patch)), Digest: api.Hash(patch)}}}
		start = time.Now()
		ticket, err := writer.Begin(ctx, req)
		ok(t, err)
		ok(t, writer.Put(ctx, ticket.ID, 0, bytes.NewReader(patch)))
		rev, err := writer.Finish(ctx, ticket.ID)
		ok(t, err)
		m.report(t, "edit", i, len(next), sum, start)
		if rev.Parent != req.Base || rev.ID == req.Base {
			t.Fatal("edit did not publish exactly one child revision")
		}
		revs, files = append(revs, rev), next
	}
	tip := revs[count-1].ID
	var receipt SnapshotResult
	for _, phase := range []string{"export", "retry"} {
		if phase == "retry" {
			m = &releaseMeter{S3: peer}
			writer = node(m)
		}
		start = time.Now()
		result, err := writer.ExportSnapshot(ctx, tip, "v7")
		ok(t, err)
		m.report(t, phase, count-1, len(files), sum, start)
		if result.Key != key || result.SourceURL != origin+"/"+key || result.Revision != tip ||
			phase == "retry" && receipt != result {
			t.Fatal("unexpected release receipt")
		}
		receipt = result
		data, _, err := store.Read(ctx, peer, key)
		ok(t, err)
		got, _, _ := releaseIndex(t, data, nil)
		if api.Hash(data) != result.SHA256 || !maps.Equal(got, files) {
			t.Fatal("released ZIP differs from source")
		}
	}
	start = time.Now()
	h, err := writer.History(ctx)
	ok(t, err)
	m.report(t, "history", count-1, len(files), sum, start)
	if len(h) != count {
		t.Fatal("unexpected revision count")
	}
	for j, r := range h {
		i := count - 1 - j
		if r.Revision != revs[i] || i > 0 && r.Token != fmt.Sprintf("edit-%d", i) {
			t.Fatal("revision receipt mismatch", i)
		}
	}
	start = time.Now()
	pinned, err := writer.Open(ctx, first.ID)
	ok(t, err)
	write, _, err := pinned.PrepareDirectory("/", false)
	ok(t, err)
	var historical bytes.Buffer
	ok(t, write(&historical))
	m.report(t, "historical", 0, len(initial), seed, start)
	got, _, _ := releaseIndex(t, historical.Bytes(), nil)
	data, _, err := store.Read(ctx, peer, original)
	ok(t, err)
	if !maps.Equal(got, initial) || api.Hash(data) != seed {
		t.Fatal("linked ZIP or historical files changed")
	}
}
