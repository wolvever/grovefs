package tree

import (
	"archive/zip"
	"bytes"
	"slices"

	"github.com/klauspost/compress/flate"
	"github.com/wolvever/packfs/internal/codec"
)

const autoPackLimit = 8 << 10

// compactEdit folds two small, live packs into the current ZIP PUT. Never
// load a page, wait on a download or dirty a second leaf to find donors.
// Return true only when this edit can donate its bytes to a later edit.
func (x *Tx) compactEdit(key string, data []byte, wireBytes int) ([]byte, bool) {
	var leaf *Page
	for _, p := range x.Pages {
		if p.dirty {
			if leaf != nil {
				return data, false
			}
			leaf = p
		}
	}
	if leaf == nil {
		return data, false
	}
	var rows []Entry
	groups := make(map[string][]Entry)
	for _, v := range leaf.rows {
		if len(v.Data) != 1 {
			continue
		}
		s := v.Data[0]
		if s.Key == key {
			rows = append(rows, v)
		} else if s.Offset > 0 && s.PackBytes > 0 && s.PackBytes <= autoPackLimit {
			groups[s.Key] = append(groups[s.Key], v)
		}
	}
	// An inline ZIP must represent the entire logical edit. Repacking
	// only nonempty changed files would omit links or explicit directories.
	inline := x.replay.inline
	if len(rows) == 0 || inline != nil && len(rows) != x.replay.members {
		return data, false
	}
	current := len(rows)
	if len(groups) < 2 && inline == nil {
		return data, true
	}
	// Keep all live members of each donor together. Skip copied aliases
	// instead of turning a shared range into repeated physical copies.
	sources := map[string][]byte{key: data}
	for k, group := range groups {
		raw := x.Cache.residentBytes("edit:" + x.Key(k))
		if raw == nil {
			continue
		}
		seen := make(map[int64]bool)
		for _, v := range group {
			seen[v.Data[0].Offset] = true
		}
		if len(seen) != len(group) {
			continue
		}
		rows = append(rows, group...)
		sources[k] = raw
		if len(sources) == 3 {
			break
		}
	}
	combined := len(sources) == 3
	if !combined {
		// A new writer or a hot path may never have two live donors.
		// Shrink a standalone replay edit only if it will save space.
		if inline == nil || current != 1 || !canDeflate(rows[0].Data[0]) {
			return data, true
		}
		rows = rows[:current]
	}
	slices.SortFunc(rows, comparePath)
	var buf, compressed bytes.Buffer
	z := zip.NewWriter(&buf)
	for i, v := range rows {
		s := v.Data[0]
		raw := sources[s.Key]
		if s.Offset <= 0 || s.Length <= 0 || s.PackBytes != int64(len(raw)) || s.Offset > s.PackBytes-s.Length {
			return data, true
		}
		body := raw[s.Offset : s.Offset+s.Length]
		h := rawHeader("/", v)
		// Match the SDK cutoff. Copy already compressed bytes verbatim.
		if inline != nil && canDeflate(s) {
			compressed.Reset()
			if flate.StatelessDeflate(&compressed, body, true, nil) == nil && compressed.Len() < len(body) {
				body = compressed.Bytes()
				s.Method, s.Length = zip.Deflate, int64(len(body))
				h.Method, h.CompressedSize64 = s.Method, uint64(s.Length)
			} else if !combined {
				return data, true
			}
		}
		out, err := codec.CreateRawZIP(z, &h)
		if err != nil || z.Flush() != nil {
			return data, true
		}
		off := int64(buf.Len())
		if _, err = out.Write(body); err != nil {
			return data, true
		}
		s.Offset = off
		rows[i].Data = []Segment{s}
	}
	if z.Close() != nil || buf.Len() > 4*wireBytes {
		return data, true
	}
	packed := buf.Bytes()
	if inline != nil {
		// Donors can be outside the patch directory. rawHeader uses
		// root-relative names. The original request still owns the receipt.
		// Bind the revision ID only after the final bytes are known.
		packed = x.inlineZIP(packed, "/", inline.Token, inline.Hash)
		// Charge the receipt once. Bound the complete stored object too.
		limit := min(4*autoPackLimit, len(data)+3*wireBytes)
		if !combined {
			limit = len(data) - 1
		}
		if packed == nil || len(packed) > limit {
			x.replay.inline = inline
			return data, true
		}
		key = partKey(x.replay.inline.ID, 0)
	}
	// Old revisions can share the original segment slices. Replace only
	// the physical locations on this transaction's private page.
	for _, v := range rows {
		v.Data[0].Key = key
		v.Data[0].PackBytes = int64(len(packed))
		leaf.rows[v.Path] = v
	}
	return packed, !combined
}

func canDeflate(s Segment) bool {
	return s.Method == zip.Store && s.Length >= 256
}
