package packfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash"
	"hash/crc32"
	"io"
	"os"
	"sync"

	"github.com/klauspost/compress/zstd"
)

// GearTable is the deterministic rolling hash lookup table shared by the SDK
// and server chunkers so client-side negotiation matches server recipes exactly.
var GearTable = func() (g [256]uint64) {
	x := uint64(0x61c8864680b583eb)
	for i := range g {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		g[i] = x
	}
	return
}()

const maxChunkHeaders = 2 << 20

type plannedChunk struct {
	hash   string
	offset int64
	size   int
}

type chunkedPlan struct {
	hashes  []string
	chunks  []plannedChunk
	headers []byte
	digest  string
	crc     uint32
	size    int64
}

type chunkScanner struct {
	ctx        context.Context
	chunk      []byte
	chunkStart int64
	emitted    int64
	roll       uint64
	sector     [512]byte
	used       int
	number     uint32
	headers    []byte
	fileHash   hash.Hash
	fileCRC    hash.Hash32
	totalSize  int64
	onChunk    func(hash string, offset int64, raw []byte) error
}

func newChunkScanner(ctx context.Context, onChunk func(string, int64, []byte) error) *chunkScanner {
	return &chunkScanner{
		ctx:      ctx,
		chunk:    make([]byte, 0, MaxChunk),
		fileHash: sha256.New(),
		fileCRC:  crc32.NewIEEE(),
		onChunk:  onChunk,
	}
}

func (s *chunkScanner) emit() error {
	if len(s.chunk) == 0 {
		return nil
	}
	sum := Hash(s.chunk)
	off := s.chunkStart
	if err := s.onChunk(sum, off, s.chunk); err != nil {
		return err
	}
	s.emitted += int64(len(s.chunk))
	s.chunkStart = s.emitted
	s.chunk = s.chunk[:0]
	s.roll = 0
	return nil
}

func (s *chunkScanner) feed(data []byte) error {
	for len(data) > 0 {
		start := max(0, MinChunk-64-len(s.chunk))
		n := min(len(data), MaxChunk-len(s.chunk))
		roll := s.roll
		for i := start; i < n; i++ {
			roll = (roll << 1) + GearTable[data[i]]
			if roll&ChunkMask == 0 && len(s.chunk)+i+1 >= MinChunk {
				n = i + 1
				break
			}
		}
		s.roll = roll
		s.chunk = append(s.chunk, data[:n]...)
		data = data[n:]
		if len(s.chunk) == MaxChunk || len(s.chunk) >= MinChunk && roll&ChunkMask == 0 {
			if err := s.emit(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *chunkScanner) Write(data []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	n := len(data)
	s.totalSize += int64(n)
	s.fileHash.Write(data)
	s.fileCRC.Write(data)
	for len(data) > 0 {
		k := copy(s.sector[s.used:], data)
		data = data[k:]
		w := s.used + k
		s.used = w
		if w != 512 {
			continue
		}
		if len(s.headers) < maxChunkHeaders && string(s.sector[257:262]) == "ustar" {
			s.headers = binary.LittleEndian.AppendUint32(s.headers, s.number)
			s.headers = append(s.headers, s.sector[136:156]...)
			clear(s.sector[136:156])
		}
		if err := s.feed(s.sector[:]); err != nil {
			return n - len(data), err
		}
		s.number++
		s.used = 0
	}
	return n, nil
}

func (s *chunkScanner) Finish() (digest string, crc uint32, err error) {
	if err = s.feed(s.sector[:s.used]); err != nil {
		return "", 0, err
	}
	if err = s.emit(); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(s.fileHash.Sum(nil)), s.fileCRC.Sum32(), nil
}

// chunkPack holds a sealed chunkpack object (either in memory or backed by a temp file).
type chunkPack struct {
	part Part
	data []byte
	path string
}

func (p *chunkPack) cleanup() {
	if p.path != "" {
		_ = os.Remove(p.path)
		p.path = ""
	}
}

// chunkPlan hashes a local file once into deterministic CDC chunk descriptors,
// recording byte offsets and normalized TAR headers so buildChunkFile reads only missing chunks.
func chunkPlan(ctx context.Context, local string) (chunkedPlan, error) {
	var out chunkedPlan
	f, err := os.Open(local)
	if err != nil {
		return out, err
	}
	defer f.Close()
	seen := make(map[string]struct{})
	scanner := newChunkScanner(ctx, func(sum string, off int64, raw []byte) error {
		if _, ok := seen[sum]; !ok {
			seen[sum] = struct{}{}
			out.hashes = append(out.hashes, sum)
		}
		out.chunks = append(out.chunks, plannedChunk{hash: sum, offset: off, size: len(raw)})
		return nil
	})
	buf := copyBuffers.Get().(*[32 << 10]byte)
	defer copyBuffers.Put(buf)
	if _, err = io.CopyBuffer(scanner, struct{ io.Reader }{f}, buf[:]); err != nil {
		return chunkedPlan{}, err
	}
	out.digest, out.crc, err = scanner.Finish()
	if err != nil {
		return chunkedPlan{}, err
	}
	out.headers = scanner.headers
	out.size = scanner.totalSize
	return out, nil
}

// zeroTarHeaders zeroes saved ustar mtime/checksum ranges overlapping [pos, pos+len(buf)).
func zeroTarHeaders(buf []byte, pos int64, headers []byte) {
	end := pos + int64(len(buf))
	// Binary search the first header whose [sector*512+136, sector*512+156) can overlap pos.
	n := len(headers) / 24
	lo, hi := 0, n
	for lo < hi {
		mid := (lo + hi) / 2
		hEnd := int64(binary.LittleEndian.Uint32(headers[mid*24:]))*512 + 156
		if hEnd <= pos {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	for i := lo; i < n; i++ {
		start := int64(binary.LittleEndian.Uint32(headers[i*24:]))*512 + 136
		if start >= end {
			break
		}
		a := max(int64(0), start-pos)
		b := min(int64(len(buf)), start+20-pos)
		if a < b {
			clear(buf[a:b])
		}
	}
}

var sdkZstdEncoders = sync.Pool{New: func() any {
	enc, _ := zstd.NewWriter(nil,
		zstd.WithEncoderConcurrency(1),
		zstd.WithWindowSize(MaxChunk),
		zstd.WithSingleSegment(true),
		zstd.WithLowerEncoderMem(true),
		zstd.WithEncoderLevel(zstd.SpeedDefault),
	)
	return enc
}}

// buildChunkFile reads and compresses only chunks absent from known, spilling
// chunkpacks above 32 MiB to temporary disk files so memory stays bounded on multi-GiB blobs.
func buildChunkFile(ctx context.Context, local string, file File, plan chunkedPlan, known map[string]bool, partBase int, tempDir string) (ChunkFile, []chunkPack, error) {
	if len(plan.chunks) == 0 || plan.size != file.Size || plan.digest != file.Digest {
		return ChunkFile{}, nil, Invalid
	}
	f, err := os.Open(local)
	if err != nil {
		return ChunkFile{}, nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || st.Size() != file.Size {
		return ChunkFile{}, nil, errors.New("source changed during chunking")
	}

	var packs []chunkPack
	cleanupAll := func() {
		for i := range packs {
			packs[i].cleanup()
		}
	}

	var packed bytes.Buffer
	var memUsed int64
	const memBudget = 32 << 20

	flush := func() error {
		if packed.Len() == 0 {
			return nil
		}
		rawBytes := packed.Bytes()
		p := Part{Kind: "chunkpack", Size: int64(len(rawBytes)), Digest: Hash(rawBytes)}
		if memUsed+int64(len(rawBytes)) <= memBudget {
			cp := bytes.Clone(rawBytes)
			memUsed += int64(len(cp))
			packs = append(packs, chunkPack{part: p, data: cp})
		} else {
			tf, err := os.CreateTemp(tempDir, "packfs-chunkpack-*")
			if err != nil {
				return err
			}
			_, werr := tf.Write(rawBytes)
			cerr := tf.Close()
			if werr != nil || cerr != nil {
				_ = os.Remove(tf.Name())
				if werr != nil {
					return werr
				}
				return cerr
			}
			packs = append(packs, chunkPack{part: p, path: tf.Name()})
		}
		packed.Reset()
		return nil
	}

	// Identify distinct unknown chunks to read and encode in parallel windows of 4.
	type uniqueWork struct {
		firstIdx int
		chunk    plannedChunk
		body     []byte
		codec    string
		err      error
	}
	uniquePos := make(map[string]int)
	var work []uniqueWork
	for i, c := range plan.chunks {
		if known[c.hash] {
			continue
		}
		if _, seen := uniquePos[c.hash]; seen {
			continue
		}
		uniquePos[c.hash] = len(work)
		work = append(work, uniqueWork{firstIdx: i, chunk: c})
	}

	const window = 4
	packedIdx := make(map[string]ChunkBlock, len(work))
	for base := 0; base < len(work); base += window {
		if err := ctx.Err(); err != nil {
			cleanupAll()
			return ChunkFile{}, nil, err
		}
		end := min(len(work), base+window)
		batch := work[base:end]
		var wg sync.WaitGroup
		for i := range batch {
			w := &batch[i]
			wg.Go(func() {
				raw := make([]byte, w.chunk.size)
				n, rerr := f.ReadAt(raw, w.chunk.offset)
				if rerr != nil && !(rerr == io.EOF && n == len(raw)) {
					w.err = rerr
					return
				}
				if len(plan.headers) > 0 {
					zeroTarHeaders(raw, w.chunk.offset, plan.headers)
				}
				if Hash(raw) != w.chunk.hash {
					w.err = errors.New("source changed during chunking")
					return
				}
				enc, _ := sdkZstdEncoders.Get().(*zstd.Encoder)
				if enc == nil {
					w.body = raw
					return
				}
				comp := enc.EncodeAll(raw, make([]byte, 0, len(raw)/2))
				sdkZstdEncoders.Put(enc)
				if len(comp) < len(raw) {
					w.body = comp
					w.codec = "zstd"
				} else {
					w.body = raw
				}
			})
		}
		wg.Wait()
		for i := range batch {
			w := &batch[i]
			if w.err != nil {
				cleanupAll()
				return ChunkFile{}, nil, w.err
			}
			if packed.Len()+len(w.body) > MaxBlockPack {
				if err := flush(); err != nil {
					cleanupAll()
					return ChunkFile{}, nil, err
				}
			}
			cb := ChunkBlock{
				Hash:     w.chunk.hash,
				Size:     w.chunk.size,
				PackPart: partBase + len(packs),
				Offset:   packed.Len(),
				Length:   len(w.body),
				Codec:    w.codec,
			}
			packed.Write(w.body)
			w.body = nil
			packedIdx[w.chunk.hash] = cb
		}
	}
	if err := flush(); err != nil {
		cleanupAll()
		return ChunkFile{}, nil, err
	}

	blocks := make([]ChunkBlock, len(plan.chunks))
	for i, c := range plan.chunks {
		if known[c.hash] {
			blocks[i] = ChunkBlock{Hash: c.hash, Size: c.size, PackPart: -1}
		} else {
			blocks[i] = packedIdx[c.hash]
		}
	}
	cf := ChunkFile{
		File:    file,
		CRC:     plan.crc,
		Headers: plan.headers,
		Blocks:  blocks,
	}
	if len(cf.Headers) > 0 {
		cf.HeaderHash = Hash(cf.Headers)
	}
	return cf, packs, nil
}
