package tree

import (
	"bytes"
	"context"
	"errors"
	"hash/crc32"
	"io"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

type checksumDB struct {
	*mockMultipart
	available bool
	reads     int
}

func (d *checksumDB) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if strings.HasSuffix(key, ".blob") {
		d.reads++
	}
	return d.Disk.Get(ctx, key, off, n)
}
func (d *checksumDB) StartCRC32(ctx context.Context, key string) (string, error) {
	return d.Start(ctx, key)
}
func (d *checksumDB) CompleteCRC32(ctx context.Context, key, id string, parts []store.UploadPart, _ int64, sum uint32) (bool, error) {
	return false, d.Complete(ctx, key, id, parts)
}
func (d *checksumDB) CheckCRC32(ctx context.Context, key string, n int64, sum uint32) (bool, error) {
	if !d.available {
		return false, nil
	}
	if int64(len(d.data)) != n || sum != crc32.ChecksumIEEE(d.data) {
		return false, Bad
	}
	return true, nil
}

func TestChecksumPolicy(t *testing.T) {
	ctx := t.Context()
	data := make([]byte, (5<<20)+1)
	for _, tc := range []string{"lost-response", "mismatch", "size", "metadata-absent", "no-receipt", "strict-node", "wrong-index", "unrequested", "spoofed"} {
		t.Run(tc, func(t *testing.T) {
			db := &checksumDB{mockMultipart: &mockMultipart{Disk: store.Disk(t.TempDir()), data: data}, available: tc != "metadata-absent"}
			tr := &Tree{DB: db, Root: "root", TrustClientSHA256: tc != "unrequested"}
			u := uploadParts(data)
			if tc == "spoofed" {
				u.Parts[0].File.Verification = "crc32"
			}
			ticket, e := tr.Begin(ctx, u)
			if tc == "spoofed" {
				if !errors.Is(e, Bad) {
					t.Fatal(e)
				}
				return
			}
			ok(t, e)
			next := *tr
			if tc == "strict-node" {
				next.TrustClientSHA256 = false
			}
			resumed, e := next.Resume(ctx, ticket.ID, u)
			ok(t, e)
			if resumed.ProviderCRC32 != next.TrustClientSHA256 {
				t.Fatal("unexpected resume policy")
			}
			sum := crc32.ChecksumIEEE(data)
			if tc == "mismatch" {
				sum++
			}
			if tc == "size" {
				db.data = data[:len(data)-1]
			}
			receipt := packfs.Completion{CRC32: map[int]uint32{0: sum}}
			if tc == "wrong-index" {
				receipt.CRC32 = map[int]uint32{1: sum}
			}
			if tc == "no-receipt" {
				receipt.CRC32 = nil
			}
			_, e = next.FinishWith(ctx, ticket.ID, receipt)
			if tc == "unrequested" || tc == "wrong-index" {
				if !errors.Is(e, Bad) || db.completed != 0 {
					t.Fatal(e)
				}
				return
			}
			if !errors.Is(e, io.ErrUnexpectedEOF) {
				t.Fatal("expected lost response", e)
			}
			rev, e := next.FinishWith(ctx, ticket.ID, receipt)
			if tc == "mismatch" || tc == "size" {
				if !errors.Is(e, Bad) {
					t.Fatal("published with wrong metadata", e)
				}
				x, e := tr.Open(ctx, "")
				ok(t, e)
				if x.ID != "0" {
					t.Fatal(x.ID)
				}
				return
			}
			ok(t, e)
			x, e := next.Open(ctx, rev.ID)
			ok(t, e)
			v, e := x.Lookup("/large")
			ok(t, e)
			if v.CRC != sum {
				t.Fatal("wrong ZIP checksum")
			}
			if tc == "lost-response" {
				if db.reads != 0 || v.Verification != "crc32" {
					t.Fatal("payload downloaded", db.reads)
				}
			} else if db.reads != 1 || v.Verification != "" {
				t.Fatal("failed to verify via GET", db.reads)
			}
		})
	}
}

func TestStrictPrefix(t *testing.T) {
	data := make([]byte, packfs.PackLimit+17)
	data[0] = 1
	f := &packfs.File{Size: int64(len(data)), Digest: packfs.Hash(data)}
	parts := []packfs.Part{{Size: packfs.PackLimit, File: f, Digest: packfs.Hash(data[:packfs.PackLimit])}, {Size: 17, File: f, Digest: packfs.Hash(data[packfs.PackLimit:])}}
	v := newVerifier(nil, parts)
	_, e := v.verifyBlob(t.Context(), nil, "", 0, parts, bytes.NewReader(data), io.Discard)
	ok(t, e)
	if v.checkpoint == nil {
		t.Fatal("missing prefix")
	}
	tail := data[packfs.PackLimit:]
	tail[0]++
	parts[1].Digest = packfs.Hash(tail)
	f.Digest = packfs.Hash(data)
	next := newVerifier(v.checkpoint, parts)
	if next.skip != 1 || next.offset != packfs.PackLimit {
		t.Fatal("did not restore state")
	}
	sum, e := next.verifyBlob(t.Context(), nil, "", 0, parts, bytes.NewReader(tail), io.Discard)
	ok(t, e)
	if sum != crc32.ChecksumIEEE(data) {
		t.Fatal("bad CRC")
	}
	f.Digest = packfs.Hash(nil)
	_, e = newVerifier(v.checkpoint, parts).verifyBlob(t.Context(), nil, "", 0, parts, bytes.NewReader(tail), io.Discard)
	if !errors.Is(e, Bad) {
		t.Fatal("wrong whole digest accepted")
	}
	v.checkpoint.CRC = nil
	if bad := newVerifier(v.checkpoint, parts); bad.skip != 0 || bad.offset != 0 {
		t.Fatal("partial state accepted")
	}
}

func TestPrefixBoundaries(t *testing.T) {
	const stride = 7 << 20
	parts := []packfs.Part{{Size: stride}, {Size: stride}, {Size: 1}}
	if prefixBytes(parts, 2) != 2*stride {
		t.Fatal("wrong offset for two copied parts")
	}
	for _, count := range []int{-1, 0, 3, 4} {
		if prefixBytes(parts, count) != 0 {
			t.Fatal("accepted invalid prefix count", count)
		}
	}
	parts[1].Size = 6 << 20
	if prefixBytes(parts, 2) != 0 {
		t.Fatal("accepted irregular part sizes")
	}
	for _, n := range []int64{4 << 20, stride + 1, packfs.PackLimit + 64} {
		parts[0].Size = n
		if prefixBytes(parts, 1) != 0 {
			t.Fatal("accepted unsafe stride", n)
		}
	}
}

// Use the cloud fixture's layout without HTTP to isolate hashing and copying.
func BenchmarkMultipartVerify(b *testing.B) {
	data := make([]byte, 8<<20)
	parts := uploadParts(data).Parts
	base := newVerifier(nil, parts)
	if _, err := base.verifyBlob(b.Context(), nil, "", 0, parts, bytes.NewReader(data), io.Discard); err != nil || base.checkpoint == nil {
		b.Fatalf("checkpoint unavailable: %v", err)
	}
	for _, tc := range []struct {
		name   string
		state  *prefixState
		offset int
	}{
		{"full", nil, 0},
		{"tail", base.checkpoint, 5 << 20},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(data) - tc.offset))
			b.ReportAllocs()
			for b.Loop() {
				v := newVerifier(tc.state, parts)
				if _, err := v.verifyBlob(b.Context(), nil, "", 0, parts, bytes.NewReader(data[tc.offset:]), io.Discard); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

type prefixCopy struct {
	*mockMultipart
	offset int64
}

func (m *prefixCopy) CopyPart(_ context.Context, _, _ string, part int, src store.Part) (string, error) {
	if part != 1 || src.Off != 0 || src.Size != 5<<20 {
		return "", Bad
	}
	return "copied-prefix", nil
}

func (m *prefixCopy) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if strings.HasSuffix(key, ".blob") {
		m.offset = off
	}
	return m.Disk.Get(ctx, key, off, n)
}

func TestStrictPrefixFiveMiB(t *testing.T) {
	ctx := t.Context()
	db := &prefixCopy{mockMultipart: &mockMultipart{Disk: store.Disk(t.TempDir()), completed: 1}}
	tr := &Tree{DB: db, Root: "root"}
	base := "0"
	data := make([]byte, 8<<20)
	// Two tail edits must preserve the checkpoint. An edit to both parts
	// must restart verification at byte zero.
	for i, want := range []int64{0, 5 << 20, 5 << 20, 0} {
		data[len(data)-1]++
		if i == 3 {
			data[0]++
		}
		u := uploadParts(data)
		u.Base, u.Reuse = base, i > 0
		ticket, err := tr.Begin(ctx, u)
		ok(t, err)
		if ticket.Targets[0].Copied != (want > 0) {
			t.Fatal("unexpected prefix copy", i)
		}
		if i == 1 {
			resumed, err := tr.Resume(ctx, ticket.ID, u)
			ok(t, err)
			if !resumed.Targets[0].Copied || resumed.Targets[0].URL != "" {
				t.Fatal("resume exposed a copied part")
			}
			_, err = tr.FinishWith(ctx, ticket.ID, packfs.Completion{ETags: map[int]string{0: "forged"}})
			if !errors.Is(err, Bad) {
				t.Fatal("accepted replacement of a copied part", err)
			}
		}
		ok(t, store.Save(ctx, db.Disk, tr.Key(blobKey(ticket.ID, 0)), data, ""))
		db.offset = -1
		rev, err := tr.Finish(ctx, ticket.ID)
		ok(t, err)
		if db.offset != want {
			t.Fatalf("edit %d: GET offset %d, want %d", i, db.offset, want)
		}
		x, err := tr.Open(ctx, rev.ID)
		ok(t, err)
		entry, err := x.Lookup("/large")
		ok(t, err)
		if entry.CRC != crc32.ChecksumIEEE(data) || entry.Data[0].PartSize != 5<<20 || entry.Data[0].Prefix == nil {
			t.Fatal("wrong metadata", i)
		}
		base = rev.ID
	}
}
