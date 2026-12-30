package tree

import (
	"bytes"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/wolvever/packfs/sdk"
)

func TestZstdBlock(t *testing.T) {
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1),
		zstd.WithWindowSize(maxChunk), zstd.WithSingleSegment(true))
	ok(t, err)
	defer enc.Close()
	var d blockDecoder
	defer func() {
		if d.zstd != nil {
			d.zstd.Close()
		}
	}()
	// Reuse the same decoder for a small final chunk and a full chunk
	// with several zstd blocks.
	for _, raw := range [][]byte{make([]byte, 128), bytes.Repeat([]byte("abcdefgh"), maxChunk/8)} {
		src := enc.EncodeAll(raw, nil)
		b := block{Codec: "zstd", Length: len(src), Size: len(raw), Hash: packfs.Hash(raw)}
		ok(t, d.decode(b, src))
		if !bytes.Equal(d.raw, raw) {
			t.Fatal("wrong decoded bytes")
		}
		// An empty skippable frame leaves the decoded bytes and hash
		// unchanged. The reader must still reject the extra input.
		skip := []byte{0x50, 0x2a, 0x4d, 0x18, 0, 0, 0, 0}
		corrupt := bytes.Clone(src)
		corrupt[len(corrupt)-1] ^= 1
		for name, data := range map[string][]byte{
			"truncated":    src[:len(src)-1],
			"bad checksum": corrupt,
			"second frame": append(bytes.Clone(src), src...),
			"skip before":  append(bytes.Clone(skip), src...),
			"skip after":   append(bytes.Clone(src), skip...),
		} {
			b.Length = len(data)
			if d.decode(b, data) == nil {
				t.Fatal("accepted", name)
			}
		}
		b.Length = len(src)
		b.Size--
		if d.decode(b, src) == nil {
			t.Fatal("accepted output larger than the recipe")
		}
		b.Size++
		b.Hash = packfs.Hash(nil)
		if d.decode(b, src) == nil {
			t.Fatal("accepted a mismatched chunk hash")
		}
	}
}
