package tree

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"testing"
	"testing/iotest"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func TestDiskPartPublication(t *testing.T) {
	db := store.Disk(t.TempDir())
	tr := &Tree{DB: db, Root: "stage"}
	ctx := t.Context()
	data := bytes.Repeat([]byte("abc"), 40000)
	f := &packfs.File{Path: "/a", Size: int64(len(data)), Digest: packfs.Hash(data)}
	u := packfs.Upload{Operation: packfs.Operation{Path: "/", Token: packfs.Token()}, FileCount: 1,
		Parts: []packfs.Part{{Kind: "blob", File: f, Size: f.Size, Digest: f.Digest}}}
	plan, err := tr.Begin(ctx, u)
	ok(t, err)
	key := tr.Key(partKey(plan.ID, 0))
	for _, bad := range []io.Reader{
		bytes.NewReader(data[:len(data)-1]),
		bytes.NewReader(append(bytes.Clone(data), 0)),
		bytes.NewReader(make([]byte, len(data))),
		io.MultiReader(bytes.NewReader(data), iotest.ErrReader(io.ErrUnexpectedEOF)),
	} {
		if err := tr.Put(ctx, plan.ID, 0, bad); !errors.Is(err, Bad) {
			t.Fatal("accepted bad input or wrong error", err)
		}
		if _, _, err := store.Read(ctx, db, key); !errors.Is(err, store.Missing) {
			t.Fatal("published rejected part", err)
		}
	}
	ok(t, tr.Put(ctx, plan.ID, 0, iotest.DataErrReader(bytes.NewReader(data))))
	got, _, err := store.Read(ctx, db, key)
	ok(t, err)
	if !bytes.Equal(got, data) {
		t.Fatal("published part differs")
	}
	if err := tr.Put(ctx, plan.ID, 0, bytes.NewReader(data)); !errors.Is(err, store.Conflict) {
		t.Fatal("replaced immutable part", err)
	}
}

type blockSink func([]byte) (int, error)

func (f blockSink) Write(p []byte) (int, error) { return f(p) }

func TestBlockReader(t *testing.T) {
	ctx := t.Context()
	tr := &Tree{DB: store.Disk(t.TempDir()), Root: "read"}
	x, err := tr.Open(ctx, "")
	ok(t, err)
	data := bytes.Repeat([]byte("abcdefghijklmnop"), 300)
	raw := bytes.Clone(data)
	clear(raw[136:156])
	r := recipe{FormatVersion: metadataVersion, Headers: append(binary.LittleEndian.AppendUint32(nil, 0), data[136:156]...)}
	// Split a header across two chunks. Alternate raw and compressed
	// chunks, reuse each slot and switch packs before the last chunk.
	var pack bytes.Buffer
	name := "uploads/" + ID() + "/"
	key := name + ID()
	start := 0
	for i, end := range []int{141, 412, 650, 850, 1080, 1660, 2034, 3147, 4024, len(raw)} {
		if i == 9 {
			ok(t, store.Save(ctx, tr.DB, tr.Key(key), pack.Bytes(), ""))
			key = name + ID()
			pack.Reset()
		}
		body := raw[start:end]
		b := block{Key: key, Offset: pack.Len(), Size: len(body), Hash: packfs.Hash(body)}
		if i%2 == 0 {
			pack.Write(body)
		} else {
			w, err := flate.NewWriter(&pack, flate.DefaultCompression)
			ok(t, err)
			_, err = w.Write(body)
			ok(t, err)
			ok(t, w.Close())
		}
		b.Length = pack.Len() - b.Offset
		r.Blocks = append(r.Blocks, b)
		start = end
	}
	ok(t, store.Save(ctx, tr.DB, tr.Key(key), pack.Bytes(), ""))
	save := func() Segment {
		k := name + ID() + ".blocks"
		ok(t, store.Save(ctx, tr.DB, tr.Key(k), JSON(r), ""))
		return Segment{Key: k, Length: int64(len(raw))}
	}
	legacy := save()
	var old bytes.Buffer
	ok(t, x.streamBlocks(&old, legacy))
	if !bytes.Equal(old.Bytes(), data) {
		t.Fatal("legacy TAR header mismatch")
	}
	r.FormatVersion = recipeVersion
	if _, e := x.recipe(save().Key); !errors.Is(e, errMetadata) {
		t.Fatal("missing TAR header checksum accepted", e)
	}
	r.HeaderHash = packfs.Hash(r.Headers)
	s := save()
	r.Headers[5] ^= 1
	if _, e := x.recipe(save().Key); !errors.Is(e, errMetadata) {
		t.Fatal("corrupt TAR header accepted", e)
	}
	r.Headers[5] ^= 1
	check := func() {
		var out bytes.Buffer
		ok(t, x.streamBlocks(&out, s))
		if !bytes.Equal(out.Bytes(), data) {
			t.Fatal("decode order or header mismatch")
		}
	}
	check()
	short := blockSink(func(b []byte) (int, error) { return len(b) - 1, nil })
	if err := x.streamBlocks(short, s); !errors.Is(err, io.ErrShortWrite) {
		t.Fatal("short write", err)
	}
	for _, damage := range []string{"checksum", "trailing bytes", "truncated"} {
		original := r.Blocks[1]
		switch damage {
		case "checksum":
			r.Blocks[1].Hash = packfs.Hash(nil)
		case "trailing bytes":
			r.Blocks[1].Length++
		case "truncated":
			r.Blocks[1].Length--
		}
		var out bytes.Buffer
		err := x.streamBlocks(&out, save())
		if err == nil || !bytes.Equal(out.Bytes(), data[:141]) {
			t.Fatal(damage, out.Len(), err)
		}
		r.Blocks[1] = original
	}
	stopped, cancel := context.WithCancel(ctx)
	defer cancel()
	y := *x
	y.ctx = stopped
	abort := blockSink(func(b []byte) (int, error) { cancel(); return len(b), nil })
	if err := y.streamBlocks(abort, s); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled read", err)
	}
	if !extraDecoders.TryAcquire(maxExtraDecoders) {
		t.Fatal("leaked decoder slots")
	}
	defer extraDecoders.Release(maxExtraDecoders)
	check()
}

// PACKFS_PROBE_TAR points to the 0.tar prepared for Codex. Use a fresh
// test process and compare all variants in one run, in rotating order.
func TestTransferProbes(t *testing.T) {
	fixture := os.Getenv("PACKFS_PROBE_TAR")
	if fixture == "" {
		t.Skip("set PACKFS_PROBE_TAR to the Codex fixture")
	}
	ctx := t.Context()
	raw, err := os.ReadFile(fixture)
	ok(t, err)
	const pinned = "5cddb1e3de70909b7a2ec2016c5e140b041c453a792ab98b0ad84eec02cf4dc6"
	if len(raw) != 119664640 || packfs.Hash(raw) != pinned {
		t.Fatal("expected the pinned Codex TAR")
	}
	file := packfs.File{Path: "/source.tar", Size: int64(len(raw)), Digest: pinned}
	parts := [][]byte{raw[:64<<20], raw[64<<20:]}
	req := packfs.Upload{Operation: packfs.Operation{Path: "/", Base: "0", Token: packfs.Token()}, FileCount: 1}
	for _, p := range parts {
		req.Parts = append(req.Parts, packfs.Part{Kind: "blob", Size: int64(len(p)), Digest: packfs.Hash(p), File: &file})
	}
	disk := store.Disk(t.TempDir())
	measure := func(phase, variant string, round int, run func() error) {
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		err := run()
		elapsed := time.Since(start)
		runtime.ReadMemStats(&after)
		ok(t, err)
		t.Logf("PROBE %s %s %d %d %d %d", phase, variant, round, elapsed.Microseconds(), after.TotalAlloc-before.TotalAlloc, after.Mallocs-before.Mallocs)
	}
	tr := &Tree{DB: disk, Root: "probe", Keep: 1, Cache: NewCache(64 << 20)}
	var current string
	for round := range 6 {
		plan, e := tr.Begin(ctx, req)
		ok(t, e)
		current = plan.ID
		measure("put", "stream", round, func() error {
			for i, p := range parts {
				if err := tr.Put(ctx, current, i, bytes.NewReader(p)); err != nil {
					return err
				}
			}
			return nil
		})
		for i, p := range parts {
			k := tr.Key(partKey(current, i))
			actual, _, e := store.Read(ctx, disk, k)
			ok(t, e)
			if !bytes.Equal(actual, p) {
				t.Fatal("stage mismatch")
			}
			if round != 5 {
				ok(t, disk.Delete(ctx, k))
			}
		}
	}
	rev, e := tr.Finish(ctx, current)
	ok(t, e)
	x, e := tr.Open(ctx, rev.ID)
	ok(t, e)
	v, e := x.Lookup(file.Path)
	ok(t, e)
	if len(v.Data) != 1 || !blocked(v.Data[0].Key) {
		t.Fatal("no block recipe")
	}
	decode := func(n int) error {
		sum := sha256.New()
		var err error
		if n == 4 {
			err = x.File(sum, v)
		} else {
			err = x.decodeBlocks(sum, v.Data[0], n)
		}
		if err != nil {
			return err
		}
		if hex.EncodeToString(sum.Sum(nil)) != file.Digest {
			return Bad
		}
		return nil
	}
	ok(t, decode(1))
	for round := range 6 {
		for pos := range 3 {
			n := 1 << ((pos + round) % 3)
			measure("read", fmt.Sprint(n), round, func() error { return decode(n) })
		}
	}
}
