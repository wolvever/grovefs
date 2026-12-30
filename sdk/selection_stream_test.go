package packfs

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func frame(index uint32, method uint16, body []byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, index)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(body)))
	b = binary.LittleEndian.AppendUint16(b, method)
	return append(b, body...)
}

func TestSelectionWindow(t *testing.T) {
	const count = 2048
	names := make([]string, count)
	src := make(map[string]File, count)
	for i := range names {
		names[i] = fmt.Sprintf("/d%03d/f%04d", i/8, i)
	}
	for _, tc := range []struct{ stride, size, first, next int }{
		{1, 32, 128, 128},
		{37, 32, 128, 1024},
		{37, 2048, 128, 512},
	} {
		var stream bytes.Buffer
		data := make([]byte, tc.size)
		for i, name := range names {
			src[name] = File{Size: int64(tc.size)}
			stream.Write(frame(uint32(i*tc.stride%count), zip.Store, data))
		}
		total := 0
		_, err := readSelection(t.Context(), &stream, names, src, func(batch []pullJob) error {
			limit := tc.next
			if total == 0 || runtime.GOOS != "linux" {
				limit = tc.first
			}
			if len(batch) != min(count-total, limit) {
				t.Fatalf("stride %d, size %d at %d: got %d jobs", tc.stride, tc.size, total, len(batch))
			}
			total += len(batch)
			return nil
		})
		if err != nil || total != count {
			t.Fatal(total, err)
		}
	}
}

func deflated(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, e := flate.NewWriter(&buf, flate.BestSpeed)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.Write(raw); e != nil {
		t.Fatal(e)
	}
	if e = w.Close(); e != nil {
		t.Fatal(e)
	}
	return buf.Bytes()
}

func TestSelectionStrictFrames(t *testing.T) {
	files := map[string]File{"/a": {Size: 1}, "/b": {Size: 1}}
	paths := []string{"/a", "/b"}
	good := frame(1, zip.Store, []byte("a"))
	first := frame(0, zip.Store, []byte("b"))
	for name, body := range map[string][]byte{
		"duplicate": append(slices.Clone(good), good...),
		"missing":   good,
		"truncated": append(slices.Clone(good), first[:10]...),
		"trailer":   append(append(slices.Clone(good), first...), 0),
		"index":     frame(2, zip.Store, nil),
		"encoding":  frame(0, 3, nil),
		"length":    frame(0, zip.Store, make([]byte, 32769)),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := readSelection(t.Context(), bytes.NewReader(body), paths, files, func([]pullJob) error {
				t.Fatal("published an invalid batch")
				return nil
			})
			if err == nil {
				t.Fatal("accepted an invalid response")
			}
		})
	}
	raw := bytes.Repeat([]byte("e"), 32768)
	z := deflated(t, raw)
	job := pullJob{method: zip.Deflate, raw: z}
	data, err := job.decode(make([]byte, 32768))
	if err != nil || !bytes.Equal(data, raw) {
		t.Fatal("bad full-size frame", err)
	}
	for _, bad := range [][]byte{z[:len(z)-1], append(slices.Clone(z), 0), deflated(t, raw[:20]), deflated(t, append(raw, 0))} {
		job.raw = bad
		if _, err = job.decode(make([]byte, 32768)); err == nil {
			t.Fatal("accepted a damaged DEFLATE record")
		}
	}
}

func TestSelectionPull(t *testing.T) {
	const count = 130
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	paths := make([]string, count)
	src := map[string]File{"/": {Directory: true}, "/skip": {Size: 1 << 20}}
	var packets [][]byte
	for i := range paths {
		name := fmt.Sprintf("data%03d", i)
		paths[i] = "/" + name
		b := []byte(strings.Repeat("x", i))
		src[paths[i]] = File{Path: paths[i], Size: int64(i), Digest: Hash(b)}
		if i == 1 {
			packets = append(packets, frame(uint32(i), zip.Deflate, deflated(t, b)))
		} else {
			packets = append(packets, frame(uint32(i), zip.Store, b))
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte("old"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// Deliver an empty stored file first, then a different order from the request.
	slices.Reverse(packets[1:128])
	body := bytes.Join(packets, nil)
	ready := make(chan struct{})
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var s Selection
		if r.Header.Get("Accept") != SelectionMediaType || json.NewDecoder(r.Body).Decode(&s) != nil || !slices.Equal(s.Paths, paths) {
			t.Error("selection request mismatch")
			http.Error(w, "invalid request", 400)
			return
		}
		w.Header().Set("Content-Type", SelectionMediaType)
		if n == 1 {
			w.Write(body[:len(body)-len(packets[129])])
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-ready:
			}
			w.Write(packets[129])
		} else {
			bad := slices.Clone(body)
			bad[len(bad)-1] ^= 1
			w.Write(bad)
		}
	}))
	defer srv.Close()
	c, err := New(srv.URL, Token(), "/")
	if err != nil {
		t.Fatal(err)
	}
	pull := func() (Plan, error) {
		plan := Plan{}
		err := c.pull(ctx, dir, "/", Token(), src, paths, nil, &plan, Options{Workers: 4}, nil)
		return plan, err
	}
	// The server withholds the final record until a verified file is visible.
	go func() {
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if st, e := os.Stat(filepath.Join(dir, "data000")); e == nil && st.Size() == 0 {
					close(ready)
					return
				}
			}
		}
	}()
	plan, err := pull()
	if err != nil || plan.Sent != int64(len(body)) {
		t.Fatal(plan, err)
	}
	for i, k := range paths {
		got, e := os.ReadFile(filepath.Join(dir, k[1:]))
		if e != nil || string(got) != strings.Repeat("x", i) {
			t.Fatal(k, e)
		}
	}
	dst := filepath.Join(dir, "data129")
	if e := os.WriteFile(dst, []byte("keep"), 0644); e != nil {
		t.Fatal(e)
	}
	if _, e := pull(); e == nil {
		t.Fatal("accepted checksum mismatch")
	}
	if got, e := os.ReadFile(dst); e != nil || string(got) != "keep" {
		t.Fatal("damaged original", e)
	}
	files, e := os.ReadDir(dir)
	if e != nil || len(files) != count || calls.Load() != 2 {
		t.Fatal("file leak or unexpected retry", e)
	}
}

func TestStagedSelection(t *testing.T) {
	// Cross the initial checkout threshold and two frame batches.
	const count = 257
	rev := Token()
	names := []string{"/pkg", "/pkg/src"}
	src := map[string]File{"/pkg": {Directory: true}, "/pkg/src": {Directory: true}}
	var packets [][]byte
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for i := range count {
		name := fmt.Sprintf("src/%03d", i)
		k, data := "/pkg/"+name, []byte(name)
		names = append(names, k)
		src[k] = File{Path: k, Size: int64(len(data)), Digest: Hash(data)}
		packets = append(packets, frame(uint32(i), zip.Store, data))
		f, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	slices.Reverse(packets)
	stream := bytes.Join(packets, nil)
	for _, mode := range []string{"stream", "zip", "revision", "truncated", "duplicate", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				q := r.URL.Query()
				if r.Method != "GET" || r.URL.Path != "/api/v2/files/content" || q.Get("path") != "/pkg" || q.Get("revision") != rev || r.Header.Get("Accept") != SelectionMediaType {
					t.Error("expected a pinned directory GET with stream support")
				}
				if mode == "zip" {
					w.Header().Set("Content-Type", "application/zip")
					w.Write(archive.Bytes())
					return
				}
				if mode == "revision" {
					w.Header().Set("X-PackFS-Revision", Token())
				}
				w.Header().Set("Content-Type", SelectionMediaType)
				w.Write(stream[:len(stream)-len(packets[count-1])])
				switch mode {
				case "truncated":
					w.Write(packets[count-1][:11])
				case "duplicate":
					w.Write(packets[0])
				case "cancel":
					w.(http.Flusher).Flush()
					cancel()
					<-r.Context().Done()
				default:
					w.Write(packets[count-1])
				}
			}))
			t.Cleanup(server.Close)
			c, err := New(server.URL, Token(), "/")
			if err != nil {
				t.Fatal(err)
			}
			parent := t.TempDir()
			dst := filepath.Join(parent, "out")
			var plan Plan
			cache := map[string]*item{}
			err = c.pull(ctx, dst, "/pkg", rev, src, names, nil, &plan, Options{CacheDir: t.TempDir()}, cache)
			files, readErr := os.ReadDir(parent)
			if readErr != nil || calls.Load() != 1 {
				t.Fatal("unexpected retry or unreadable parent", calls.Load(), readErr)
			}
			if mode != "stream" && mode != "zip" {
				if err == nil || errors.Is(err, context.DeadlineExceeded) || len(files) != 0 {
					t.Fatal("failed checkout stalled or left files", err, files)
				}
				return
			}
			if err != nil || len(files) != 1 || len(cache) != count {
				t.Fatal("incomplete checkout", err, files, len(cache))
			}
			for _, k := range names[2:] {
				data, err := os.ReadFile(filepath.Join(dst, strings.TrimPrefix(k, "/pkg/")))
				if err != nil || Hash(data) != src[k].Digest || cache[k] == nil || cache[k].Digest != src[k].Digest {
					t.Fatal("incorrect checkout", k, err)
				}
			}
		})
	}
}

func TestStreamCancel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", SelectionMediaType)
		for i := range 129 {
			w.Write(frame(uint32(i), zip.Store, nil))
		}
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	c, err := New(server.URL, Token(), "/")
	if err != nil {
		t.Fatal(err)
	}
	var s Selection
	src := map[string]File{}
	for i := range 130 {
		k := fmt.Sprintf("/%d", i)
		s.Paths = append(s.Paths, k)
		src[k] = File{}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, ok, err := c.streamSelection(ctx, s, false, src, io.Discard, 2, func(context.Context, []pullJob) error { return Invalid })
	if err != Invalid || !ok || ctx.Err() != nil {
		t.Fatal("blocked stream did not stop after local failure", err)
	}
}
