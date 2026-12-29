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
	source  os.FileInfo // set only for plans retained since inspection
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
		// Hash whole runs directly from the reader buffer. Only partial
		// sectors or normalized headers need the writable 512-byte copy.
		if s.used == 0 && len(data) >= 512 {
			i := 0
			for i+512 <= len(data) && (len(s.headers)+24 > maxChunkHeaders || string(data[i+257:i+262]) != "ustar") {
				i += 512
			}
			if i != 0 {
				if err := s.feed(data[:i]); err != nil {
					return n - len(data), err
				}
				data = data[i:]
				s.number += uint32(i / 512)
				continue
			}
		}
		k := copy(s.sector[s.used:], data)
		data = data[k:]
		w := s.used + k
		s.used = w
		if w != 512 {
			continue
		}
		if len(s.headers)+24 <= maxChunkHeaders && string(s.sector[257:262]) == "ustar" {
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
	return scanChunkPlan(ctx, f)
}

func scanChunkPlan(ctx context.Context, r io.Reader) (chunkedPlan, error) {
	var out chunkedPlan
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
	if _, err := io.CopyBuffer(scanner, struct{ io.Reader }{r}, buf[:]); err != nil {
		return chunkedPlan{}, err
	}
	var err error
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
// packs that exceed the remaining upload budget to temporary files.
func buildChunkFile(ctx context.Context, local string, file File, plan chunkedPlan, known map[string]bool, partBase int, tempDir string, budget int64) (ChunkFile, []chunkPack, error) {
	if len(plan.chunks) == 0 || plan.size != file.Size || plan.digest != file.Digest {
		return ChunkFile{}, nil, Invalid
	}
	f, err := os.Open(local)
	if err != nil {
		return ChunkFile{}, nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() != file.Size {
		return ChunkFile{}, nil, errors.New("source changed during chunking")
	}
	// Known chunks are not read again. Do not reuse a plan across a file change.
	if old := plan.source; old != nil && (!old.ModTime().Equal(st.ModTime()) || st.Mode() != old.Mode() || identity(st) != identity(old)) {
		return ChunkFile{}, nil, errors.New("source changed during chunking")
	}

	var packs []chunkPack
	cleanupAll := func() {
		for i := range packs {
			packs[i].cleanup()
		}
	}

	var packed bytes.Buffer

	flush := func() error {
		if packed.Len() == 0 {
			return nil
		}
		rawBytes := packed.Bytes()
		p := Part{Kind: "chunkpack", Size: int64(len(rawBytes)), Digest: Hash(rawBytes)}
		if p.Size <= budget {
			cp := make([]byte, len(rawBytes))
			copy(cp, rawBytes)
			budget -= p.Size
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

	// Deduplicate before queueing. Each slot has one reader and encoder.
	// Consume slots in order so the pack layout never depends on timing.
	packedIdx := make(map[string]ChunkBlock)
	var work []plannedChunk
	for _, c := range plan.chunks {
		if _, queued := packedIdx[c.hash]; known[c.hash] || queued {
			continue
		}
		packedIdx[c.hash] = ChunkBlock{}
		work = append(work, c)
	}

	type slot struct {
		ready           sync.WaitGroup
		enc             *zstd.Encoder
		raw, compressed []byte
		err             error
	}
	jobs := make([]slot, min(len(work), 4))
	defer func() {
		for i := range jobs {
			j := &jobs[i]
			j.ready.Wait()
			if j.enc != nil {
				sdkZstdEncoders.Put(j.enc)
			}
		}
	}()
	for i := 0; i < len(work)+len(jobs); i++ {
		if err := ctx.Err(); err != nil {
			cleanupAll()
			return ChunkFile{}, nil, err
		}
		j := &jobs[i%len(jobs)]
		// Drain before reusing a slot. The last pass drains without launching new work.
		if i >= len(jobs) {
			j.ready.Wait()
			if j.err != nil {
				cleanupAll()
				return ChunkFile{}, nil, j.err
			}
			c := work[i-len(jobs)]
			body, codec := j.raw, ""
			if len(j.compressed) > 0 && len(j.compressed) < len(body) {
				body, codec = j.compressed, "zstd"
			}
			if packed.Len()+len(body) > MaxBlockPack {
				if err := flush(); err != nil {
					cleanupAll()
					return ChunkFile{}, nil, err
				}
			}
			packedIdx[c.hash] = ChunkBlock{
				Hash:     c.hash,
				Size:     c.size,
				PackPart: partBase + len(packs),
				Offset:   packed.Len(),
				Length:   len(body),
				Codec:    codec,
			}
			packed.Write(body)
		}
		if i >= len(work) {
			continue
		}
		c := work[i]
		j.ready.Go(func() {
			if cap(j.raw) < c.size {
				j.raw = make([]byte, c.size, min(MaxChunk, max(c.size, cap(j.raw)*2)))
			}
			j.raw = j.raw[:c.size]
			n, err := f.ReadAt(j.raw, c.offset)
			if err != nil && !(err == io.EOF && n == c.size) {
				j.err = err
				return
			}
			if len(plan.headers) > 0 {
				zeroTarHeaders(j.raw, c.offset, plan.headers)
			}
			if Hash(j.raw) != c.hash {
				j.err = errors.New("source changed during chunking")
				return
			}
			if j.enc == nil {
				j.enc, _ = sdkZstdEncoders.Get().(*zstd.Encoder)
			}
			if j.enc != nil {
				j.compressed = j.enc.EncodeAll(j.raw, j.compressed[:0])
			}
		})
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
