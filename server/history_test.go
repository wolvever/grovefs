package server

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

type gitChange struct {
	SHA    string
	Merge  bool
	Add    [][3]string
	Remove []string
}

// A long replay can isolate the tree engine from transport and disk flushes.
// This single-writer test backend only lives for one trace.
type scratchObjects struct {
	mu   sync.RWMutex
	data map[string][]byte
}

func (s *scratchObjects) Get(_ context.Context, k string, off, n int64) (io.ReadCloser, string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.data[k]
	if !ok {
		return nil, "", store.Missing
	}
	if n < 0 {
		n = int64(len(b)) - off
	}
	tag := ""
	if filepath.Base(k) == "head" {
		tag = packfs.Hash(b)
	}
	return io.NopCloser(bytes.NewReader(b[off : off+n])), tag, nil
}
func (s *scratchObjects) Put(_ context.Context, k string, r io.Reader, n int64, m string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == nil {
		s.data = map[string][]byte{}
	}
	old, ok := s.data[k]
	if ok && packfs.Hash(old) != m || !ok && m != "" {
		return store.Conflict
	}
	b := make([]byte, n)
	_, e := io.ReadFull(r, b)
	if e == nil {
		s.data[k] = b
	}
	return e
}
func (s *scratchObjects) Delete(_ context.Context, k string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, k)
	return nil
}
func (s *scratchObjects) Walk(_ context.Context, p string, fn func(string, time.Time) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for k := range s.data {
		if e := fn(k, time.Time{}); e != nil {
			return e
		}
	}
	return nil
}

// Every Git change becomes one transaction, including merges and empty diffs.
// Pack membership comes from the Git diff, without checking out the working tree.
func gitBatch(t *testing.T, change gitChange, base string, blobs *bufio.Reader, spool *os.File) (packfs.Upload, []io.Reader) {
	t.Helper()
	u := packfs.Upload{Operation: packfs.Operation{Path: "/", Base: base, Token: change.SHA}, FileCount: len(change.Add)}
	for _, name := range change.Remove {
		u.Remove = append(u.Remove, "/"+name)
	}
	var bodies []io.Reader
	add := func(p packfs.Part, b []byte) {
		p.Size = int64(len(b))
		p.Digest = packfs.Hash(b)
		u.Parts = append(u.Parts, p)
		if spool != nil {
			off, e := spool.Seek(0, io.SeekCurrent)
			must(t, e)
			_, e = spool.Write(b)
			must(t, e)
			bodies = append(bodies, io.NewSectionReader(spool, off, int64(len(b))))
		} else {
			bodies = append(bodies, bytes.NewReader(b))
		}
	}
	var buf bytes.Buffer
	var z *zip.Writer
	count := 0
	flush := func() {
		if z != nil {
			must(t, z.Close())
			add(packfs.Part{Kind: "zip"}, buf.Bytes())
			buf = bytes.Buffer{}
			z = nil
			count = 0
		}
	}
	for _, file := range change.Add {
		name, sha, exec := file[0], file[1], file[2] == "x"
		b := readGitBlob(t, blobs, sha)
		n := len(b)
		if n > packfs.SmallFile {
			v := packfs.File{Path: "/" + name, Size: int64(n), Digest: packfs.Hash(b), Executable: exec}
			for off := 0; off < n; off += packfs.PackLimit {
				add(packfs.Part{Kind: "blob", File: &v}, b[off:min(n, off+packfs.PackLimit)])
			}
			continue
		}
		if count == packfs.MaxEntries || buf.Len()+n+count*4096 > packfs.PackLimit-8192 {
			flush()
		}
		if z == nil {
			z = zip.NewWriter(&buf)
		}
		hd := zip.FileHeader{Name: name, ReaderVersion: 20, CRC32: crc32.ChecksumIEEE(b), CompressedSize64: uint64(n), UncompressedSize64: uint64(n)}
		hd.SetMode(0644)
		if exec {
			hd.SetMode(0755)
		}
		dst, e := z.CreateRaw(&hd)
		must(t, e)
		_, e = dst.Write(b)
		must(t, e)
		count++
	}
	flush()
	return u, bodies
}

func TestGitTrace(t *testing.T) {
	dir := os.Getenv("PACKFS_TRACE")
	if dir == "" {
		t.Skip("prepare input with bench/history.py")
	}
	ctx := t.Context()
	input := func(p string) *os.File {
		f, e := os.Open(filepath.Join(dir, p))
		must(t, e)
		t.Cleanup(func() { f.Close() })
		return f
	}
	log := json.NewDecoder(input("trace.jsonl"))
	blobs := bufio.NewReaderSize(input("blobs"), 1<<20)
	engine := os.Getenv("PACKFS_ENGINE") == "memory"
	var db store.Store = store.Disk(t.TempDir())
	keep := 512
	if engine {
		db = &scratchObjects{}
		keep = 8
	}
	s := Server{DB: db, Prefix: "benchmark", Token: packfs.Token(), Keep: keep}
	back := s.Tree("/git")
	clients := []*packfs.Client{}
	for range 2 {
		h := httptest.NewServer(s)
		t.Cleanup(h.Close)
		c, e := packfs.New(h.URL, s.Token, "/git")
		must(t, e)
		clients = append(clients, c)
	}
	f, e := os.Create(filepath.Join(dir, "metrics.csv"))
	must(t, e)
	defer f.Close()
	fmt.Fprintln(f, "index,commit,merge,files_written,files_removed,parts,bytes,prepare_us,publish_us")
	base := "0"
	started := time.Now()
	var pages *os.File
	if engine {
		pages, e = os.Create(filepath.Join(dir, "pages.csv"))
		must(t, e)
		defer pages.Close()
		fmt.Fprintln(pages, "commits,files,directories,pages")
	}
	var i int
	for ; log.More(); i++ {
		var change gitChange
		must(t, log.Decode(&change))
		start := time.Now()
		var spool *os.File
		if len(change.Add) > 20000 {
			spool, e = os.CreateTemp(t.TempDir(), "git-*")
			must(t, e)
			t.Cleanup(func() { spool.Close() })
		}
		u, bodies := gitBatch(t, change, base, blobs, spool)
		c := clients[i%2]
		before := time.Now()
		var ticket packfs.Ticket
		if engine {
			ticket, e = back.Begin(ctx, u)
		} else {
			ticket, e = c.Begin(ctx, u)
		}
		must(t, e)
		total := 0
		for j, b := range bodies {
			if engine {
				e = back.Put(ctx, ticket.ID, j, b)
			} else {
				e = c.Put(ctx, ticket, j, b, u.Parts[j].Size)
			}
			must(t, e)
			total += int(u.Parts[j].Size)
			bodies[j] = nil
		}
		if spool != nil {
			must(t, spool.Close())
			must(t, os.Remove(spool.Name()))
		}
		var v packfs.Revision
		if engine {
			v, e = back.Finish(ctx, ticket.ID)
		} else {
			v, e = clients[(i+1)%2].Commit(ctx, ticket.ID)
		}
		if e != nil {
			t.Fatalf("commit %d %s %v", i, change.SHA, e)
		}
		if v.Parent != base || v.ID == "" {
			t.Fatal("broken revision chain")
		}
		base = v.ID
		fmt.Fprintf(f, "%d,%s,%v,%d,%d,%d,%d,%d,%d\n", i, change.SHA, change.Merge, len(change.Add), len(change.Remove), len(u.Parts), total, before.Sub(start).Microseconds(), time.Since(before).Microseconds())
		if engine && i%512 == 511 {
			_, e = back.Collect(ctx, time.Now().Add(time.Duration(i/512)*25*time.Hour))
			must(t, e)
		}
		if engine && i%20000 == 0 {
			view, err := back.Open(ctx, base)
			must(t, err)
			fmt.Fprintf(pages, "%d,%d,%d,%d\n", i, view.Counts.Files, view.Counts.Directories, len(view.Pages))
		}
		if i == 0 || i%1000 == 0 {
			t.Log("checkpoint", i, time.Since(started))
		}
	}
	t.Log("transactions", i, "wall", time.Since(started))
	var want map[string][]any
	must(t, json.NewDecoder(input("tip.json")).Decode(&want))
	verify := time.Now()
	// Check every byte against Git's own blob IDs, independent of PackFS digests.
	var tx *tree.Tx
	tx, e = back.Open(ctx, base)
	must(t, e)
	rows, e := tx.Scan("/", "", 0)
	must(t, e)
	for _, row := range rows {
		if row.Directory {
			continue
		}
		ref := want[row.Path[1:]]
		h := sha1.New()
		fmt.Fprintf(h, "blob %d%c", row.Size, 0)
		must(t, tx.File(h, row))
		if len(ref) != 2 || hex.EncodeToString(h.Sum(nil)) != ref[0] || row.Executable != ref[1] {
			t.Fatal("tip mismatch", row.Path)
		}
		delete(want, row.Path[1:])
	}
	if len(want) > 0 {
		t.Fatal("missing files", len(want))
	}
	if tx.Counts == nil || tx.Counts.Files+tx.Counts.Directories != len(rows) {
		t.Fatal("counter mismatch")
	}
	t.Log("tip verified", *tx.Counts, time.Since(verify))
	if tx.Counts.Files == packfs.MaxFiles {
		_, e = clients[0].Apply(ctx, "create", packfs.Operation{Path: "/over-limit"})
		status(t, e, 413)
		t.Log("root limit verified")
	}
}
func readGitBlob(t *testing.T, blobs *bufio.Reader, sha string) []byte {
	t.Helper()
	line, e := blobs.ReadString('\n')
	must(t, e)
	if len(line) < 48 || line[:40] != sha {
		t.Fatal("unexpected blob", line)
	}
	n, e := strconv.Atoi(line[46 : len(line)-1])
	must(t, e)
	b := make([]byte, n)
	_, e = io.ReadFull(blobs, b)
	must(t, e)
	sep, e := blobs.ReadByte()
	must(t, e)
	if sep != '\n' {
		t.Fatal("truncated blob")
	}
	h := sha1.New()
	fmt.Fprintf(h, "blob %d%c", n, 0)
	h.Write(b)
	if hex.EncodeToString(h.Sum(nil)) != sha {
		t.Fatal("git blob mismatch", sha)
	}

	return b
}

// This companion case includes working tree discovery, hashing and automatic ZIP grouping.
func TestGitDirectorySync(t *testing.T) {
	dir := os.Getenv("PACKFS_SYNC_TRACE")
	if dir == "" {
		t.Skip("provide a small Git fixture")
	}
	_, a, b := nodes(t, 512)
	runGitDirectorySync(t, dir, a, b, "sync.csv")
}
func runGitDirectorySync(t *testing.T, dir string, a, b *packfs.Client, result string) {
	ctx := t.Context()
	trace, e := os.Open(filepath.Join(dir, "trace.jsonl"))
	must(t, e)
	defer trace.Close()
	input, e := os.Open(filepath.Join(dir, "blobs"))
	must(t, e)
	defer input.Close()
	blobs := bufio.NewReader(input)
	work := t.TempDir()
	root, e := os.OpenRoot(work)
	must(t, e)
	defer root.Close()
	log := json.NewDecoder(trace)
	f, e := os.Create(filepath.Join(dir, result))
	must(t, e)
	defer f.Close()
	fmt.Fprintln(f, "index,commit,merge,changed,removed,packs,blobs,sent,sync_us")
	expect := map[string]string{}
	var rev string
	for i := 0; log.More(); i++ {
		var v gitChange
		must(t, log.Decode(&v))
		for _, k := range v.Remove {
			must(t, root.Remove(filepath.FromSlash(k)))
			delete(expect, k)
		}
		for _, file := range v.Add {
			name := filepath.FromSlash(file[0])
			must(t, root.MkdirAll(filepath.Dir(name), 0755))
			data := readGitBlob(t, blobs, file[1])
			must(t, root.WriteFile(name, data, 0644))
			expect[file[0]] = packfs.Hash(data)
		}
		start := time.Now()
		p, e := a.Sync(ctx, work, "/", packfs.Options{Base: rev, Delete: true, Token: v.SHA})
		must(t, e)
		rev = p.Revision
		fmt.Fprintf(f, "%d,%s,%t,%d,%d,%d,%d,%d,%d\n", i, v.SHA, v.Merge, p.Added, p.Removed, p.Packs, p.Blobs, p.Sent, time.Since(start).Microseconds())
	}
	dest := t.TempDir()
	_, e = b.Sync(ctx, dest, "/", packfs.Options{Pull: true, Revision: rev})
	must(t, e)
	for name, sha := range expect {
		content, e := os.ReadFile(filepath.Join(dest, filepath.FromSlash(name)))
		must(t, e)
		if packfs.Hash(content) != sha {
			t.Fatal("pull mismatch", name)
		}
	}
	p, e := a.Sync(ctx, work, "/", packfs.Options{Base: rev, Delete: true})
	must(t, e)
	if p.Sent != 0 || p.Removed != 0 || p.Revision != rev {
		t.Fatal("non-empty no-op", p)
	}
	t.Log("directory verified", len(expect))
	dirs := map[string]bool{}
	for name := range expect {
		for parent := filepath.Dir(name); parent != "."; parent = filepath.Dir(parent) {
			dirs[filepath.ToSlash(parent)] = true
		}
	}
	page, e := a.Walk(ctx, "/", rev)
	must(t, e)
	if len(page.Files) != len(expect)+len(dirs) {
		t.Fatalf("unexpected working tree entries %d, expected %d", len(page.Files), len(expect)+len(dirs))
	}
}
