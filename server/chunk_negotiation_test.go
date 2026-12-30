package server

import (
	"archive/tar"
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

func makeShiftedTar(t *testing.T, shiftByte bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	if shiftByte {
		buf.WriteByte('X')
	}
	tw := tar.NewWriter(&buf)
	for i := range 8 {
		body := bytes.Repeat([]byte{byte('0' + i), 'a', 'b', 'c', 'd', 'e', 'f', 'g'}, 64<<10) // 512 KiB each -> 4 MiB total
		hdr := &tar.Header{
			Name:    "file" + string(rune('a'+i)) + ".bin",
			Mode:    0644,
			Size:    int64(len(body)),
			ModTime: time.Unix(1700000000, 0),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCloudChunkNegotiationAndShift(t *testing.T) {
	ctx := context.Background()
	sim := store.NewSimStore(42)
	s := Server{DB: sim, Prefix: "cloud", Token: packfs.Token(), ChunkCloud: true, Cache: tree.NewCache(16 << 20)}
	h := httptest.NewServer(s)
	defer h.Close()

	c, err := packfs.New(h.URL, s.Token, "/repo")
	must(t, err)

	dir := t.TempDir()
	data1 := makeShiftedTar(t, false)
	must(t, os.WriteFile(filepath.Join(dir, "bundle.tar"), data1, 0644))

	p1, err := c.Sync(ctx, dir, "/", packfs.Options{ChunkFiles: true})
	must(t, err)
	if p1.Sent == 0 {
		t.Fatal("expected initial upload bytes > 0")
	}

	// Shift entire 4 MiB archive by 1 byte at offset 0.
	data2 := makeShiftedTar(t, true)
	must(t, os.WriteFile(filepath.Join(dir, "bundle.tar"), data2, 0644))
	p2, err := c.Sync(ctx, dir, "/", packfs.Options{ChunkFiles: true})
	must(t, err)
	if p2.Sent >= int64(len(data2))/5 {
		t.Fatalf("expected shifted CDC upload < 20%% of %d B, sent %d B", len(data2), p2.Sent)
	}

	// Verify both revisions reconstruct byte-for-byte.
	var out1, out2 bytes.Buffer
	must(t, c.Download(ctx, "/bundle.tar", p1.Revision, false, &out1))
	must(t, c.Download(ctx, "/bundle.tar", p2.Revision, false, &out2))
	if !bytes.Equal(out1.Bytes(), data1) {
		t.Fatal("rev1 content mismatch")
	}
	if !bytes.Equal(out2.Bytes(), data2) {
		t.Fatal("rev2 content mismatch")
	}
	must(t, s.Tree("/repo").Check(ctx))
}

func TestChunkNegotiationRejectsForgedBaseAndTamperedPack(t *testing.T) {
	ctx := context.Background()
	sim := store.NewSimStore(99)
	s := Server{DB: sim, Prefix: "sec", Token: packfs.Token(), ChunkCloud: true}
	h := httptest.NewServer(s)
	defer h.Close()

	c, err := packfs.New(h.URL, s.Token, "/repo")
	must(t, err)

	fakeHash := packfs.Hash([]byte("not-in-base"))
	req := packfs.Upload{
		Operation: packfs.Operation{Path: "/", Base: "0"},
		FileCount: 1,
		Chunked: []packfs.ChunkFile{{
			File:   packfs.File{Path: "/evil.bin", Size: 100, Digest: fakeHash},
			Blocks: []packfs.ChunkBlock{{Hash: fakeHash, Size: 100, PackPart: -1}},
		}},
	}
	ticket, err := c.Begin(ctx, req)
	must(t, err)
	if _, err = c.Commit(ctx, ticket.ID); err == nil {
		t.Fatal("expected forged PackPart -1 to be rejected")
	}

	// Reject bad headerSHA256 at Begin.
	reqBadHdr := req
	reqBadHdr.Chunked = []packfs.ChunkFile{{
		File:       packfs.File{Path: "/evil.bin", Size: 100, Digest: fakeHash},
		Headers:    make([]byte, 24),
		HeaderHash: fakeHash,
		Blocks:     []packfs.ChunkBlock{{Hash: fakeHash, Size: 100, PackPart: -1}},
	}}
	if _, err = c.Begin(ctx, reqBadHdr); err == nil {
		t.Fatal("expected invalid headerSHA256 to be rejected")
	}

	// Reject tampered chunk bytes inside chunkpack.
	payload := bytes.Repeat([]byte("A"), packfs.MinChunk)
	wrong := bytes.Repeat([]byte("B"), packfs.MinChunk)
	reqTamper := packfs.Upload{
		Operation: packfs.Operation{Path: "/", Base: "0"},
		FileCount: 1,
		Parts:     []packfs.Part{{Kind: "chunkpack", Size: int64(len(wrong)), Digest: packfs.Hash(wrong)}},
		Chunked: []packfs.ChunkFile{{
			File:   packfs.File{Path: "/t.bin", Size: int64(len(payload)), Digest: packfs.Hash(payload)},
			Blocks: []packfs.ChunkBlock{{Hash: packfs.Hash(payload), Size: len(payload), PackPart: 0, Offset: 0, Length: len(wrong)}},
		}},
	}
	ticket2, err := c.Begin(ctx, reqTamper)
	must(t, err)
	must(t, c.Put(ctx, ticket2, 0, bytes.NewReader(wrong), int64(len(wrong))))
	if _, err = c.Commit(ctx, ticket2.ID); err == nil {
		t.Fatal("expected tampered chunkpack digest mismatch to be rejected")
	}
}

func TestChunkCloudServerSideAndTrustedMode(t *testing.T) {
	ctx := context.Background()
	sim := store.NewSimStore(7)
	s := Server{DB: sim, Prefix: "cc", Token: packfs.Token(), ChunkCloud: true, TrustClientSHA256: true}
	h := httptest.NewServer(s)
	defer h.Close()

	c, err := packfs.New(h.URL, s.Token, "/repo")
	must(t, err)

	dir := t.TempDir()
	data := makeShiftedTar(t, false)
	must(t, os.WriteFile(filepath.Join(dir, "srv.tar"), data, 0644))

	// Standard upload (not ChunkFiles) triggers server-side ChunkCloud.
	p1, err := c.Sync(ctx, dir, "/", packfs.Options{})
	must(t, err)
	var out bytes.Buffer
	must(t, c.Download(ctx, "/srv.tar", p1.Revision, false, &out))
	if !bytes.Equal(out.Bytes(), data) {
		t.Fatal("server-side ChunkCloud roundtrip mismatch")
	}
	if sim.ObjectCount("cc/") < 3 {
		t.Fatal("expected .blocks recipe + pack objects in SimStore")
	}

	// Trusted mode records Verification == "chunks" on ChunkFiles uploads.
	data2 := makeShiftedTar(t, true)
	must(t, os.WriteFile(filepath.Join(dir, "srv.tar"), data2, 0644))
	opts := packfs.Options{ChunkFiles: true, CacheDir: t.TempDir(), ReuseFiles: true}
	p2, err := c.Sync(ctx, dir, "/", opts)
	must(t, err)
	st, err := c.Stat(ctx, "/srv.tar", p2.Revision)
	must(t, err)
	if st.Verification != "chunks" {
		t.Fatalf("expected verification=chunks, got %q", st.Verification)
	}
	// Neither the synthetic local listing nor another upload in the same
	// request can establish server verification for these chunked copies.
	for _, name := range []string{"copy1.tar", "copy2.tar"} {
		must(t, os.WriteFile(filepath.Join(dir, name), data2, 0644))
	}
	p3, err := c.Sync(ctx, dir, "/", opts)
	must(t, err)
	if p3.Reused != 0 || p3.Added != 2 {
		t.Fatalf("trusted chunked source reused: %+v", p3)
	}
	must(t, s.Tree("/repo").Check(ctx))
}
