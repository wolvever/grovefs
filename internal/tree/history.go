package tree

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/wolvever/packfs/internal/store"
)

// Prefixes only filter candidate blocks. The full ID or token must match.
type historyBlock struct {
	Key    string `json:"key"`
	IDs    string `json:"ids"`
	Tokens string `json:"tokens"`
	Count  int    `json:"count"`
}

const (
	historyEntries = 32
	prefixHex      = 6
)

func historyPrefix(s string) string {
	sum := sha256.Sum256([]byte(s))
	var prefix [prefixHex]byte
	hex.Encode(prefix[:], sum[:prefixHex/2])
	return string(prefix[:])
}

// Retention can shorten Count without rewriting the immutable block.
func (b historyBlock) valid() bool {
	size := len(b.IDs)
	return objectID(b.Key, "history/") && b.Count > 0 && b.Count <= historyEntries &&
		size == len(b.Tokens) && size%prefixHex == 0 && size >= prefixHex*b.Count && size <= prefixHex*historyEntries &&
		strings.Trim(b.IDs, "0123456789abcdef") == "" && strings.Trim(b.Tokens, "0123456789abcdef") == ""
}

func (x *Tx) rotate(h *Head) error {
	if x.Keep > 0 && len(h.History) > x.Keep {
		h.History = h.History[:x.Keep]
	}
	for len(h.History) > historyEntries+8 {
		start := len(h.History) - historyEntries
		entries := h.History[start:]
		b := historyBlock{Key: "history/" + ID(), Count: historyEntries}
		var ids, tokens strings.Builder
		ids.Grow(prefixHex * len(entries))
		tokens.Grow(prefixHex * len(entries))
		for _, r := range entries {
			ids.WriteString(historyPrefix(r.ID))
			tokens.WriteString(historyPrefix(r.Token))
		}
		b.IDs, b.Tokens = ids.String(), tokens.String()
		if e := store.Save(x.ctx, x.DB, x.Key(b.Key), JSON(entries), ""); e != nil {
			return e
		}
		h.History = h.History[:start]
		h.Blocks = append([]historyBlock{b}, h.Blocks...)
	}
	if x.Keep > 0 {
		remaining := x.Keep - len(h.History)
		var keep []historyBlock
		for _, b := range h.Blocks {
			if remaining == 0 {
				break
			}
			b.Count = min(remaining, b.Count)
			remaining -= b.Count
			keep = append(keep, b)
		}
		h.Blocks = keep
	}
	return nil
}
func (x *Tx) receipts(id, token string, all bool) ([]Receipt, error) {
	out := x.Head.History
	if !all && ((id == "" && token == "") || len(x.Head.Blocks) == 0) {
		return out, nil
	}
	if !all {
		for _, r := range out {
			if id != "" && r.ID == id || token != "" && r.Token == token {
				return out, nil
			}
		}
	}
	var idHint, tokenHint string
	if id != "" {
		idHint = historyPrefix(id)
	}
	if token != "" {
		tokenHint = historyPrefix(token)
	}
	// Read-only searches can share the clipped recent slice. Appending
	// a matching block must allocate its own backing array.
	out = out[:len(out):len(out)]
	for _, b := range x.Head.Blocks {
		if !all && !(id != "" && strings.Contains(b.IDs, idHint) || token != "" && strings.Contains(b.Tokens, tokenHint)) {
			continue
		}
		raw, e := x.cached(b.Key, 0, -1)
		if e != nil {
			return nil, metadataReadError(b.Key, e)
		}
		var rs []Receipt
		if e = json.Unmarshal(raw, &rs); e != nil {
			return nil, errMetadata
		}
		if b.Count <= 0 || b.Count > len(rs) || len(b.IDs) < prefixHex*b.Count || len(b.Tokens) < prefixHex*b.Count {
			return nil, errMetadata
		}
		for i, r := range rs[:b.Count] {
			lo, hi := prefixHex*i, prefixHex*(i+1)
			if !revisionID(r.ID) || b.IDs[lo:hi] != historyPrefix(r.ID) || b.Tokens[lo:hi] != historyPrefix(r.Token) {
				return nil, errMetadata
			}
		}
		out = append(out, rs[:b.Count]...)
	}
	return out, nil
}
func (x *Tx) History() ([]Receipt, error) { return x.receipts("", "", true) }

// History resolves retained receipts from the head. It needs no file view.
func (t *Tree) History(ctx context.Context) ([]Receipt, error) {
	x, err := t.readHead(ctx)
	if err != nil {
		return nil, err
	}
	return x.History()
}
