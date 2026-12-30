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
func (d *checksumDB) CompleteCRC32(ctx context.Context, key, id string, parts []store.UploadPart, _ int64, sum uint32) error {
	return d.Complete(ctx, key, id, parts)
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
	if next.skip != 1 {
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
	if newVerifier(v.checkpoint, parts).skip != 0 {
		t.Fatal("partial state accepted")
	}
}
