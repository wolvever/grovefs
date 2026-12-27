package tree

import (
	"encoding/json"
	"github.com/wolvever/packfs/internal/store"
	g "github.com/wolvever/packfs/sdk"
	"strings"
)

// Prefixes only filter candidate blocks. The full ID or token must match.
type historyBlock struct {
	Key         string
	IDs, Tokens string
	Count       int
}

func (x *Tx) rotate(h *Head) error {
	const block = 32
	if x.Keep > 0 && len(h.History) > x.Keep {
		h.History = h.History[:x.Keep]
	}
	for len(h.History) > block+8 {
		start := len(h.History) - block
		entries := h.History[start:]
		b := historyBlock{Key: "history/" + ID(), Count: block}
		for _, r := range entries {
			b.IDs += g.Hash([]byte(r.ID))[:6]
			b.Tokens += g.Hash([]byte(r.Token))[:6]
		}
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
	out = append([]Receipt(nil), out...)
	for _, b := range x.Head.Blocks {
		if !all && !(id != "" && strings.Contains(b.IDs, g.Hash([]byte(id))[:6]) || token != "" && strings.Contains(b.Tokens, g.Hash([]byte(token))[:6])) {
			continue
		}
		raw, e := x.cached(b.Key, 0, -1)
		if e != nil {
			return nil, e
		}
		var rs []Receipt
		if e = json.Unmarshal(raw, &rs); e != nil {
			return nil, e
		}
		if b.Count <= 0 || b.Count > len(rs) {
			return nil, Bad
		}
		out = append(out, rs[:b.Count]...)
	}
	return out, nil
}
func (x *Tx) History() ([]Receipt, error) { return x.receipts("", "", true) }
