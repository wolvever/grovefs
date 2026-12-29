package server

import (
	"bytes"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	g "github.com/wolvever/packfs/sdk"
)

// TAR metadata edits and an insertion exercise both a local chunk
// scan and the pinned base shortcut. Keep headers far enough apart
// that some unchanged chunks survive the shifted TAR alignment.
func TestDeltaCheckout(t *testing.T) {
	ctx := t.Context()
	s := Server{DB: store.NewSimStore(7), Prefix: "delta", Token: g.Token()}
	var fallback, truncate atomic.Bool
	var requests, combined atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/sync/changes" && r.Header.Get("Accept") == g.ChangeDeltaMediaType {
			combined.Add(1)
			if fallback.Load() {
				r.Header.Del("Accept")
			} else if truncate.Load() {
				w.Header().Set("Content-Type", g.ChangeDeltaMediaType)
				w.Write([]byte{20, 0, 0, 0, 1})
				return
			}
		}
		if r.URL.Path == "/api/v2/sync/downloads/delta" {
			requests.Add(1)
			if fallback.Load() {
				// Simulate a server without the optional delta endpoint.
				r.URL.Path = "/api/v2/sync/unsupported"
				s.ServeHTTP(w, r)
				return
			}
			if truncate.Load() {
				w.Header().Set("Content-Type", g.DeltaMediaType)
				w.Write([]byte{20, 0, 0, 0, 1})
				return
			}
		}
		s.ServeHTTP(w, r)
	}))
	defer h.Close()
	c, err := g.New(h.URL, s.Token, "/project", g.WithAPIVersion("v2"))
	must(t, err)
	source := t.TempDir()
	original := make([]byte, 10<<20)
	rand.NewChaCha8([32]byte{7}).Read(original)
	for i := 0; i < len(original); i += 2 << 20 {
		copy(original[i+257:], "ustar")
	}
	upload := func(data []byte) string {
		t.Helper()
		must(t, os.WriteFile(filepath.Join(source, "file.bin"), data, 0600))
		p, err := c.Sync(ctx, source, "/", g.Options{ChunkFiles: true})
		must(t, err)
		return p.Revision
	}
	a := upload(original)
	updated := bytes.Clone(original)
	updated[136] ^= 1
	updated[1<<20] ^= 1
	b := upload(updated)
	shifted := append([]byte{3}, updated...)
	d := upload(shifted)
	tree := s.Tree("/project")
	stale, stream, err := tree.ChangesWithDelta(ctx, "/", a, b, g.Hash(updated))
	must(t, err)
	if stream != nil || stale.Revision != b || len(stale.Files) != 1 {
		t.Fatal("stale base digest must return just the listing")
	}
	if _, stream, err := tree.ChangesWithDelta(ctx, "/", a, g.Token(), g.Hash(original)); err == nil || stream != nil {
		t.Fatal("served a revision outside the retained history")
	}
	for _, index := range []string{"", t.TempDir()} {
		local := t.TempDir()
		pull := func(id string, expect []byte, delta bool) {
			t.Helper()
			plan, err := c.Sync(ctx, local, "/", g.Options{Pull: true, Revision: id, CacheDir: index})
			must(t, err)
			if plan.Revision != id || plan.Added != 1 || plan.Sent <= 0 || delta && plan.Sent >= int64(len(expect))/2 || !delta && plan.Sent != int64(len(expect)) {
				t.Fatalf("unexpected checkout indexed=%t, delta=%t: %+v", index != "", delta, plan)
			}
			got, err := os.ReadFile(filepath.Join(local, "file.bin"))
			must(t, err)
			if !bytes.Equal(got, expect) {
				t.Fatal("wrong checkout bytes")
			}
		}
		pull(a, original, false)
		pull(b, updated, true)
		pull(d, shifted, true)
		pull(a, original, true)
		truncate.Store(true)
		_, err = c.Sync(ctx, local, "/", g.Options{Pull: true, Revision: b, CacheDir: index})
		if err == nil {
			t.Fatal("accepted a truncated response")
		}
		got, e := os.ReadFile(filepath.Join(local, "file.bin"))
		must(t, e)
		if !bytes.Equal(got, original) {
			t.Fatal("damaged existing checkout")
		}
		truncate.Store(false)
		fallback.Store(true)
		pull(b, updated, false)
		fallback.Store(false)
		p, err := c.Sync(ctx, local, "/", g.Options{Pull: true, Revision: b, CacheDir: index})
		must(t, err)
		if p.Sent != 0 || p.Added != 0 {
			t.Fatal("unchanged checkout transferred data")
		}
	}
	// Without an index each edit uses POST. A legacy changes response
	// triggers one POST on the indexed checkout too.
	if requests.Load() != 6 || combined.Load() != 5 {
		t.Fatalf("delta requests: POST %d, combined %d", requests.Load(), combined.Load())
	}

	// The index still names the old file. The actual base may no longer
	// match it when the server returns the combined stream.
	local := t.TempDir()
	opts := g.Options{Pull: true, Revision: a, CacheDir: t.TempDir()}
	_, err = c.Sync(ctx, local, "/", opts)
	must(t, err)
	opts.Revision = b
	opts.DryRun = true
	p, err := c.Sync(ctx, local, "/", opts)
	must(t, err)
	if p.Sent != 0 || combined.Load() != 5 {
		t.Fatal("dry run requested file contents")
	}
	opts.DryRun = false
	name := filepath.Join(local, "file.bin")
	must(t, os.WriteFile(name, shifted, 0600))
	p, err = c.Sync(ctx, local, "/", opts)
	must(t, err)
	got, err := os.ReadFile(name)
	must(t, err)
	if !bytes.Equal(got, updated) || p.Sent != int64(len(updated)) {
		t.Fatal("used a delta against a changed local base")
	}
}

func TestDeltaFormatAndBounds(t *testing.T) {
	s := Server{DB: store.NewSimStore(11), Token: g.Token(), Prefix: "delta"}
	for _, r := range []g.DeltaRequest{
		{Path: "/f", Revision: g.Token()},
		{Path: "/f", Revision: g.Token(), Base: g.Token(), Digest: g.Hash(nil), Chunks: []g.DeltaChunk{{Hash: g.Hash(nil)}}},
		{Path: "/f", Revision: "", Base: g.Token(), Digest: g.Hash(nil)},
	} {
		if _, err := s.Tree("/root").PrepareDelta(t.Context(), r); err != g.Invalid {
			t.Fatalf("bad delta request: %v", err)
		}
	}
}
