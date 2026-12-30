package tree

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"sync"

	"github.com/wolvever/packfs/sdk"
)

// PrepareDelta uses a single retained head for both revisions. Never accept
// object keys or storage offsets from a client. A nil writer means full GET.
func (t *Tree) PrepareDelta(ctx context.Context, q packfs.DeltaRequest) (func(io.Writer) error, error) {
	if !packfs.Valid(q.Path) || !revisionID(q.Revision) ||
		(q.Base == "") == (len(q.Chunks) == 0) || len(q.Chunks) > int(packfs.MaxChunkFile/packfs.MinChunk)+1 {
		return nil, packfs.Invalid
	}
	if q.Base != "" && (!revisionID(q.Base) || !validDigest(q.Digest)) {
		return nil, packfs.Invalid
	}
	x, err := t.Open(ctx, q.Revision)
	if err != nil {
		return nil, err
	}
	return x.prepareDelta(q, nil)
}

func (x *Tx) prepareDelta(q packfs.DeltaRequest, base *Tx) (func(io.Writer) error, error) {
	v, err := x.Lookup(q.Path)
	if err != nil {
		return nil, err
	}
	if !useBlocks(v.Size) || len(v.Data) != 1 || !blocked(v.Data[0].Key) {
		return nil, nil
	}
	// Resolve both revisions against the same head. On a cold reader
	// overlap the independent source lookups with the target recipe GET.
	var prior recipe
	var priorSize int64
	var priorErr error
	var reads sync.WaitGroup
	if q.Base != "" {
		reads.Go(func() { prior, priorSize, priorErr = x.deltaBase(q, base) })
	}
	target, err := x.recipe(v.Data[0].Key)
	reads.Wait()
	if err != nil {
		return nil, err
	}
	if priorErr != nil {
		return nil, priorErr
	}
	if q.Base != "" && len(prior.Blocks) == 0 {
		return nil, nil
	}
	// Early v2 writers could append a final 24-byte record across the
	// limit. Full streaming reads still accept those stored recipes.
	if len(target.Headers) > 2<<20 || len(prior.Headers) > 2<<20 {
		return nil, nil
	}
	var plan packfs.DeltaPlan
	var baseHeaders []byte
	offsets := make(map[string]int64, len(q.Chunks)+len(prior.Blocks))
	for _, c := range q.Chunks {
		if !validDigest(c.Hash) || c.Offset < 0 || c.Offset >= packfs.MaxChunkFile {
			return nil, packfs.Invalid
		}
		offsets[c.Hash] = c.Offset
	}
	if q.Base != "" {
		var pos int64
		for _, b := range prior.Blocks {
			offsets[b.Hash] = pos
			pos += int64(b.Size)
		}
		if pos != priorSize {
			return nil, Bad
		}
		baseHeaders = prior.Headers
	}
	aligned := q.Base != ""
	var literals []block
	var total, wire int64
	for _, b := range target.Blocks {
		start, ok := offsets[b.Hash]
		if !ok {
			start = -1
			literals = append(literals, b)
			wire += int64(b.Size)
		}
		if ok && start != total {
			aligned = false
		}
		total += int64(b.Size)
		if n := len(plan.Spans); n > 0 {
			last := &plan.Spans[n-1]
			if start < 0 && last.From < 0 || start >= 0 && last.From >= 0 && start == last.From+last.Size {
				last.Size += int64(b.Size)
				continue
			}
		}
		plan.Spans = append(plan.Spans, packfs.DeltaSpan{From: start, Size: int64(b.Size)})
	}
	if total != v.Size {
		return nil, Bad
	}
	if wire == total || len(plan.Spans) > int(packfs.MaxChunkFile/packfs.MinChunk)+1 {
		return nil, nil
	}
	plan.Headers = target.Headers
	if aligned {
		baseHeaders, plan.Headers = changedHeaders(baseHeaders, target.Headers, plan.Spans)
	}
	for h := baseHeaders; len(h) > 0; h = h[24:] {
		plan.Clear = append(plan.Clear, binary.LittleEndian.Uint32(h))
	}
	body, err := json.Marshal(plan)
	if err != nil {
		return nil, err
	}
	if len(body) > packfs.MaxDeltaPlan || wire+int64(len(body))+4 >= total {
		return nil, nil
	}
	return func(dst io.Writer) error {
		if err := binary.Write(dst, binary.LittleEndian, uint32(len(body))); err != nil {
			return err
		}
		if _, err := dst.Write(body); err != nil {
			return err
		}
		return x.writeLiterals(dst, literals)
	}, nil
}

func (x *Tx) deltaBase(q packfs.DeltaRequest, base *Tx) (recipe, int64, error) {
	// The combined changes request has already opened the retained base.
	if base == nil {
		var err error
		base, err = x.At(q.Base)
		if errors.Is(err, Missing) {
			return recipe{}, 0, nil
		}
		if err != nil {
			return recipe{}, 0, err
		}
	}
	old, err := base.Lookup(q.Path)
	if errors.Is(err, Missing) {
		return recipe{}, 0, nil
	}
	if err != nil {
		return recipe{}, 0, err
	}
	if old.Digest != q.Digest || len(old.Data) != 1 || !blocked(old.Data[0].Key) {
		return recipe{}, 0, nil
	}
	r, err := base.recipe(old.Data[0].Key)
	return r, old.Size, err
}

// When copied bytes stay at their original offsets, leave matching TAR
// fields in place. Keep patches that overlap the edge of a literal.
func changedHeaders(old, next []byte, spans []packfs.DeltaSpan) ([]byte, []byte) {
	a, b := old[:0], next[:0]
	var pos int64
	for len(old) > 0 && len(next) > 0 {
		i, j := binary.LittleEndian.Uint32(old), binary.LittleEndian.Uint32(next)
		if i == j && bytes.Equal(old[:24], next[:24]) {
			start := int64(i)*512 + 136
			for len(spans) > 0 && pos+spans[0].Size <= start {
				pos += spans[0].Size
				spans = spans[1:]
			}
			if len(spans) > 0 && spans[0].From == pos && start+20 <= pos+spans[0].Size {
				old, next = old[24:], next[24:]
				continue
			}
		}
		if i <= j {
			a = append(a, old[:24]...)
			old = old[24:]
		}
		if j <= i {
			b = append(b, next[:24]...)
			next = next[24:]
		}
	}
	return append(a, old...), append(b, next...)
}

// Coalesce adjacent ranges within a pack. Reading one changed block
// must not require an entire pack GET or a GET per contiguous block.
func (x *Tx) writeLiterals(dst io.Writer, blocks []block) error {
	d := idleDecoders.Get().(*blockDecoder)
	defer d.release()
	for len(blocks) > 0 {
		if err := x.ctx.Err(); err != nil {
			return err
		}
		first := blocks[0]
		end := first.Offset + first.Length
		n := 1
		for n < len(blocks) && blocks[n].Key == first.Key && blocks[n].Offset == end {
			end += blocks[n].Length
			n++
		}
		data, err := x.cached(first.Key, int64(first.Offset), int64(end-first.Offset))
		if err != nil {
			return err
		}
		if len(data) != end-first.Offset {
			return io.ErrUnexpectedEOF
		}
		for _, b := range blocks[:n] {
			if d.err = d.decode(b, data[:b.Length]); d.err != nil {
				return d.err
			}
			if wrote, e := dst.Write(d.raw); e != nil {
				return e
			} else if wrote != b.Size {
				return io.ErrShortWrite
			}
			data = data[b.Length:]
		}
		blocks = blocks[n:]
	}
	return nil
}
