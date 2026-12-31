package tree

import "github.com/klauspost/compress/zstd"

// DecodeAll accepts multiple frames, including empty or skippable frames
// after the data. A recipe block must span exactly one complete frame.
func singleZstdFrame(src []byte, size int) bool {
	n := zstdFrameSize(src, size)
	return n > 0 && n == len(src)
}

func zstdFrameSize(src []byte, size int) int {
	var h zstd.Header
	body, err := h.DecodeAndStrip(src)
	if err != nil || !h.SingleSegment || h.DictionaryID != 0 || h.FrameContentSize != uint64(size) {
		return 0
	}
	if h.HasCheckSum {
		if len(body) < 4 {
			return 0
		}
		body = body[:len(body)-4]
	}
	// RFC 8878 section 3.1.1.2. A block header stores the last flag,
	// two type bits, then the size. Run-length blocks store one byte.
	for len(body) >= 3 {
		flags := body[0]
		n := int(flags)>>3 | int(body[1])<<5 | int(body[2])<<13
		if flags&6 == 2 {
			n = 1
		}
		if n > len(body)-3 {
			return 0
		}
		body = body[3+n:]
		if flags&1 != 0 {
			return len(src) - len(body)
		}
	}
	return 0
}

func (d *blockDecoder) decodeZstd(src []byte) error {
	if !singleZstdFrame(src, len(d.raw)) {
		return Bad
	}
	if d.zstd == nil {
		// The outer ring already limits parallelism. Reuse one decoder
		// per slot and limit each output to the size in the recipe.
		dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxMemory(maxChunk), zstd.WithDecoderMaxWindow(maxChunk),
			zstd.WithDecodeAllCapLimit(true))
		if err != nil {
			return err
		}
		d.zstd = dec
	}
	out, err := d.zstd.DecodeAll(src, d.raw[:0:len(d.raw)])
	if err != nil || len(out) != len(d.raw) {
		return Bad
	}
	copy(d.raw, out)
	return nil
}
