package tree

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/wolvever/packfs/internal/store"
	g "github.com/wolvever/packfs/sdk"
)

// On disk, group compressed chunks in immutable packs. Each recipe refers
// directly to byte ranges, so reading a file never replays old revisions.
const (
	minChunk     = 64 << 10
	maxChunk     = 1 << 20
	maxBlockPack = 8 << 20
)

type block struct {
	Key, Hash            string
	Offset, Length, Size int
}
type recipe struct {
	Blocks  []block
	Headers []byte `json:"headers,omitempty"`
}

func (x *Tx) recipe(key string) (recipe, error) {
	data, err := x.cached(key, 0, -1)
	if err != nil {
		return recipe{}, err
	}
	var r recipe
	err = json.Unmarshal(data, &r)
	return r, err
}

// A boundary depends on recent bytes, so an insertion does not shift all
// subsequent chunks. SHA-256 identifies content.
var gear = func() (g [256]uint64) {
	x := uint64(0x61c8864680b583eb)
	for i := range g {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		g[i] = x
	}
	return
}()

type blockWriter struct {
	x *Tx
	recipe
	known              map[string]block
	folder, key        string
	packed, compressed bytes.Buffer
	enc                *flate.Writer
	chunk              []byte
	roll               uint64
	sector             [512]byte
	used               int
	number             uint32
}

func (w *blockWriter) flush() error {
	if w.packed.Len() == 0 {
		return nil
	}
	if err := store.Save(w.x.ctx, w.x.DB, w.x.Key(w.key), w.packed.Bytes(), ""); err != nil {
		return err
	}
	w.packed.Reset()
	w.key = w.folder + ID()
	return nil
}

func (w *blockWriter) save() error {
	if len(w.chunk) == 0 {
		return nil
	}
	sum := g.Hash(w.chunk)
	b, ok := w.known[sum]
	if !ok {
		w.compressed.Reset()
		if w.enc == nil {
			w.enc, _ = flate.NewWriter(&w.compressed, flate.DefaultCompression)
		} else {
			w.enc.Reset(&w.compressed)
		}
		if _, err := w.enc.Write(w.chunk); err != nil {
			return err
		}
		if err := w.enc.Close(); err != nil {
			return err
		}
		body := w.chunk
		if w.compressed.Len() < len(body) {
			body = w.compressed.Bytes()
		}
		if w.packed.Len()+len(body) > maxBlockPack {
			if err := w.flush(); err != nil {
				return err
			}
		}
		b = block{Key: w.key, Hash: sum, Offset: w.packed.Len(), Length: len(body), Size: len(w.chunk)}
		w.packed.Write(body)
		w.known[sum] = b
	}
	w.Blocks = append(w.Blocks, b)
	w.chunk = w.chunk[:0]
	w.roll = 0
	return nil
}

func (w *blockWriter) feed(data []byte) error {
	for len(data) > 0 {
		// The first possible boundary is minChunk. Each left shift
		// removes one bit, so only the last 64 bytes can affect it.
		start := max(0, minChunk-64-len(w.chunk))
		n := min(len(data), maxChunk-len(w.chunk))
		roll := w.roll
		for i := start; i < n; i++ {
			roll = (roll << 1) + gear[data[i]]
			if roll&0x3ffff == 0 && len(w.chunk)+i+1 >= minChunk {
				n = i + 1
				break
			}
		}
		w.roll = roll
		w.chunk = append(w.chunk, data[:n]...)
		data = data[n:]
		if len(w.chunk) == maxChunk || len(w.chunk) >= minChunk && roll&0x3ffff == 0 {
			if err := w.save(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *blockWriter) Write(data []byte) (int, error) {
	n := len(data)
	if err := w.x.ctx.Err(); err != nil {
		return 0, err
	}
	for len(data) > 0 {
		k := copy(w.sector[w.used:], data)
		data = data[k:]
		w.used += k
		if w.used != 512 {
			continue
		}
		// Git rewrites mtime and checksum in each ustar header. Save the
		// original bytes before chunking. Even false matches are reversible.
		if len(w.Headers) < 2<<20 && string(w.sector[257:262]) == "ustar" {
			w.Headers = binary.LittleEndian.AppendUint32(w.Headers, w.number)
			w.Headers = append(w.Headers, w.sector[136:156]...)
			clear(w.sector[136:156])
		}
		if err := w.feed(w.sector[:]); err != nil {
			return n - len(data), err
		}
		w.number++
		w.used = 0
	}
	return n, nil
}

func blocked(key string) bool { return strings.HasSuffix(key, ".blocks") }

func (x *Tx) diskBlob(base *Tx, id string, first int, parts []g.Part, v *Entry) error {
	folder := "uploads/" + id + "/"
	w := blockWriter{x: x, known: make(map[string]block), key: folder + ID(), folder: folder, chunk: make([]byte, 0, maxChunk)}
	// Only reuse extents reachable from the original head.
	// Collection changes the head generation, so a racing commit must retry.
	old, err := base.Lookup(v.Path)
	if err != nil && !errors.Is(err, Missing) {
		return err
	}
	if len(old.Data) == 1 && blocked(old.Data[0].Key) {
		r, e := x.recipe(old.Data[0].Key)
		if e != nil {
			return e
		}
		for _, b := range r.Blocks {
			w.known[b.Hash] = b
		}
	}
	crc, err := newVerifier(nil, parts).verifyBlob(x.ctx, x.Tree, id, first, parts, nil, &w)
	if err != nil {
		return err
	}
	if err = w.feed(w.sector[:w.used]); err != nil {
		return err
	}
	if err = w.save(); err != nil {
		return err
	}
	if err = w.flush(); err != nil {
		return err
	}
	key := folder + ID() + ".blocks"
	if err = store.Save(x.ctx, x.DB, x.Key(key), JSON(w.recipe), ""); err != nil {
		return err
	}
	v.CRC = crc
	v.Data = []Segment{{Key: key, Length: v.Size}}
	return nil
}

func (x *Tx) streamBlocks(dst io.Writer, s Segment) error {
	r, err := x.recipe(s.Key)
	if err != nil {
		return err
	}
	if len(r.Headers)%24 != 0 {
		return Bad
	}
	var pos int64
	var key string
	var pack []byte
	var dec io.ReadCloser
	data := make([]byte, maxChunk)
	for _, b := range r.Blocks {
		if err := x.ctx.Err(); err != nil {
			return err
		}
		if b.Length < 1 || b.Size < b.Length || b.Size > maxChunk || b.Offset < 0 || b.Offset > maxBlockPack-b.Length {
			return Bad
		}
		var e error
		if key != b.Key {
			pack, e = x.cached(b.Key, 0, -1)
			if e != nil {
				return e
			}
			key = b.Key
		}
		if b.Offset+b.Length > len(pack) {
			return io.ErrUnexpectedEOF
		}
		packed := pack[b.Offset : b.Offset+b.Length]
		buf := data[:b.Size]
		if b.Length == b.Size {
			copy(buf, packed)
		} else {
			rd := bytes.NewReader(packed)
			if dec == nil {
				dec = flate.NewReader(rd)
			} else if e = dec.(flate.Resetter).Reset(rd, nil); e != nil {
				return e
			}
			_, e = io.ReadFull(dec, buf)
			closeErr := dec.Close()
			if e != nil {
				return e
			}
			if closeErr != nil {
				return closeErr
			}
		}
		if g.Hash(buf) != b.Hash {
			return errors.New("stored chunk checksum mismatch")
		}
		for len(r.Headers) > 0 {
			start := int64(binary.LittleEndian.Uint32(r.Headers))*512 + 136 - pos
			if start >= int64(len(buf)) {
				break
			}
			if start <= -20 {
				return Bad
			}
			copy(buf[max(0, start):], r.Headers[4+max(0, -start):24])
			if start+20 > int64(len(buf)) {
				break
			}
			r.Headers = r.Headers[24:]
		}
		pos += int64(len(buf))
		if pos > s.Length {
			return Bad
		}
		if _, e = dst.Write(buf); e != nil {
			return e
		}
	}
	if pos != s.Length || len(r.Headers) != 0 {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// Bound the per-file recipe. Larger streams keep the existing raw path.
func useBlocks(size int64) bool { return size >= 8<<20 && size <= 8<<30 }
