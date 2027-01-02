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
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

type cloudStore struct {
	store.Store
	store.Direct
	store.SignedReader
	store.Multipart
	store.PartCopier
	store.CheckedMultipart
	pending                             sync.Map
	blobRead                            atomic.Int64
	gets, puts, in, out, copies, copied atomic.Int64
	ranges, walks                       atomic.Int64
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
	if n > 0 || n < 0 && off > 0 {
		c.ranges.Add(1)
	}
	r, etag, e := c.Store.Get(ctx, k, off, n)
	if e != nil {
		return nil, etag, e
	}
	if strings.HasSuffix(k, ".blob") {
		r = measured{r, &c.blobRead}
	}
	return measured{r, &c.in}, etag, nil
}
func (m *cloudStore) Start(ctx context.Context, k string) (string, error) {
	id, err := m.Multipart.Start(ctx, k)
	if err == nil {
		m.pending.Store(k, id)
	}
	return id, err
}
func (m *cloudStore) Complete(ctx context.Context, k, id string, parts []store.UploadPart) error {
	err := m.Multipart.Complete(ctx, k, id, parts)
	if err == nil {
		m.pending.Delete(k)
	}
	return err
}

func (c *cloudStore) Abort(ctx context.Context, key, id string) error {
	err := c.Multipart.Abort(ctx, key, id)
	if err == nil || errors.Is(err, store.Missing) {
		c.pending.CompareAndDelete(key, id)
	}
	return err
}

func (c *cloudStore) PutTagged(ctx context.Context, k string, r io.Reader, n int64, match string) (string, error) {
	// Keep the production reservation receipt and count the conditional PUT.
	if writer, ok := c.Store.(store.TaggedWriter); ok {
		c.puts.Add(1)
		c.out.Add(n)
		return writer.PutTagged(ctx, k, r, n, match)
	}
	return "", c.Put(ctx, k, r, n, match)
}

func (c *cloudStore) StartCRC32(ctx context.Context, key string) (string, error) {
	id, e := c.CheckedMultipart.StartCRC32(ctx, key)
	if e == nil {
		c.pending.Store(key, id)
	}
	return id, e
}
func (c *cloudStore) CompleteCRC32(ctx context.Context, key, id string, parts []store.UploadPart, totalSize int64, sum uint32) (bool, error) {
	verified, e := c.CheckedMultipart.CompleteCRC32(ctx, key, id, parts, totalSize, sum)
	if e == nil {
		c.pending.Delete(key)
	}
	return verified, e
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
func (c *cloudStore) Walk(ctx context.Context, prefix string, visit func(string, time.Time) error) error {
	c.walks.Add(1)
	return c.Store.Walk(ctx, prefix, visit)
}
func (c *cloudStore) WalkSizes(ctx context.Context, prefix string, visit func(string, time.Time, int64) error) error {
	c.walks.Add(1)
	if db, ok := c.Store.(store.SizedWalker); ok {
		return db.WalkSizes(ctx, prefix, visit)
	}
	return c.Store.Walk(ctx, prefix, func(k string, t time.Time) error { return visit(k, t, -1) })
}

func (c *cloudStore) report(t *testing.T, phase string, start time.Time) {
	t.Logf("%s %d ms get=%d put=%d copy=%d read=%d sent=%d copied=%d range=%d walk=%d",
		phase, time.Since(start).Milliseconds(), c.gets.Swap(0), c.puts.Swap(0), c.copies.Swap(0),
		c.in.Swap(0), c.out.Swap(0), c.copied.Swap(0), c.ranges.Swap(0), c.walks.Swap(0))
}

// A test can create thousands of objects. Ordinary cleanup cannot
// remove old versions or delete markers. Check before even the CAS probe.
func unversionedBucket(ctx context.Context, db store.Store) bool {
	switch b := db.(type) {
	case *store.S3:
		v, err := b.Client.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: &b.Bucket})
		return err == nil && v.Status == ""
	case *store.BOS:
		v, err := b.Client.GetBucketVersioning(b.Bucket)
		return err == nil && v.Status == "notEnabled"
	}
	return false
}

func TestAppBucketVersioning(t *testing.T) {
	for _, tc := range []struct {
		s3, bos string
		ok      bool
	}{
		{"", "notEnabled", true},
		{"Enabled", "enabled", false},
		{"Suspended", "suspended", false},
		{"Unknown", "", false},
		{"denied", "denied", false},
	} {
		for _, provider := range []string{"s3", "bos"} {
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || !r.URL.Query().Has("versioning") {
					t.Error("expected only a versioning read")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if tc.s3 == "denied" {
					w.WriteHeader(http.StatusForbidden)
				} else if provider == "bos" {
					fmt.Fprintf(w, `{"status":%q}`, tc.bos)
				} else if tc.s3 == "" {
					io.WriteString(w, "<VersioningConfiguration/>")
				} else {
					fmt.Fprintf(w, "<VersioningConfiguration><Status>%s</Status></VersioningConfiguration>", tc.s3)
				}
			}))
			t.Cleanup(h.Close)
			var db store.Store
			if provider == "s3" {
				db = store.NewS3("test-bucket", "us-west-2", h.URL, "test", "test")
			} else {
				b, err := store.NewBOS("test-bucket", h.URL, "test", "test")
				must(t, err)
				db = b
			}
			if unversionedBucket(t.Context(), db) != tc.ok {
				t.Errorf("%s: unexpected version check for %q/%q", provider, tc.s3, tc.bos)
			}
		}
	}
}

// Collect the complete list and validate every key before any deletion.
// A partial batch failure falls back to idempotent single deletes.
func cleanCloudPrefix(ctx context.Context, db store.Store, prefix string, logf func(string, ...any)) error {
	run, ok := strings.CutPrefix(prefix, "packfs-tests/")
	if !ok || !strings.HasSuffix(run, "/") {
		return store.Invalid
	}
	parts := strings.Split(strings.TrimSuffix(run, "/"), "/")
	if len(parts) > 2 {
		return store.Invalid
	}
	for _, part := range parts {
		if _, err := hex.DecodeString(part); len(part) != 32 || err != nil {
			return store.Invalid
		}
	}
	var keys []string
	if err := db.Walk(ctx, prefix, func(k string, _ time.Time) error {
		if len(k) <= len(prefix) || !strings.HasPrefix(k, prefix) {
			return store.Invalid
		}
		keys = append(keys, k)
		return nil
	}); err != nil {
		return err
	}
	n := len(keys)
	if batch, ok := db.(store.BatchDeleter); ok && n > 0 {
		if deleted, err := batch.DeleteBatch(ctx, keys); err == nil && deleted == n {
			keys = nil
		}
	}
	var failed error
	for _, k := range keys {
		for attempt := 0; ; attempt++ {
			err := db.Delete(ctx, k)
			if err == nil || errors.Is(err, store.Missing) {
				break
			}
			if attempt == 2 {
				if failed == nil {
					failed = err
				}
				break
			}
			time.Sleep(time.Second)
		}
	}
	if err := db.Walk(ctx, prefix, func(string, time.Time) error { return errors.New("object left") }); err != nil || failed != nil {
		return errors.Join(failed, err)
	}
	logf("cleanup verified %d", n)
	return nil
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
	if run := os.Getenv("PACKFS_TEST_GROUP"); run != "" {
		if len(run) != 32 {
			t.Fatal("expected a 32-digit hex test group")
		}
		if _, err := hex.DecodeString(run); err != nil {
			t.Fatal("invalid test group")
		}
		prefix = "packfs-tests/" + run + "/" + packfs.Token() + "/"
	}
	ctx := context.Background()
	apps := os.Getenv("PACKFS_TEST_APP_ROOTS")
	if apps != "" && apps != "0" && apps != "100" {
		t.Fatal("expected 0 or 100 existing app roots")
	}
	if os.Getenv("PACKFS_TEST_READ_ONLY") != "" {
		// Never run the write probe or schedule cleanup for a read-only identity.
		start := time.Now()
		if err := db.Walk(ctx, prefix, func(string, time.Time) error { return errors.New("expected unused prefix") }); err != nil {
			t.Fatal("empty prefix list failed")
		}
		t.Logf("read-only list=%d ms unversioned-confirmed=%t", time.Since(start).Milliseconds(), unversionedBucket(ctx, db))
		return
	}
	if (os.Getenv("PACKFS_TEST_REPLAY") != "" || os.Getenv("PACKFS_TEST_SNAPSHOT") != "") && os.Getenv("PACKFS_TEST_SOURCE_ZIP") == "" {
		t.Fatal("replay and snapshots need PACKFS_TEST_SOURCE_ZIP")
	}
	if !unversionedBucket(ctx, db) {
		t.Fatal("cannot confirm unversioned test bucket")
	}
	t.Log(provider, prefix)
	// A node registered later with t.Cleanup must stop before the sweep.
	t.Cleanup(func() {
		if err := cleanCloudPrefix(ctx, db, prefix, t.Logf); err != nil {
			t.Errorf("cloud cleanup failed: %T", err)
		}
	})
	if e := store.Probe(ctx, db, prefix+"probe"); e != nil {
		t.Fatalf("CAS probe failed (%T)", e)
	}
	meter := &cloudStore{Store: db, Direct: db.(store.Direct), SignedReader: db.(store.SignedReader), Multipart: db.(store.Multipart), PartCopier: db.(store.PartCopier), CheckedMultipart: db.(store.CheckedMultipart)}
	t.Cleanup(func() {
		meter.pending.Range(func(key, id any) bool {
			if e := meter.Abort(ctx, key.(string), id.(string)); e != nil && !errors.Is(e, store.Missing) {
				t.Errorf("cleanup multipart: %T", e)
			}
			return true
		})
	})
	s := Server{DB: meter, Token: packfs.Token(), Prefix: prefix + "roots", PlainPages: os.Getenv("PACKFS_TEST_GROUP_PAGES") == "0"}
	if os.Getenv("PACKFS_TEST_CHECKPOINT") == "groups" {
		cloudGroups(t, s, meter)
		return
	}
	if os.Getenv("PACKFS_TEST_CHECKPOINT") == "1" {
		cloudCheckpoint(t, s, meter)
		return
	}
	if os.Getenv("PACKFS_TEST_PARALLEL") == "1" {
		start := time.Now()
		distributedRoots(t, s, 2, 2)
		meter.report(t, "parallel", start)
		return
	}
	if name := os.Getenv("PACKFS_TEST_SOURCE_ZIP"); name != "" {
		cloudSourceZIP(t, s, meter, prefix, name)
		return
	}
	if os.Getenv("PACKFS_TEST_REVISIONS") != "" {
		revisionSeries(t, s)
		return
	}
	if os.Getenv("PACKFS_TEST_MULTIPART") == "profile" {
		cloudMultipartProfile(t, s, meter)
		return
	}
	if version := os.Getenv("PACKFS_TEST_API"); version != "" {
		cloudAPI(t, s, meter, version)
		return
	}
	if dir := os.Getenv("PACKFS_TEST_DELTA_DIR"); dir != "" {
		cloudDelta(t, dir, s, meter)
		return
	}
	a := httptest.NewServer(s)
	defer a.Close()
	b := httptest.NewServer(s)
	defer b.Close()
	c, err := packfs.New(a.URL, s.Token, "/project")
	must(t, err)
	reader, err := packfs.New(b.URL, s.Token, "/project")
	must(t, err)
	if mode := os.Getenv("PACKFS_TEST_RESTORE"); mode == "1" || mode == "fragmented" {
		cloudRootRestore(t, meter, c, reader, mode == "fragmented")
		return
	}
	if os.Getenv("PACKFS_TEST_COLD_EDITS") == "1" {
		cloudColdEdits(t, meter, c, reader)
		return
	}
	if os.Getenv("PACKFS_TEST_MULTIPART") != "" {
		cloudCRC(t, s, meter)
		if os.Getenv("PACKFS_TEST_MULTIPART") != "crc" {
			cloudMultipart(t, s, meter, c, reader)
		}
		return
	}
	if apps != "" {
		n, _ := strconv.Atoi(apps)
		cloudApps(t, s, meter, n, c, reader)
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
			must(t, reader.Download(ctx, "/"+name, v.ID, &out))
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
		if e := reader.Download(ctx, "/test", p.Revision, &dst); e != nil || !bytes.Equal(dst.Bytes(), []byte{byte(i)}) {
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
			must(t, reader.Download(ctx, "/", p.Revision, io.Discard))
			meter.report(t, "export-zip", start)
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
		must(t, reader.Download(ctx, file.Path, r.ID, &buf))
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
			start = time.Now()
			_, e = b.Commit(ctx, ticket.ID)
			status(t, e, 400)
			meter.report(t, "reject-incomplete", start)
			start = time.Now()
		}
	}
	meter.report(t, "presigned first part", start)
	start = time.Now()
	rev, e := b.Commit(ctx, ticket.ID)
	must(t, e)
	uploadID = ""
	meter.report(t, "complete and validate", start)
	start = time.Now()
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
	// Use the same content route as any other reader, without following the redirect.
	get := httptest.NewRequestWithContext(ctx, "GET", "/api/v2/files/content?path=/large&revision="+rev.ID, nil)
	get.Header.Set("Authorization", "Bearer "+s.Token)
	get.Header.Set("X-PackFS-Root", "/project")
	reply := httptest.NewRecorder()
	s.ServeHTTP(reply, get)
	if reply.Code != http.StatusTemporaryRedirect || reply.Header().Get("Location") == "" {
		t.Fatal("expected a signed GET redirect", reply.Code)
	}
	req, e := http.NewRequestWithContext(ctx, "GET", reply.Header().Get("Location"), nil)
	if e != nil {
		t.Fatal("invalid signed GET")
	}
	meter.report(t, "replay-and-redirect", start)
	start = time.Now()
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
	meter.report(t, "direct-range", start)
	start = time.Now()
	hash := sha256.New()
	must(t, b.Download(ctx, file.Path, rev.ID, hash))
	if hex.EncodeToString(hash.Sum(nil)) != file.Digest || meter.in.Load() > 1<<20 {
		t.Fatal("download digest mismatch or proxied bytes")
	}
	meter.report(t, "direct-download", start)

	start = time.Now()
	var buf bytes.Buffer
	must(t, b.Download(ctx, "/", rev.ID, &buf))
	meter.report(t, "export-zip", start)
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
		t.Fatal("ZIP payload mismatch")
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
	must(t, b.Download(ctx, file.Path, p.Revision, hash))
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
	must(t, reader.Download(ctx, "/", first.Revision, &out))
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

// Use the same synthetic target at both scales. Each seed gets a unique
// README and root. Keep all preparation outside the measured first sync.
func cloudApps(t *testing.T, s Server, meter *cloudStore, count int, cold, reader *packfs.Client) {
	dir := firstDirectory(t)
	readme := filepath.Join(dir, "README.md")
	h := httptest.NewServer(s)
	defer h.Close()
	client := func(scope string) *packfs.Client {
		c, err := packfs.New(h.URL, s.Token, scope)
		must(t, err)
		return c
	}
	start := time.Now()
	heads := make(map[string]string, count)
	for i := range count {
		scope := fmt.Sprintf("/existing/%d", i)
		must(t, os.WriteFile(readme, []byte(scope), 0600))
		plan, err := client(scope).Sync(t.Context(), dir, "/", packfs.Options{Base: "0"})
		if err != nil || plan.Packs != 1 || plan.Sent == 0 {
			t.Fatalf("seed %d failed (%T)", i, err)
		}
		heads[scope] = plan.Revision
	}
	meter.report(t, "preload-"+strconv.Itoa(count), start)
	must(t, os.WriteFile(readme, []byte("target"), 0600))
	cloudSync(t, dir, s, meter, cold, reader)
	for scope, want := range heads {
		got, err := s.Tree(scope).Open(t.Context(), "")
		if err != nil || got.ID != want {
			t.Fatalf("existing app revision changed (%T)", err)
		}
	}
}

func TestAppRootsOnDisk(t *testing.T) {
	for _, n := range []int{0, 1} {
		meter := &cloudStore{Store: store.Disk(t.TempDir())}
		s := Server{DB: struct{ store.Store }{meter}, Token: packfs.Token(), Prefix: "test"}
		node := func() *packfs.Client {
			h := httptest.NewServer(s)
			t.Cleanup(h.Close)
			c, err := packfs.New(h.URL, s.Token, "/project")
			must(t, err)
			return c
		}
		cloudApps(t, s, meter, n, node(), node())
	}
}

// Compare two ways to publish the same pre-existing object. The legacy
// source and the two PackFS roots all belong to this disposable run.
func cloudSourceZIP(t *testing.T, s Server, meter *cloudStore, prefix, name string) {
	ctx := t.Context()
	f, err := os.Open(name)
	must(t, err)
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, packfs.PackLimit+1))
	must(t, err)
	if len(data) > packfs.PackLimit {
		t.Fatal("test ZIP too large")
	}
	key := prefix + "source_code/projects/app/release.zip"
	sum := packfs.Hash(data)
	start := time.Now()
	must(t, store.Save(ctx, meter, key, data, ""))
	meter.report(t, "source", start)
	s.SourceDB = meter
	s.SourceZIPs = map[string]map[string]string{"/linked": {sum: key}}
	if mode := os.Getenv("PACKFS_TEST_SNAPSHOT"); mode != "" || os.Getenv("PACKFS_TEST_REPLAY") != "" {
		if mode != "" {
			cloudSnapshot(t, s, meter, prefix, sum, mode)
		} else if os.Getenv("PACKFS_TEST_REPLAY") == "chain" {
			cloudReplayChain(t, s, meter, prefix, sum, key)
		} else {
			cloudReplay(t, s, meter, prefix, sum, key)
		}
		if got, _, err := store.Read(ctx, meter, key); err != nil || packfs.Hash(got) != sum {
			t.Fatal("original ZIP changed")
		}
		return
	}
	var reference []byte
	for _, root := range []string{"/copy", "/linked"} {
		tr := s.Tree(root)
		tr.Cache = tree.NewCache(64 << 20)
		start = time.Now()
		if root == "/copy" {
			_, err = tr.WriteContent(ctx, "/", "0", "reference", true, bytes.NewReader(data))
		} else {
			_, err = tr.LinkZIP(ctx, "0", sum)
		}
		must(t, err)
		meter.report(t, root+"-publish", start)
		tr.Cache = tree.NewCache(64 << 20)
		start = time.Now()
		x, err := tr.Open(ctx, "")
		must(t, err)
		write, _, err := x.PrepareDirectory("/", false)
		must(t, err)
		var out bytes.Buffer
		must(t, write(&out))
		meter.report(t, root+"-export", start)
		if root == "/copy" {
			reference = out.Bytes()
		} else if !bytes.Equal(out.Bytes(), reference) {
			t.Fatal("export mismatch")
		}
		start = time.Now()
		must(t, tr.CheckContent(ctx))
		meter.report(t, root+"-check", start)
	}
	if got, _, err := store.Read(ctx, meter, key); err != nil || packfs.Hash(got) != sum {
		t.Fatal("original ZIP changed")
	}
}

// Measure one cold edit in a disposable namespace. Compare the bytes at
// the legacy key with a fresh export after the timed operations.
func cloudSnapshot(t *testing.T, s Server, meter *cloudStore, prefix, sum, mode string) {
	ctx := t.Context()
	dir := prefix + "source_code/projects/app/"
	tr := s.Tree("/linked")
	switch mode {
	case "snapshot", "hybrid", "backup":
		target, err := tree.NewSnapshotTarget(dir+"{version_id}.zip", s.Prefix, "test", "", mode == "snapshot")
		must(t, err)
		tr.Snapshot = target
	case "linked":
	default:
		t.Fatal("expected linked, hybrid, backup or snapshot")
	}
	start := time.Now()
	first, err := tr.LinkZIP(ctx, "0", sum)
	must(t, err)
	meter.report(t, "link", start)
	tr.Cache = nil
	start = time.Now()
	edit, err := tr.WriteContent(ctx, "/.packfs-bench", first.ID, "edit", false, strings.NewReader(strings.Repeat("x", 211)))
	must(t, err)
	meter.report(t, "edit", start)
	start = time.Now()
	if mode == "linked" {
		must(t, tr.CheckContent(ctx))
		return
	}
	var key, sha string
	if mode == "hybrid" || mode == "backup" {
		r, err := tr.ExportSnapshot(ctx, edit.ID, "v7")
		must(t, err)
		meter.report(t, "release", start)
		start = time.Now()
		key, sha = r.Key, r.SHA256
		if key != dir+"v7.zip" || r.Revision != edit.ID {
			t.Fatal("wrong receipt")
		}
	} else {
		key = dir + edit.ID + ".zip"
	}
	raw, _, err := store.Read(ctx, meter, key)
	must(t, err)
	if sha != "" && packfs.Hash(raw) != sha {
		t.Fatal("wrong release digest")
	}
	x, err := tr.Open(ctx, edit.ID)
	must(t, err)
	var out bytes.Buffer
	must(t, x.WriteSnapshot(&out))
	if !bytes.Equal(raw, out.Bytes()) {
		t.Fatal("incorrect ZIP after cold read")
	}
	must(t, tr.CheckContent(ctx))
	meter.report(t, "verify", start)
	if mode != "backup" {
		return
	}
	// One full wave of claims for the same immutable input. Check the
	// archive against all six existing claims, outside the timed backup.
	start = time.Now()
	for i := 1; i <= 5; i++ {
		r, err := tr.ExportSnapshot(ctx, edit.ID, "v"+strconv.Itoa(i))
		must(t, err)
		if r.SHA256 != sha || r.Revision != edit.ID {
			t.Fatal("different release contents")
		}
	}
	meter.report(t, "claims", start)
	var archive bytes.Buffer
	start = time.Now()
	must(t, tr.BackupReleases(ctx, &archive, nil))
	if meter.gets.Load() != 6 || meter.walks.Load() != 1 || meter.puts.Load() != 0 {
		t.Fatal("wrong backup operation counts")
	}
	meter.report(t, "backup", start)
	start = time.Now()
	must(t, tr.RestoreReleases(ctx, bytes.NewReader(archive.Bytes()), int64(archive.Len()), nil))
	if meter.gets.Load() != 6 || meter.puts.Load() != 0 {
		t.Fatal("incomplete or altered claims")
	}
	meter.report(t, "validate", start)
}

// A second namespace with only the three private packs simulates total
// metadata loss. The external archive stays at its original test key.
func cloudReplay(t *testing.T, s Server, meter *cloudStore, prefix, sum, key string) {
	ctx := t.Context()
	var patch bytes.Buffer
	z := zip.NewWriter(&patch)
	w, err := z.Create("review.txt")
	must(t, err)
	_, err = io.WriteString(w, "ready")
	must(t, err)
	must(t, z.Close())
	var want []tree.Receipt
	for _, scope := range []string{"/linked", "/replay"} {
		s.SourceZIPs[scope] = map[string]string{sum: key}
		tr := s.Tree(scope)
		tr.Recoverable = scope == "/replay"
		start := time.Now()
		first, err := tr.LinkZIP(ctx, "0", sum)
		must(t, err)
		meter.report(t, scope+"-link", start)
		tr = s.Tree(scope)
		tr.Cache = tree.NewCache(64 << 20)
		start = time.Now()
		edit, err := tr.MergeZIP(ctx, "/", first.ID, "edit", bytes.NewReader(patch.Bytes()), packfs.Hash(patch.Bytes()))
		must(t, err)
		meter.report(t, scope+"-edit", start)
		start = time.Now()
		x, err := tr.Open(ctx, edit.ID)
		must(t, err)
		v, err := x.Lookup("/review.txt")
		must(t, err)
		var data bytes.Buffer
		must(t, x.File(&data, v))
		if data.String() != "ready" {
			t.Fatal("wrong edited bytes")
		}
		meter.report(t, scope+"-read", start)
		start = time.Now()
		write, _, err := x.PrepareDirectory("/", false)
		must(t, err)
		must(t, write(io.Discard))
		meter.report(t, scope+"-export", start)
		start = time.Now()
		must(t, x.Remove("/review.txt", false, false))
		_, err = x.Commit("delete", packfs.Hash([]byte("delete")))
		must(t, err)
		meter.report(t, scope+"-delete", start)
		if scope == "/replay" {
			start = time.Now()
			want, err = tr.History(ctx)
			must(t, err)
			meter.report(t, "receipt-history", start)
		}
	}
	if len(want) != 3 {
		t.Fatal("expected three revisions")
	}
	dst := cloudReplayReplica(t, s, meter, prefix, want)
	start := time.Now()
	for i, r := range want {
		x, err := dst.Open(ctx, r.ID)
		must(t, err)
		v, err := x.Lookup("/review.txt")
		if i == 1 {
			must(t, err)
			if v.Digest != packfs.Hash([]byte("ready")) {
				t.Fatal("missing historical edit")
			}
		} else if !errors.Is(err, store.Missing) {
			t.Fatal("unexpected file")
		}
	}
	meter.report(t, "replay-versions", start)
}

// Use the same cloud test on both builds. Isolate payload reads from
// metadata and check that recovery retains the physical grouping.
func cloudReplayChain(t *testing.T, s Server, meter *cloudStore, prefix, sum, key string) {
	ctx := t.Context()
	s.SourceZIPs["/replay"] = map[string]string{sum: key}
	tr := s.Tree("/replay")
	tr.Recoverable = true
	tr.Cache = tree.NewCache(64 << 20)
	start := time.Now()
	tip, err := tr.LinkZIP(ctx, "0", sum)
	must(t, err)
	tr.Recoverable = false
	meter.report(t, "link", start)
	// Use uncompressed input so the baseline and candidate receive the
	// same bytes even when the storage method changes.
	names := []string{"one", "two", "three"}
	payload := func(name string) string { return strings.Repeat(name, 256) }
	for _, name := range names {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		must(t, err)
		_, err = io.WriteString(w, payload(name))
		must(t, err)
		must(t, z.Close())
		start = time.Now()
		tip, err = tr.MergeZIP(ctx, "/edits", tip.ID, name, bytes.NewReader(b.Bytes()), packfs.Hash(b.Bytes()))
		must(t, err)
		meter.report(t, name, start)
	}
	start = time.Now()
	history, err := tr.History(ctx)
	must(t, err)
	if len(history) != 4 || history[0].ID != tip.ID {
		t.Fatal("wrong chain")
	}
	meter.report(t, "history", start)
	cold := func(root *tree.Tree, phase string) int64 {
		root.Cache = tree.NewCache(64 << 20)
		start := time.Now()
		x, err := root.Open(ctx, tip.ID)
		must(t, err)
		write, _, err := x.PrepareDirectory("/edits", false)
		must(t, err)
		meter.report(t, phase+"-open", start)
		var b bytes.Buffer
		start = time.Now()
		must(t, write(&b))
		gets := meter.gets.Load()
		meter.report(t, phase+"-export", start)
		z, err := zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
		must(t, err)
		if len(z.File) != len(names) {
			t.Fatal("incomplete export")
		}
		deflated := 0
		for _, f := range z.File {
			if f.Method == zip.Deflate {
				deflated++
			}
		}
		t.Logf("%s deflated=%d", phase, deflated)
		for _, name := range names {
			f, err := z.Open(name)
			must(t, err)
			body, err := io.ReadAll(f)
			must(t, err)
			must(t, f.Close())
			if string(body) != payload(name) {
				t.Fatal("wrong edit")
			}
		}
		return gets
	}
	gets := cold(tr, "original")
	dst := cloudReplayReplica(t, s, meter, prefix, history)
	if after := cold(dst, "rebuilt"); after != gets || gets < 1 {
		t.Fatal("different number of payload GETs", gets, after)
	}
}

func cloudReplayReplica(t *testing.T, s Server, meter *cloudStore, prefix string, want []tree.Receipt) *tree.Tree {
	ctx := t.Context()
	src := s.Tree("/replay")
	s.Prefix = prefix + "replica"
	dst := s.Tree("/replay")
	start := time.Now()
	for _, r := range want {
		rel := "uploads/" + r.ID + "/0"
		raw, _, err := store.Read(ctx, meter, src.Key(rel))
		must(t, err)
		must(t, store.Save(ctx, meter, dst.Key(rel), raw, ""))
	}
	meter.report(t, "stage-replica", start)
	start = time.Now()
	must(t, dst.Rebuild(ctx, want[0].ID, ""))
	meter.report(t, "replay", start)
	start = time.Now()
	got, err := dst.History(ctx)
	must(t, err)
	if !slices.Equal(got, want) {
		t.Fatal("wrong history")
	}
	must(t, dst.CheckContent(ctx))
	meter.report(t, "replay-check", start)
	return dst
}

// Compare storage operations independently of local disk latency. The
// simulator counts requests, including misses, but has no network model.
func TestIdleRootRequests(t *testing.T) {
	ctx := t.Context()
	type calls struct{ get, put, list int64 }
	cost := func(n int) []calls {
		db := store.NewSimStore(1)
		s := Server{DB: db, Token: packfs.Token(), Prefix: "test"}
		for i := range n {
			root := fmt.Sprintf("/idle/%d", i)
			_, err := s.Tree(root).WriteContent(ctx, "/main", "0", "", false, strings.NewReader(root))
			must(t, err)
		}
		m := &cloudStore{Store: db}
		s.DB = struct{ store.Store }{m}
		s.Cache = tree.NewCache(1 << 20)
		h := httptest.NewServer(s)
		defer h.Close()
		c, err := packfs.New(h.URL, s.Token, "/new")
		must(t, err)
		dir := t.TempDir()
		path := filepath.Join(dir, "main")
		must(t, os.WriteFile(path, []byte("one"), 0600))
		info, err := os.Stat(path)
		must(t, err)
		opts := packfs.Options{Base: "0", CacheDir: t.TempDir()}
		var result []calls
		for _, phase := range []string{"first", "idle", "edit"} {
			if phase == "edit" {
				must(t, os.WriteFile(path, []byte("two"), 0600))
				must(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
			}
			plan, err := c.Sync(ctx, dir, "/", opts)
			must(t, err)
			got := calls{m.gets.Swap(0), m.puts.Swap(0), m.walks.Swap(0)}
			if (plan.Revision == opts.Base) != (phase == "idle") || (got.put == 0) != (phase == "idle") ||
				(phase != "first" && got.list != 0) {
				t.Fatalf("unexpected %s result %+v %+v", phase, plan, got)
			}
			t.Logf("idle=%d %s %+v", n, phase, got)
			result = append(result, got)
			opts.Base, opts.Verify = plan.Revision, true
		}
		return result
	}
	if empty, busy := cost(0), cost(100); !slices.Equal(empty, busy) {
		t.Fatalf("unrelated roots changed store requests: %+v vs %+v", empty, busy)
	}
}

// Restore a grouped or fragmented tree on a cold second node. Check the
// seed, source, tip and restored file outside the timed span.
func cloudRootRestore(t *testing.T, meter *cloudStore, writer, reader *packfs.Client, fragmented bool) {
	ctx := t.Context()
	count := 4096
	if fragmented {
		count = 10240
	}
	start := time.Now()
	first := fixture(t, writer, count)
	meter.report(t, "seed", start)
	const path = "/src/d000/f000001.txt"
	const edits = 9
	target := first
	start = time.Now()
	if fragmented {
		// Replace alternate 512-row leaves in separate commits. The
		// untouched leaves now require disjoint reads of the seed.
		for j := 0; j < edits; j++ {
			i := 1 + 1024*j
			name := fmt.Sprintf("/src/d%03d/f%06d.txt", i/500, i)
			body := fmt.Sprintf("fragment-%06d", i)
			next, err := writer.WriteContent(ctx, name, target.ID, body, false, strings.NewReader(body), int64(len(body)))
			must(t, err)
			target = next
		}
	}
	tip, err := writer.WriteContent(ctx, path, target.ID, "edit", false, strings.NewReader("edited"), 6)
	must(t, err)
	meter.report(t, "edit", start)
	start = time.Now()
	restored, err := reader.Apply(ctx, "copy", packfs.Operation{Path: "/", To: "/", Overwrite: true, Revision: target.ID, Base: tip.ID, Token: "restore"})
	must(t, err)
	ranges := meter.ranges.Load()
	meter.report(t, "restore", start)
	if restored.Parent != tip.ID {
		t.Fatal("wrong restore parent")
	}
	if fragmented {
		if ranges < 8 {
			t.Fatalf("fragmented restore issued only %d range reads", ranges)
		}
		history, err := writer.History(ctx)
		must(t, err)
		if len(history) != edits+3 || history[0].ID != restored.ID || history[1].ID != tip.ID || history[2].ID != target.ID {
			t.Fatal("incorrect history after fragmented restore")
		}
		var b strings.Builder
		must(t, writer.Download(ctx, path, first.ID, &b))
		if b.String() != "package demo // 000001\n" {
			t.Fatal("seed changed after restore")
		}
	}
	var source []packfs.File
	for _, rev := range []packfs.Revision{target, tip, restored} {
		got, err := writer.Walk(ctx, "/src", rev.ID)
		must(t, err)
		if len(got.Files) != count+(count+499)/500 {
			t.Fatal("incorrect entry count", len(got.Files))
		}
		if rev.ID == target.ID {
			source = got.Files
		} else if rev.ID == restored.ID && !slices.Equal(source, got.Files) {
			t.Fatal("restored entries differ from source")
		}
		var b strings.Builder
		must(t, writer.Download(ctx, path, rev.ID, &b))
		want := "package demo // 000001\n"
		if rev.ID == tip.ID {
			want = "edited"
		} else if fragmented {
			want = "fragment-000001"
		}
		if b.String() != want {
			t.Fatal("incorrect content after restore")
		}
	}
}

// Use a fresh root and a verified full archive on each run. Keep the
// local ZIP check outside the live object verification timers.
func cloudCheckpoint(t *testing.T, s Server, meter *cloudStore) {
	ctx := t.Context()
	tr := s.Tree("/checkpoint")
	base := "0"
	var first string
	start := time.Now()
	for i := range 8 {
		body := bytes.Repeat([]byte{byte(i)}, 4096)
		r, err := tr.WriteContent(ctx, "/file", base, fmt.Sprint(i), false, bytes.NewReader(body))
		must(t, err)
		if r.Parent != base {
			t.Fatal("unexpected parent")
		}
		if i == 0 {
			first = r.ID
		}
		base = r.ID
	}
	meter.report(t, "edits", start)
	start = time.Now()
	var archive bytes.Buffer
	must(t, tr.BackupMetadata(ctx, &archive))
	cp, same, err := tr.Checkpoint(ctx, io.NewSectionReader(bytes.NewReader(archive.Bytes()), 0, int64(archive.Len())), nil)
	must(t, err)
	if !same {
		t.Fatal("checkpoint changed")
	}
	meter.report(t, "snapshot", start)
	for _, phase := range []string{"checkpoint", "content"} {
		start = time.Now()
		must(t, tr.CheckAgainst(ctx, cp, phase == "content"))
		if meter.puts.Load() != 0 || meter.walks.Load() != 1 || meter.gets.Load() < 18 {
			t.Fatal("unexpected verification workload")
		}
		meter.report(t, phase, start)
	}
	// A stale edit with a fresh token must conflict, without any write.
	start = time.Now()
	_, err = tr.WriteContent(ctx, "/file", first, "stale", false, strings.NewReader("data"))
	if !errors.Is(err, store.Conflict) || meter.puts.Load() != 0 || meter.gets.Load() == 0 {
		t.Fatal("unexpected stale write", err)
	}
	meter.report(t, "stale", start)
	// A complete replica needs verification only. No objects may change.
	start = time.Now()
	must(t, tr.RestoreMetadata(ctx, bytes.NewReader(archive.Bytes()), int64(archive.Len())))
	if meter.puts.Load() != 0 || meter.gets.Load() == 0 {
		t.Fatal("unexpected replica verification workload")
	}
	meter.report(t, "repair", start)
}

// Measure a grouped checkpoint without damaging the store. One edit replaces
// a frame and leaves the old group reachable from the previous revision.
func cloudGroups(t *testing.T, s Server, meter *cloudStore) {
	ctx := t.Context()
	tr := s.Tree("/groups")
	dirs := make([]packfs.RevisionOperation, 2048)
	for i := range dirs {
		dirs[i] = packfs.RevisionOperation{Op: "mkdir", Path: fmt.Sprintf("/d%04d", i)}
	}
	req := packfs.RevisionRequest{Operations: dirs}
	start := time.Now()
	first, err := tr.Publish(ctx, "0", "seed", req)
	must(t, err)
	x, err := tr.Open(ctx, first.ID)
	must(t, err)
	if len(x.Pages) < 4 || x.Pages[0].Length == 0 || x.Pages[0].Key != x.Pages[1].Key {
		t.Fatal("expected grouped frames")
	}
	tip, err := tr.WriteContent(ctx, "/d0512/a", first.ID, "edit", false, strings.NewReader("hello"))
	must(t, err)
	if tip.Parent != first.ID {
		t.Fatal("unexpected parent")
	}
	meter.report(t, "setup", start)
	start = time.Now()
	if _, err = tr.Publish(ctx, first.ID, "conflict", req); !errors.Is(err, store.Conflict) || meter.puts.Load() != 0 {
		t.Fatal("expected stale batch")
	}
	meter.report(t, "batch", start)
	start = time.Now()
	again, err := tr.WriteContent(ctx, "/d0512/a", first.ID, "edit", false, strings.NewReader("hello"))
	must(t, err)
	if again != tip || meter.puts.Load() != 0 {
		t.Fatal("current receipt mismatch or write")
	}
	meter.report(t, "retry", start)
	start = time.Now()
	again, err = tr.Publish(ctx, "0", "seed", req)
	must(t, err)
	if again != first || meter.puts.Load() != 0 {
		t.Fatal("historical receipt mismatch or write")
	}
	meter.report(t, "older", start)
	start = time.Now()
	var archive bytes.Buffer
	must(t, tr.BackupMetadata(ctx, &archive))
	cp, same, err := tr.Checkpoint(ctx, io.NewSectionReader(bytes.NewReader(archive.Bytes()), 0, int64(archive.Len())), nil)
	must(t, err)
	if !same {
		t.Fatal("checkpoint changed")
	}
	meter.report(t, "snapshot", start)
	for _, phase := range []string{"check", "repair"} {
		start = time.Now()
		if phase == "check" {
			must(t, tr.CheckAgainst(ctx, cp, true))
		} else {
			must(t, tr.RestoreMetadata(ctx, bytes.NewReader(archive.Bytes()), int64(archive.Len())))
		}
		if meter.puts.Load() != 0 || meter.gets.Load() == 0 {
			t.Fatal("expected verification only")
		}
		meter.report(t, phase, start)
	}
}

func TestCheckpointGroupsOnDisk(t *testing.T) {
	meter := &cloudStore{Store: store.Disk(t.TempDir())}
	db := struct {
		store.Store
		store.SizedWalker
	}{meter, meter}
	cloudGroups(t, Server{DB: db, Token: packfs.Token(), Prefix: "test"}, meter)
}
