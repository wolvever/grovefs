package server

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type cloudStore struct {
	store.Store
	store.Direct
	store.SignedReader
	store.Composer
	store.Multipart
	store.PartCopier
	store.CheckedMultipart
	pending                             sync.Map
	blobRead                            atomic.Int64
	gets, puts, in, out, copies, copied atomic.Int64
}
type measured struct {
	io.ReadCloser
	n *atomic.Int64
}

func (m measured) Read(p []byte) (int, error) {
	n, e := m.ReadCloser.Read(p)
	m.n.Add(int64(n))
	return n, e
}
func (c *cloudStore) Get(ctx context.Context, k string, off, n int64) (io.ReadCloser, string, error) {
	c.gets.Add(1)
	r, etag, e := c.Store.Get(ctx, k, off, n)
	if e != nil {
		return nil, etag, e
	}
	if strings.HasSuffix(k, ".blob") {
		r = measured{r, &c.blobRead}
	}
	return measured{r, &c.in}, etag, nil
}
func (c *cloudStore) StartCRC32(ctx context.Context, key string) (string, error) {
	id, e := c.CheckedMultipart.StartCRC32(ctx, key)
	if e == nil {
		c.pending.Store(key, id)
	}
	return id, e
}
func (c *cloudStore) CompleteCRC32(ctx context.Context, key, id string, parts []store.UploadPart, totalSize int64, sum uint32) error {
	e := c.CheckedMultipart.CompleteCRC32(ctx, key, id, parts, totalSize, sum)
	if e == nil {
		c.pending.Delete(key)
	}
	return e
}
func (c *cloudStore) Put(ctx context.Context, k string, r io.Reader, n int64, m string) error {
	c.puts.Add(1)
	c.out.Add(n)
	return c.Store.Put(ctx, k, r, n, m)
}
func (c *cloudStore) CopyPart(ctx context.Context, key, id string, num int, p store.Part) (string, error) {
	tag, e := c.PartCopier.CopyPart(ctx, key, id, num, p)
	if e == nil {
		c.copies.Add(1)
		c.copied.Add(p.Size)
	}
	return tag, e
}
func (c *cloudStore) Compose(ctx context.Context, k string, r io.ReaderAt, p []store.Part) error {
	c.puts.Add(2)
	for _, v := range p {
		if v.Key != "" {
			c.copies.Add(1)
			c.copied.Add(v.Size)
		} else {
			c.puts.Add(1)
			c.out.Add(v.Size)
		}
	}
	return c.Composer.Compose(ctx, k, r, p)
}
func (c *cloudStore) report(t *testing.T, phase string, start time.Time) {
	t.Logf("%s %d ms get=%d put=%d copy=%d read=%d sent=%d copied=%d", phase, time.Since(start).Milliseconds(), c.gets.Swap(0), c.puts.Swap(0), c.copies.Swap(0), c.in.Swap(0), c.out.Swap(0), c.copied.Swap(0))
}
func TestCloud(t *testing.T) {
	provider := os.Getenv("PACKFS_TEST_STORE")
	if provider == "" {
		t.Skip("opt in with a disposable bucket prefix")
	}
	bucket := os.Getenv("PACKFS_BUCKET")
	key := os.Getenv("PACKFS_ACCESS_KEY")
	secret := os.Getenv("PACKFS_SECRET_KEY")
	var db store.Store
	switch provider {
	case "bos":
		b, e := store.NewBOS(bucket, os.Getenv("PACKFS_ENDPOINT"), key, secret)
		if e != nil {
			t.Fatal("BOS configuration")
		}
		db = b
	case "s3":
		db = store.NewS3(bucket, os.Getenv("PACKFS_REGION"), "", key, secret)
	default:
		t.Fatal("unknown provider")
	}
	prefix := "packfs-tests/" + packfs.Token() + "/"
	ctx := context.Background()
	t.Log(provider, prefix)
	defer func() {
		var keys []string
		if e := db.Walk(ctx, prefix, func(k string, _ time.Time) error { keys = append(keys, k); return nil }); e != nil {
			t.Errorf("list: %T", e)
		}
		for _, k := range keys {
			if len(k) <= len(prefix) || k[:len(prefix)] != prefix {
				t.Fatal("bad cleanup scope")
			}
			for attempt := 0; attempt < 3; attempt++ {
				e := db.Delete(ctx, k)
				if e == nil || errors.Is(e, store.Missing) {
					break
				}
				if attempt == 2 {
					t.Errorf("delete: %T", e)
					break
				}
				time.Sleep(time.Second)
			}
		}
		if e := db.Walk(ctx, prefix, func(string, time.Time) error { return errors.New("object left") }); e != nil {
			t.Errorf("cleanup verification: %T", e)
		} else {
			t.Log("cleanup verified", len(keys))
		}
	}()
	if e := store.Probe(ctx, db, prefix+"probe"); e != nil {
		t.Fatalf("CAS probe failed (%T)", e)
	}
	meter := &cloudStore{Store: db, Direct: db.(store.Direct), SignedReader: db.(store.SignedReader), Composer: db.(store.Composer), Multipart: db.(store.Multipart), PartCopier: db.(store.PartCopier), CheckedMultipart: db.(store.CheckedMultipart)}
	defer meter.pending.Range(func(key, id any) bool {
		if e := meter.Abort(ctx, key.(string), id.(string)); e != nil && !errors.Is(e, store.Missing) {
			t.Errorf("cleanup multipart: %T", e)
		}
		return true
	})
	s := Server{DB: meter, Token: packfs.Token(), Prefix: prefix + "roots", PlainPages: os.Getenv("PACKFS_TEST_GROUP_PAGES") == "0"}
	if version := os.Getenv("PACKFS_TEST_API"); version != "" {
		cloudAPI(t, s, meter, version)
		return
	}
	if os.Getenv("PACKFS_TEST_SNAPSHOTS") == "1" {
		s.Keep = 1
	}
	if dir := os.Getenv("PACKFS_TEST_DELTA_DIR"); dir != "" {
		cloudDelta(t, dir, s, meter)
		return
	}
	a := httptest.NewServer(s)
	defer a.Close()
	b := httptest.NewServer(s)
	defer b.Close()
	if os.Getenv("PACKFS_TEST_SNAPSHOTS") == "1" {
		t.Setenv("PACKFS_API_VERSION", "v1")
	}
	c, err := packfs.New(a.URL, s.Token, "/project")
	must(t, err)
	reader, err := packfs.New(b.URL, s.Token, "/project")
	must(t, err)
	if os.Getenv("PACKFS_TEST_SNAPSHOTS") == "1" {
		exerciseSnapshot(t, c, reader, s.Tree("/project"), meter)
		return
	}
	if os.Getenv("PACKFS_TEST_MULTIPART") != "" {
		cloudCRC(t, s, meter)
		if os.Getenv("PACKFS_TEST_MULTIPART") != "crc" {
			cloudMultipart(t, s, meter, c, reader)
		}
		return
	}
	if dir := os.Getenv("PACKFS_TEST_SYNC_DIR"); dir != "" {
		cloudSync(t, dir, s, meter, c, reader)
		return
	}
	if input := os.Getenv("PACKFS_CLOUD_TRACE"); input != "" {
		startTrace := time.Now()
		runGitDirectorySync(t, input, c, reader, provider+"-sync.csv")
		meter.report(t, "history", startTrace)
		return
	}
	if os.Getenv("PACKFS_TEST_NAMES") != "" {
		paths := []string{"中文/天气 ?#%+&=.txt", "trailing.", "x/%2F", "prefix/" + strings.Repeat("x", 1050), strings.Repeat("a", 2047)}
		files := map[string][]byte{}
		for _, p := range paths {
			files[p] = []byte(p)
		}
		files[paths[3]] = bytes.Repeat([]byte("z"), packfs.SmallFile+1)
		start := time.Now()
		v, e := c.Seed(ctx, files)
		must(t, e)
		for name, want := range files {
			var out bytes.Buffer
			must(t, reader.Download(ctx, "/"+name, v.ID, false, &out))
			if !bytes.Equal(out.Bytes(), want) {
				t.Fatal("name or data mismatch")
			}
		}
		var longest int
		must(t, db.Walk(ctx, prefix, func(key string, _ time.Time) error {
			if strings.Contains(key, "prefix/") || strings.Contains(key, "%2F") || len(key) > 1023 {
				return errors.New("unexpected storage key")
			}
			longest = max(longest, len(key))
			return nil
		}))
		t.Logf("verified names=%d maxKeyBytes=%d elapsed=%s", len(files), longest, time.Since(start))
		return
	}
	dir := t.TempDir()
	for i := 0; i < 100; i++ {
		if e := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.txt", i)), bytes.Repeat([]byte("abc"), 512), 0644); e != nil {
			t.Fatal(e)
		}
	}
	if e := os.WriteFile(filepath.Join(dir, "blob"), make([]byte, packfs.SmallFile+1), 0644); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 8; i++ {
		data := make([]byte, 768<<10)
		rand.Read(data)
		must(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("raw-%d.dat", i)), data, 0644))
	}
	for i := 0; i < 2; i++ {
		if e := os.WriteFile(filepath.Join(dir, "test"), []byte{byte(i)}, 0644); e != nil {
			t.Fatal(e)
		}
		start := time.Now()
		p, e := c.Sync(ctx, dir, "/", packfs.Options{})
		if e != nil {
			t.Fatal(e)
		}
		meter.report(t, "push", start)
		t.Log("direct", p.Sent, p.Packs+p.Blobs)
		start = time.Now()
		var dst bytes.Buffer
		if e := reader.Download(ctx, "/test", p.Revision, false, &dst); e != nil || !bytes.Equal(dst.Bytes(), []byte{byte(i)}) {
			t.Fatal("read", e)
		}
		meter.report(t, "read", start)
		start = time.Now()
		if _, e = reader.Sync(ctx, t.TempDir(), "/", packfs.Options{Pull: true, Revision: p.Revision}); e != nil {
			t.Fatal(e)
		}
		meter.report(t, "restore", start)
		if i == 1 {
			start = time.Now()
			v, e := reader.Freeze(ctx, p.Revision)
			must(t, e)
			if meter.copied.Load() < 5<<20 {
				t.Error("missing server copy")
			}
			meter.report(t, "archive", start)
			start = time.Now()
			d, e := reader.Direct(ctx, "/", v.ID)
			must(t, e)
			if d.URL == "" {
				t.Fatal("missing archive URL")
			}
			_, e = reader.Sync(ctx, t.TempDir(), "/", packfs.Options{Pull: true, Revision: v.ID})
			must(t, e)
			meter.report(t, "archived-restore", start)
		}
	}
}

func cloudCRC(t *testing.T, s Server, meter *cloudStore) {
	started := time.Now()
	s.TrustClientSHA256 = true
	a, b := httptest.NewServer(s), httptest.NewServer(s)
	defer a.Close()
	defer b.Close()
	ctx := t.Context()
	c, e := packfs.New(a.URL, s.Token, "/crc")
	must(t, e)
	reader, e := packfs.New(b.URL, s.Token, "/crc")
	must(t, e)
	data := make([]byte, 5<<20+9)
	copy(data, "test")
	file := &packfs.File{Path: "/sample", Size: int64(len(data)), Digest: packfs.Hash(data)}
	chunks := [][]byte{data[:5<<20], data[5<<20:]}
	input := packfs.Upload{Operation: packfs.Operation{Path: "/", Token: packfs.Token()}, FileCount: 1}
	for _, p := range chunks {
		input.Parts = append(input.Parts, packfs.Part{Kind: "blob", Size: int64(len(p)), File: file, Digest: packfs.Hash(p)})
	}
	for _, bad := range []bool{true, false} {
		input.Token = packfs.Token()
		ticket, e := c.Begin(ctx, input)
		must(t, e)
		if !ticket.ProviderCRC32 {
			t.Fatal("missing checksum negotiation")
		}
		for i, p := range chunks {
			must(t, c.Put(ctx, ticket, i, bytes.NewReader(p), int64(len(p))))
		}
		sum := crc32.ChecksumIEEE(data)
		if bad {
			sum++
		}
		meter.blobRead.Store(0)
		start := time.Now()
		r, e := reader.CommitWith(ctx, ticket.ID, packfs.Completion{CRC32: map[int]uint32{0: sum}})
		if bad {
			status(t, e, 400)
			hist, e := reader.History(ctx)
			must(t, e)
			if len(hist) != 0 {
				t.Fatal("published bad CRC")
			}
			t.Log("wrong checksum rejected")
			continue
		}
		must(t, e)
		t.Log("CRC commit", time.Since(start), "payload", meter.blobRead.Load())
		f, e := reader.Stat(ctx, file.Path, r.ID)
		must(t, e)
		if f.Verification != "crc32" || meter.blobRead.Load() != 0 {
			t.Fatal("expected provider validation", f, meter.blobRead.Load())
		}
		var buf bytes.Buffer
		must(t, reader.Download(ctx, file.Path, r.ID, false, &buf))
		if !bytes.Equal(buf.Bytes(), data) {
			t.Fatal("CRC file mismatch")
		}
	}
	meter.report(t, "CRC test totals", started)
}

// Verify the actual provider protocol, including a range across a part boundary.
func cloudMultipart(t *testing.T, s Server, meter *cloudStore, a, b *packfs.Client) {
	ctx := t.Context()
	data := make([]byte, packfs.PackLimit+17)
	copy(data, "packfs")
	copy(data[packfs.PackLimit-4:], "boundary")
	file := &packfs.File{Path: "/large", Size: int64(len(data)), Digest: packfs.Hash(data)}
	input := packfs.Upload{Operation: packfs.Operation{Path: "/", Token: packfs.Token()}, FileCount: 1}
	for _, chunk := range [][]byte{data[:packfs.PackLimit], data[packfs.PackLimit:]} {
		input.Parts = append(input.Parts, packfs.Part{Kind: "blob", File: file, Size: int64(len(chunk)), Digest: packfs.Hash(chunk)})
	}
	start := time.Now()
	ticket, e := a.Begin(ctx, input)
	must(t, e)
	if len(ticket.Targets) != 2 {
		t.Fatal("wrong part count")
	}
	var uploadID string
	key := s.Tree("/project").Key("uploads/" + ticket.ID + "/0.blob")
	defer func() {
		if uploadID != "" {
			if err := meter.Abort(context.Background(), key, uploadID); err != nil && !errors.Is(err, store.Missing) {
				t.Errorf("abort failed: %T", err)
			}
		}
	}()
	for i, part := range ticket.Targets {
		u, err := url.Parse(part.URL)
		if err != nil || u.Scheme != "https" || u.Query().Get("uploadId") == "" || u.Query().Get("partNumber") != strconv.Itoa(i+1) {
			t.Fatal("invalid upload target")
		}
		if i == 0 {
			uploadID = u.Query().Get("uploadId")
		}
		if u.Query().Get("uploadId") != uploadID {
			t.Fatal("different provider uploads")
		}
	}
	for _, i := range []int{1, 0} {
		chunk := data[i*packfs.PackLimit:][:input.Parts[i].Size]
		must(t, a.Put(ctx, ticket, i, bytes.NewReader(chunk), int64(len(chunk))))
		if i == 1 {
			meter.report(t, "ticket and tail part", start)
			_, e = b.Commit(ctx, ticket.ID)
			status(t, e, 400)
			start = time.Now()
		}
	}
	meter.report(t, "presigned first part", start)
	start = time.Now()
	rev, e := b.Commit(ctx, ticket.ID)
	must(t, e)
	uploadID = ""
	meter.report(t, "complete and validate", start)
	same, e := a.Commit(ctx, ticket.ID)
	must(t, e)
	if same != rev {
		t.Fatal("replay created another revision")
	}
	x, e := s.Tree("/project").Open(ctx, rev.ID)
	must(t, e)
	v, e := x.Lookup(file.Path)
	must(t, e)
	if len(v.Data) != 1 || v.Data[0].Length != file.Size || s.Tree("/project").Key(v.Data[0].Key) != key {
		t.Fatal("expected one whole object")
	}
	d, e := b.Direct(ctx, file.Path, rev.ID)
	must(t, e)
	if d.URL == "" {
		t.Fatal("missing signed file URL")
	}
	req, e := http.NewRequestWithContext(ctx, "GET", d.URL, nil)
	if e != nil {
		t.Fatal("invalid signed GET")
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", packfs.PackLimit-4, packfs.PackLimit+3))
	resp, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatalf("range request failed: %T", e)
	}
	probe, e := io.ReadAll(io.LimitReader(resp.Body, 9))
	resp.Body.Close()
	must(t, e)
	if resp.StatusCode != 206 || string(probe) != "boundary" {
		t.Fatal("unexpected range", resp.StatusCode)
	}
	start = time.Now()
	meter.in.Store(0)
	hash := sha256.New()
	must(t, b.Download(ctx, file.Path, rev.ID, false, hash))
	if hex.EncodeToString(hash.Sum(nil)) != file.Digest || meter.in.Load() > 1<<20 {
		t.Fatal("download digest mismatch or proxied bytes")
	}
	t.Log("direct download verified", len(data), "bytes", time.Since(start), "metadata bytes", meter.in.Load())

	start = time.Now()
	arc, e := a.Freeze(ctx, rev.ID)
	must(t, e)
	if meter.copied.Load() < file.Size-(5<<20) {
		t.Fatal("archive skipped provider copy")
	}
	meter.report(t, "freeze", start)
	var buf bytes.Buffer
	must(t, b.Download(ctx, "/", arc.ID, true, &buf))
	z, e := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	must(t, e)
	if len(z.File) != 1 || z.File[0].Name != "large" {
		t.Fatal("unexpected ZIP members")
	}
	r, e := z.File[0].Open()
	must(t, e)
	defer r.Close()
	hash.Reset()
	n, e := io.Copy(hash, r)
	must(t, e)
	if n != file.Size || hex.EncodeToString(hash.Sum(nil)) != file.Digest {
		t.Fatal("archive payload mismatch")
	}
	meter.blobRead.Store(0)
	data[len(data)-1]++
	name := filepath.Join(t.TempDir(), "large")
	must(t, os.WriteFile(name, data, 0600))
	start = time.Now()
	p, e := a.Sync(ctx, name, "/large", packfs.Options{CacheDir: t.TempDir()})
	must(t, e)
	if p.Sent != 17 || meter.copied.Load() != packfs.PackLimit {
		t.Fatalf("expected only tail upload: %+v", p)
	}
	f, e := b.Stat(ctx, "/large", p.Revision)
	must(t, e)
	if f.Digest != packfs.Hash(data) {
		t.Fatal("tail update mismatch")
	}
	if meter.blobRead.Load() != 17 {
		t.Fatalf("expected 17 verification bytes, got %d", meter.blobRead.Load())
	}
	meter.report(t, "strict: 64 MiB reused, 17 bytes sent and verified", start)
	s.TrustClientSHA256 = true
	fast := httptest.NewServer(s)
	defer fast.Close()
	client, e := packfs.New(fast.URL, s.Token, "/project")
	must(t, e)
	data[len(data)-1]++
	must(t, os.WriteFile(name, data, 0600))
	meter.blobRead.Store(0)
	start = time.Now()
	p, e = client.Sync(ctx, name, "/large", packfs.Options{CacheDir: t.TempDir()})
	must(t, e)
	f, e = b.Stat(ctx, file.Path, p.Revision)
	must(t, e)
	if f.Digest != packfs.Hash(data) || f.Verification != "crc32" || p.Sent != 17 || meter.blobRead.Load() != 0 || meter.copied.Load() != packfs.PackLimit {
		t.Fatal("CRC tail update mismatch", p, f, meter.blobRead.Load())
	}
	meter.report(t, "CRC: 64 MiB reused, 17 bytes sent, zero payload GET", start)
	hash.Reset()
	must(t, b.Download(ctx, file.Path, p.Revision, false, hash))
	if hex.EncodeToString(hash.Sum(nil)) != f.Digest {
		t.Fatal("CRC tail content mismatch")
	}
}

// Use a public source tree. The second server has an independent cache.
// Keep verification outside the transfer timers.
func cloudSync(t *testing.T, dir string, s Server, meter *cloudStore, cold, reader *packfs.Client) {
	ctx := t.Context()
	want := make(map[string][32]byte)
	must(t, filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name, err := filepath.Rel(dir, p)
		if err != nil || !d.Type().IsRegular() {
			return packfs.Invalid
		}
		info, err := d.Info()
		if err != nil || info.Size() > packfs.PackLimit {
			return packfs.Invalid
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		want[filepath.ToSlash(name)] = sha256.Sum256(data)
		return nil
	}))
	if len(want) == 0 {
		t.Fatal("empty tree")
	}
	opts := packfs.Options{CacheDir: t.TempDir(), Delete: true}
	start := time.Now()
	first, err := cold.Sync(ctx, dir, "/", opts)
	must(t, err)
	meter.report(t, "first", start)
	t.Logf("uploaded files=%d bytes=%d packs=%d", len(want), first.Sent, first.Packs)
	if db, ok := meter.Store.(*store.S3); ok {
		key := s.Tree("/project").Key("head")
		info, e := db.Client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &db.Bucket, Key: &key})
		must(t, e)
		if info.VersionId != nil && *info.VersionId != "" && *info.VersionId != "null" {
			t.Fatal("cloud benchmark requires an unversioned test prefix")
		}
	}
	s.Cache = tree.NewCache(32 << 20)
	h := httptest.NewServer(s)
	defer h.Close()
	warm, err := packfs.New(h.URL, s.Token, "/project")
	must(t, err)
	// Both nodes serve the same logical root. Reuse the client index.
	check := func(c *packfs.Client, phase string) {
		start := time.Now()
		p, err := c.Sync(ctx, dir, "/", opts)
		must(t, err)
		if p != (packfs.Plan{Revision: first.Revision}) || meter.puts.Load() != 0 {
			t.Fatal("unexpected sync write", p)
		}
		meter.report(t, phase, start)
	}
	check(warm, "prime")
	for range 5 {
		check(cold, "cold")
		check(warm, "warm")
	}
	for _, phase := range []string{"list-cold", "list-warm"} {
		start = time.Now()
		list, e := warm.Walk(ctx, "/", first.Revision)
		must(t, e)
		meter.report(t, phase, start)
		seen := map[string]bool{}
		for _, entry := range list.Files {
			if entry.Directory {
				continue
			}
			name := strings.TrimPrefix(entry.Path, "/")
			sum, ok := want[name]
			if !ok || seen[name] || entry.Digest != fmt.Sprintf("%x", sum) {
				t.Fatal("listing mismatch")
			}
			seen[name] = true
		}
		if len(seen) != len(want) {
			t.Fatal("incomplete listing")
		}
	}
	// This checkout uses both signed blob GETs and ZIP selections on a
	// mixed tree. Verify the local bytes independently of the SDK stamps.
	dirOut := filepath.Join(t.TempDir(), "workspace")
	start = time.Now()
	_, err = reader.Sync(ctx, dirOut, "/", packfs.Options{Pull: true, Revision: first.Revision, CacheDir: opts.CacheDir})
	must(t, err)
	meter.report(t, "checkout", start)
	count := 0
	must(t, filepath.WalkDir(dirOut, func(p string, d os.DirEntry, e error) error {
		if e != nil || d.IsDir() {
			return e
		}
		k, e := filepath.Rel(dirOut, p)
		if e != nil {
			return e
		}
		data, e := os.ReadFile(p)
		if e != nil {
			return e
		}
		if sum, ok := want[filepath.ToSlash(k)]; !ok || sha256.Sum256(data) != sum {
			return errors.New("checkout mismatch")
		}
		count++
		return nil
	}))
	if count != len(want) {
		t.Fatal("incomplete checkout")
	}
	start = time.Now()
	again, err := cold.Sync(ctx, dirOut, "/", opts)
	must(t, err)
	if again != (packfs.Plan{Revision: first.Revision}) || meter.puts.Load() != 0 {
		t.Fatal("unexpected write after checkout")
	}
	meter.report(t, "checkout-sync", start)
	if _, ok := want["README.md"]; ok {
		base := first.Revision
		for i, client := range []*packfs.Client{cold, reader, cold} {
			data := fmt.Sprintf("cloud edit %d", i)
			start = time.Now()
			rev, e := client.ApplyBatch(ctx, packfs.Batch{Base: base, Changes: []packfs.Edit{{Op: "write", Path: "/README.md", Content: &data}}})
			must(t, e)
			meter.report(t, "edit-"+strconv.Itoa(i+1), start)
			base = rev.ID
			var buf bytes.Buffer
			start = time.Now()
			must(t, warm.WriteListing(ctx, "/", base, &buf))
			meter.report(t, "stream-"+strconv.Itoa(i+1), start)
			var result packfs.Listing
			must(t, json.Unmarshal(buf.Bytes(), &result))
			seen := 0
			for _, row := range result.Files {
				if row.Directory {
					continue
				}
				sum, ok := want[strings.TrimPrefix(row.Path, "/")]
				if row.Path == "/README.md" {
					sum = sha256.Sum256([]byte(data))
				}
				if !ok || row.Digest != hex.EncodeToString(sum[:]) {
					t.Fatal("streamed file mismatch")
				}
				seen++
			}
			if result.Revision != base || seen != len(want) {
				t.Fatal("incomplete streamed listing")
			}
		}
	}
	// Export the old revision after the updates on other nodes.
	start = time.Now()
	var out bytes.Buffer
	must(t, reader.Download(ctx, "/", first.Revision, true, &out))
	meter.report(t, "export", start)
	z, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
	must(t, err)
	for _, f := range z.File {
		if f.FileInfo().IsDir() {
			continue
		}
		r, err := f.Open()
		must(t, err)
		data, err := io.ReadAll(r)
		must(t, err)
		must(t, r.Close())
		if sum, ok := want[f.Name]; !ok || sum != sha256.Sum256(data) {
			t.Fatal("archive mismatch", f.Name)
		}
		delete(want, f.Name)
	}
	if len(want) != 0 {
		t.Fatal("incomplete archive")
	}
}
