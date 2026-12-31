package packfs

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// Repeat the same input bytes to keep the OS page cache warm. The ZIP
// contains different names and goes through normal checksum validation.
func BenchmarkPack(b *testing.B) {
	name := filepath.Join(b.TempDir(), "input")
	data := bytes.Repeat([]byte("fn sample() {} // comment\n"), 256)
	if e := os.WriteFile(name, data, 0600); e != nil {
		b.Fatal(e)
	}
	var batch []item
	for i := range 128 {
		batch = append(batch, item{File: File{Path: fmt.Sprintf("/file%d", i), Size: int64(len(data)), Digest: Hash(data)}, local: name})
	}
	b.SetBytes(int64(len(batch) * len(data)))
	for b.Loop() {
		if _, e := pack(b.Context(), "/", batch, io.Discard); e != nil {
			b.Fatal(e)
		}
	}
}

func TestEncodedPackBudget(t *testing.T) {
	name := filepath.Join(t.TempDir(), "source")
	data := bytes.Repeat([]byte("source contents"), 8192)
	if e := os.WriteFile(name, data, 0600); e != nil {
		t.Fatal(e)
	}
	files := []item{{local: name, File: File{Path: "/a", Digest: Hash(data), Size: int64(len(data))}}}
	large := packBuffer{left: 4096}
	p, err := pack(t.Context(), "/", files, &large)
	dataOut, readErr := io.ReadAll(large.reader())
	if err != nil || readErr != nil || len(dataOut) == 0 || Hash(dataOut) != p.Digest {
		t.Fatal("encoded content", err)
	}
	exact := packBuffer{left: p.Size}
	small := packBuffer{left: p.Size - 1}
	for _, buf := range []*packBuffer{&exact, &small} {
		q, e := pack(t.Context(), "/", files, buf)
		if e != nil || q.Digest != p.Digest {
			t.Fatal("cache changed transfer", e)
		}
	}
	exactOut, err := io.ReadAll(exact.reader())
	if err != nil || !bytes.Equal(exactOut, dataOut) || small.chunks != nil {
		t.Fatal("incorrect byte budget")
	}
	if err = os.WriteFile(name, append(data, 'x'), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = pack(t.Context(), "/", files, io.Discard); err == nil {
		t.Fatal("file grew during planning")
	}
}

func TestPackOrderAndLimits(t *testing.T) {
	dir := t.TempDir()
	small := bytes.Repeat([]byte("func example() {}\n"), 300)
	large := bytes.Repeat([]byte("a"), SmallFile)
	for name, data := range map[string][]byte{"small": small, "large": large, "empty": nil} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Fill the first window by count, then force a byte split and a short tail.
	group := make([]item, 1024+113)
	for i := range group {
		name, data := "small", small
		switch {
		case i >= 1024+40 && i < 1024+53:
			name, data = "large", large
		case i%7 == 0:
			name, data = "empty", nil
		}
		group[i] = item{
			local: filepath.Join(dir, name),
			File:  File{Path: fmt.Sprintf("/src/f%04d", i), Size: int64(len(data)), Executable: i%2 == 0},
		}
	}
	group[1].Path = "/src/中文.txt"
	if n, _ := window(group, true); n != 1024 {
		t.Fatal("large window entry limit", n)
	}
	// After 40 small entries only 11 or 3 of the 1 MiB inputs fit.
	if n, size := window(group[1024:], true); n != 40+11 || size > 12<<20 {
		t.Fatal("large window byte limit", n, size)
	}
	if n, _ := window(group[:512], false); n != 256 {
		t.Fatal("small window entry limit", n)
	}
	if n, size := window(group[1024:], false); n != 40+3 || size > 4<<20 {
		t.Fatal("small window byte limit", n, size)
	}
	var out, replay bytes.Buffer
	first, err := encodePack(t.Context(), "/src", group, &out, true)
	if err != nil {
		t.Fatal(err)
	}
	again, err := pack(t.Context(), "/src", group, &replay)
	if err != nil || !bytes.Equal(out.Bytes(), replay.Bytes()) || first.Digest != again.Digest || Hash(out.Bytes()) != first.Digest {
		t.Fatal("pack drift", err)
	}
	z, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
	if err != nil || len(z.File) != len(group) {
		t.Fatal("pack entries", err)
	}
	for i, f := range z.File {
		if f.NonUTF8 {
			t.Fatalf("missing UTF-8 flag for %q", f.Name)
		}
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil || Hash(data) != group[i].Digest || "/src/"+f.Name != group[i].Path || (f.Mode()&0111 != 0) != group[i].Executable {
			t.Fatal(i, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := pack(ctx, "/src", group, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	group[30].Digest = Hash(nil)
	if _, err := pack(t.Context(), "/src", group, io.Discard); err == nil {
		t.Fatal("changed input accepted")
	}
}

func TestPipelineAndSegmentedCache(t *testing.T) {
	name := filepath.Join(t.TempDir(), "input")
	data := bytes.Repeat([]byte("small"), 20)
	if e := os.WriteFile(name, data, 0600); e != nil {
		t.Fatal(e)
	}
	files := make([]item, 2049)
	for i := range files {
		files[i] = item{File: File{Path: fmt.Sprintf("/%d", i), Size: int64(len(data))}, local: name}
	}
	buf := packBuffer{left: 1 << 20}
	first, e := encodePack(t.Context(), "/", files, &buf, true)
	if e != nil {
		t.Fatal(e)
	}
	replay, e := pack(t.Context(), "/", files, io.Discard)
	raw, readErr := io.ReadAll(buf.reader())
	if e != nil || readErr != nil || len(buf.chunks) < 3 || Hash(raw) != first.Digest || replay.Digest != first.Digest {
		t.Fatal("replay drift", e, readErr)
	}
	for _, b := range buf.chunks {
		buf.left += int64(cap(b))
	}
	if buf.left != 1<<20 {
		t.Fatal("unaccounted capacity")
	}
	files[0].Digest = Hash(nil)
	if _, e = encodePack(t.Context(), "/", files, io.Discard, true); e == nil {
		t.Fatal("accepted changed source")
	}
}

func TestMixedTransferCompletesInflightParts(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "src")
	if err := os.WriteFile(name, []byte("blob"), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	started := make(chan struct{})
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			close(started)
		}
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Error("serial transfers")
			return
		}
		data, e := io.ReadAll(r.Body)
		if e != nil {
			t.Error(e)
		}
		switch string(data) {
		case "blob":
			w.WriteHeader(400)
		case "zip":
			time.Sleep(30 * time.Millisecond)
			w.WriteHeader(200)
		default:
			t.Error("unexpected part")
		}
	}))
	defer h.Close()
	c, e := New(h.URL, Token(), "/")
	if e != nil {
		t.Fatal(e)
	}
	ticket := Ticket{ID: Token(), Targets: []Target{{}, {}, {Copied: true}, {}}}
	u := Upload{Parts: []Part{{File: &File{Path: "/a"}, Size: 4}, {Size: 3}, {Size: 3}, {Size: 3}}}
	cache := []packBuffer{{left: 3}, {}, {}}
	cache[0].Write([]byte("zip"))
	j := &progress{Tags: map[int]string{}, Done: map[int]bool{3: true}}
	n, e := c.sendFiles(t.Context(), ticket, u, map[string]*item{"/a": {local: name}}, j, 2, make([][]item, 3), cache)
	if e == nil || n != 3 || calls.Load() != 2 || !j.done(1) || j.done(0) {
		t.Fatal(e, n, calls.Load(), j.Done)
	}
}

func TestSingleCachedPackSentOnce(t *testing.T) {
	var calls atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "zip" {
			t.Error("incorrect upload", err)
		}
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer h.Close()
	c, err := New(h.URL, Token(), "/")
	if err != nil {
		t.Fatal(err)
	}
	ticket := Ticket{ID: Token(), Targets: []Target{{}}}
	u := Upload{Parts: []Part{{Size: 3}}}
	cache := []packBuffer{{left: 3}}
	cache[0].Write([]byte("zip"))
	j := &progress{Done: map[int]bool{}}
	send := func() (int64, error) {
		return c.sendFiles(t.Context(), ticket, u, nil, j, 4, make([][]item, 1), cache)
	}
	if n, e := send(); e == nil || n != 0 || j.done(0) || calls.Load() != 1 {
		t.Fatal("failed PUT", n, e, calls.Load())
	}
	if n, e := send(); e != nil || n != 3 || !j.done(0) {
		t.Fatal("second attempt", n, e)
	}
	if n, e := send(); e != nil || n != 0 || calls.Load() != 2 {
		t.Fatal("duplicate PUT", n, e, calls.Load())
	}
}

func TestRebuiltPackMatchesTicket(t *testing.T) {
	file := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(file, []byte("bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	group := []item{{File: File{Path: "/x", Size: 5, Digest: Hash([]byte("bytes"))}, local: file}}
	part, e := pack(t.Context(), "/", group, io.Discard)
	if e != nil {
		t.Fatal(e)
	}
	var requests atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		b, err := io.ReadAll(r.Body)
		if err != nil || Hash(b) != part.Digest {
			t.Error("changed archive", err)
		}
	}))
	defer h.Close()
	c, e := New(h.URL, Token(), "/")
	if e != nil {
		t.Fatal(e)
	}
	send := func(p Part) (int64, error) {
		ticket := Ticket{ID: Token(), Targets: []Target{{}}}
		u := Upload{Operation: Operation{Path: "/"}, Parts: []Part{p}}
		return c.sendFiles(t.Context(), ticket, u, nil, &progress{Done: map[int]bool{}}, 1, [][]item{group}, []packBuffer{{}})
	}
	if n, err := send(part); err != nil || n != part.Size {
		t.Fatal(n, err)
	}
	changed := part
	changed.Digest = Hash(nil)
	if n, err := send(changed); err == nil || n != 0 || requests.Load() != 1 {
		t.Fatal(n, err, requests.Load())
	}
}

func TestCachedMatchRequiresExactMembership(t *testing.T) {
	o := Options{previousRevision: Token(), previous: map[string]stamp{"/file": {Digest: "digest"}}}
	check := func(want bool, files ...File) {
		t.Helper()
		local := map[string]*item{"/": {File: File{Path: "/", Directory: true}}, "/d": {File: File{Path: "/d", Directory: true}}, "/file": {File: File{Path: "/file", Digest: "digest"}}}
		if cachedMatch(o, local, "/", Listing{Revision: o.previousRevision, Files: files}) != want {
			t.Fatal(files)
		}
	}
	d := File{Path: "/d", Directory: true}
	f := File{Path: "/file", Digest: "digest", Verification: "crc32"}
	check(true, d, f)
	check(false, f, f)
	check(false, d)
	check(false, d, File{Path: "/file", Digest: "digest", Executable: true})
	o.NoClobber = true
	check(false, d, f)
}

func TestFirstScanThresholdCountsOnlyRegularFiles(t *testing.T) {
	dir := t.TempDir()
	for i := range smallPackEntries {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), []byte("ok"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 5 {
		if err := os.Mkdir(filepath.Join(dir, fmt.Sprintf("sub%d", i)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	opts := Options{pipeline: true}
	items, _, e := inspect(t.Context(), dir, "/", opts)
	if e != nil || items["/0"].Digest != Hash([]byte("ok")) {
		t.Fatal("small tree skipped initial digest", e)
	}
	if e = os.WriteFile(filepath.Join(dir, "extra"), []byte("ok"), 0600); e != nil {
		t.Fatal(e)
	}
	items, _, e = inspect(t.Context(), dir, "/", opts)
	if e != nil || items["/extra"].Digest != "" {
		t.Fatal("large tree should hash in windows", e)
	}
}

func TestDiskIndexCodecAndCorruption(t *testing.T) {
	crc := uint32(0x12345678)
	orig := diskIndex{
		VerifiedSources: true,
		Local: map[string]stamp{
			"/a.txt": {
				PartSize: PackLimit,
				Size:     42,
				Modified: 1700000000123456789,
				Identity: [5]uint64{10, 20, 30, 40, 50},
				Digest:   Hash([]byte("a")),
			},
			"/big.bin": {
				PartSize: 5 << 20,
				Checksum: &crc,
				Size:     12 << 20,
				Modified: 1700000001987654321,
				Identity: [5]uint64{1, 2, 3, 4, 5},
				Digest:   Hash([]byte("big")),
				Parts:    []string{Hash([]byte("p0")), Hash([]byte("p1")), Hash([]byte("p2"))},
			},
			"/link": {
				PartSize: PackLimit,
				Digest:   Hash([]byte("target")),
				Symlink:  "a.txt",
			},
		},
		Remote: Listing{
			Revision: Token(),
			Next:     "/link",
			Files: []File{
				{Path: "/a.txt", Size: 42, Digest: Hash([]byte("a")), Executable: true},
				{Path: "/dir", Directory: true},
				{Path: "/big.bin", Size: 12 << 20, Digest: Hash([]byte("big")), Verification: "crc32"},
				{Path: "/link", Symlink: "a.txt", Digest: Hash([]byte("target"))},
			},
		},
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "idx")
	if err := saveLocal(path, &orig); err != nil {
		t.Fatal(err)
	}
	var got diskIndex
	if !readLocal(path, &got) {
		t.Fatal("failed to read saved diskIndex")
	}
	if !got.VerifiedSources || len(got.Local) != len(orig.Local) || got.Remote.Revision != orig.Remote.Revision || got.Remote.Next != orig.Remote.Next || len(got.Remote.Files) != len(orig.Remote.Files) {
		t.Fatalf("round-trip header mismatch: %+v", got)
	}
	big := got.Local["/big.bin"]
	if big.Checksum == nil || *big.Checksum != crc || !slices.Equal(big.Parts, orig.Local["/big.bin"].Parts) || big.Identity != orig.Local["/big.bin"].Identity {
		t.Fatalf("round-trip stamp mismatch: %+v", big)
	}
	if got.Local["/link"].Symlink != "a.txt" || !got.Remote.Files[0].Executable || !got.Remote.Files[1].Directory || got.Remote.Files[2].Verification != "crc32" || got.Remote.Files[3].Symlink != "a.txt" {
		t.Fatalf("round-trip file flags mismatch: %+v", got.Remote.Files)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Truncation
	trunc := filepath.Join(dir, "trunc")
	_ = os.WriteFile(trunc, raw[:len(raw)-5], 0600)
	if readLocal(trunc, &got) {
		t.Fatal("accepted truncated index")
	}
	// Bit flip
	flip := append([]byte(nil), raw...)
	flip[len(flip)-1] ^= 0xff
	flipPath := filepath.Join(dir, "flip")
	_ = os.WriteFile(flipPath, flip, 0600)
	if readLocal(flipPath, &got) {
		t.Fatal("accepted bit-flipped index")
	}
	// Bad magic
	badPayload := []byte("BADMG\x00\x00\x00")
	badPath := filepath.Join(dir, "badmagic")
	if err := writeAtomicWithDigest(badPath, badPayload); err != nil {
		t.Fatal(err)
	}
	if readLocal(badPath, &got) {
		t.Fatal("accepted bad magic index")
	}
}

func BenchmarkDiskIndexRoundTrip(b *testing.B) {
	rev := Token()
	idx := diskIndex{
		VerifiedSources: true,
		Local:           make(map[string]stamp, 10000),
		Remote:          Listing{Revision: rev, Files: make([]File, 0, 10000)},
	}
	for i := range 10000 {
		p := fmt.Sprintf("/pkg/sub/file_%05d.go", i)
		d := Hash(fmt.Appendf(nil, "d-%d", i))
		idx.Local[p] = stamp{
			PartSize: PackLimit,
			Size:     int64(1024 + i),
			Modified: 1700000000000000000 + int64(i),
			Identity: [5]uint64{16777240, uint64(1000 + i), 0, uint64(i), 0},
			Digest:   d,
		}
		idx.Remote.Files = append(idx.Remote.Files, File{Path: p, Size: int64(1024 + i), Digest: d})
	}
	path := filepath.Join(b.TempDir(), "bench.idx")
	b.ReportAllocs()
	for b.Loop() {
		if err := saveLocal(path, &idx); err != nil {
			b.Fatal(err)
		}
		var out diskIndex
		if !readLocal(path, &out) || len(out.Local) != 10000 {
			b.Fatal("readLocal failed")
		}
	}
}

func TestMultipartScanLength(t *testing.T) {
	name := filepath.Join(t.TempDir(), "data")
	data := append(bytes.Repeat([]byte("a"), 5<<20), 'b')
	if err := os.WriteFile(name, data, 0600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	for _, delta := range []int64{0, -1, 1} {
		if err := os.Truncate(name, st.Size()+delta); err != nil {
			t.Fatal(err)
		}
		v := item{local: name}
		err = v.inspectRegular(t.Context(), st, &Options{PartMiB: 5}, stamp{}, new(atomic.Int64))
		if delta != 0 {
			if err == nil {
				t.Fatal("missed size change", delta)
			}
		} else if err != nil || v.Digest != Hash(data) || !slices.Equal(v.partHashes, []string{Hash(data[:5<<20]), Hash(data[5<<20:])}) {
			t.Fatal("incorrect multipart digest", err)
		}
	}
}

func TestLargeTextPackEncoding(t *testing.T) {
	name := filepath.Join(t.TempDir(), "source")
	var input bytes.Buffer
	for i := range 4096 {
		fmt.Fprintf(&input, "<li id='%d'>示例 %d</li>\n", i, i%23)
	}
	data := input.Bytes()
	if err := os.WriteFile(name, data, 0600); err != nil {
		t.Fatal(err)
	}
	files := []item{{local: name, File: File{Path: "/src/file", Size: int64(len(data))}}}
	var first, second bytes.Buffer
	part, err := encodePack(t.Context(), "/src", files, &first, true)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := pack(t.Context(), "/src", files, &second)
	if err != nil || replay.Digest != part.Digest || !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("pack retry changed the encoded bytes", err)
	}
	z, err := zip.NewReader(bytes.NewReader(first.Bytes()), int64(first.Len()))
	if err != nil || len(z.File) != 1 {
		t.Fatal("invalid ZIP", err)
	}
	dense := packedEntry{data: make([]byte, len(data)+1)}
	if err := new(zipEncoder).encode("/src", &files[0], &dense, 6); err != nil {
		t.Fatal(err)
	}
	if z.File[0].CompressedSize64 != dense.header.CompressedSize64 {
		t.Fatal("large text did not use the dense encoder")
	}
}
