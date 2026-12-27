package server

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/wolvever/packfs/internal/store"
	g "github.com/wolvever/packfs/sdk"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	return measured{r, &c.in}, etag, nil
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
	prefix := "packfs-tests/" + g.Token() + "/"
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
			if e := db.Delete(ctx, k); e != nil {
				t.Errorf("delete: %T", e)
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
	meter := &cloudStore{Store: db, Direct: db.(store.Direct), SignedReader: db.(store.SignedReader), Composer: db.(store.Composer), Multipart: db.(store.Multipart), PartCopier: db.(store.PartCopier)}
	s := Server{DB: meter, Token: g.Token(), Prefix: prefix + "roots"}
	a := httptest.NewServer(s)
	defer a.Close()
	b := httptest.NewServer(s)
	defer b.Close()
	c, _ := g.New(a.URL, s.Token, "/project")
	reader, _ := g.New(b.URL, s.Token, "/project")
	if os.Getenv("PACKFS_TEST_MULTIPART") != "" {
		cloudMultipart(t, s, meter, c, reader)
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
		files[paths[3]] = bytes.Repeat([]byte("z"), g.SmallFile+1)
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
	if e := os.WriteFile(filepath.Join(dir, "blob"), make([]byte, g.SmallFile+1), 0644); e != nil {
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
		p, e := c.Sync(ctx, dir, "/", g.Options{})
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
		if _, e = reader.Sync(ctx, t.TempDir(), "/", g.Options{Pull: true, Revision: p.Revision}); e != nil {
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
			_, e = reader.Sync(ctx, t.TempDir(), "/", g.Options{Pull: true, Revision: v.ID})
			must(t, e)
			meter.report(t, "archived-restore", start)
		}
	}
}

// Verify the actual provider protocol, including a range across a part boundary.
func cloudMultipart(t *testing.T, s Server, meter *cloudStore, a, b *g.Client) {
	ctx := t.Context()
	data := make([]byte, g.PackLimit+17)
	copy(data, "packfs")
	copy(data[g.PackLimit-4:], "boundary")
	file := &g.File{Path: "/large", Size: int64(len(data)), Digest: g.Hash(data)}
	input := g.Upload{Operation: g.Operation{Path: "/", Token: g.Token()}, FileCount: 1}
	for _, chunk := range [][]byte{data[:g.PackLimit], data[g.PackLimit:]} {
		input.Parts = append(input.Parts, g.Part{Kind: "blob", File: file, Size: int64(len(chunk)), Digest: g.Hash(chunk)})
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
		chunk := data[i*g.PackLimit:][:input.Parts[i].Size]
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
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", g.PackLimit-4, g.PackLimit+3))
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
	data[len(data)-1]++
	name := filepath.Join(t.TempDir(), "large")
	must(t, os.WriteFile(name, data, 0600))
	start = time.Now()
	p, e := a.Sync(ctx, name, "/large", g.Options{CacheDir: t.TempDir()})
	must(t, e)
	if p.Sent != 17 || meter.copied.Load() != g.PackLimit {
		t.Fatalf("expected only tail upload: %+v", p)
	}
	f, e := b.Stat(ctx, "/large", p.Revision)
	must(t, e)
	if f.Digest != g.Hash(data) {
		t.Fatal("tail update mismatch")
	}
	meter.report(t, "64 MiB reused, 17 bytes sent", start)
}
