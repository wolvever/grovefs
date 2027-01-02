package tree

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/wolvever/packfs/internal/store"
	"golang.org/x/sync/errgroup"
)

// Prefixes only filter candidate blocks. The full ID or token must match.
type historyBlock struct {
	Key          string `json:"key"`
	IDs          string `json:"ids"`
	Tokens       string `json:"tokens"`
	Count        int    `json:"count"`
	CheckVersion int    `json:"checkVersion,omitempty"`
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
	return (b.CheckVersion == 0 || b.CheckVersion == 1) &&
		objectID(b.Key, "history/") && b.Count > 0 && b.Count <= historyEntries &&
		size == len(b.Tokens) && size%prefixHex == 0 && size >= prefixHex*b.Count && size <= prefixHex*historyEntries &&
		strings.Trim(b.IDs, "0123456789abcdef") == "" && strings.Trim(b.Tokens, "0123456789abcdef") == ""
}

func historyHints(records []Receipt) (string, string) {
	var ids, tokens strings.Builder
	ids.Grow(prefixHex * len(records))
	tokens.Grow(prefixHex * len(records))
	for _, r := range records {
		ids.WriteString(historyPrefix(r.ID))
		tokens.WriteString(historyPrefix(r.Token))
	}
	return ids.String(), tokens.String()
}

func (x *Tx) rotate(h *Head, save func(string, []byte)) {
	if x.Keep > 0 && len(h.History) > x.Keep {
		h.History = h.History[:x.Keep]
	}
	// Keep the latest receipt and its two predecessors on every read.
	// Short retention policies can still fit entirely in the original head.
	limit := historyEntries + 2
	if x.Keep > 0 && x.Keep <= 40 {
		limit = x.Keep
	}
	for len(h.History) > limit {
		start := len(h.History) - historyEntries
		entries := h.History[start:]
		b := historyBlock{Key: "history/" + ID(), Count: historyEntries, CheckVersion: 1}
		b.IDs, b.Tokens = historyHints(entries)
		// Check each row independently. A shorter retained prefix must
		// remain readable if only a later receipt has changed.
		var rows [historyEntries]json.RawMessage
		for i, r := range entries {
			rows[i] = checkedRecord(b.Key, JSON(r))
		}
		save(b.Key, JSON(rows))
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
}

type historyData struct {
	rows        []Receipt
	checked     int
	ids, tokens string
}

// Cache by immutable object. Another node can shorten the visible
// prefix. Check that prefix against each new head.
func (x *Tx) readBlock(ctx context.Context, b historyBlock) ([]Receipt, error) {
	key := x.Key(b.Key)
	data, err := memo(x.Cache, ctx, "history:"+key, func() (historyData, int, error) {
		raw, _, err := store.Read(ctx, x.DB, key)
		if err != nil {
			return historyData{}, 0, metadataReadError(b.Key, err)
		}
		data, err := decodeHistoryBlock(b.Key, raw)
		return data, 2*len(raw) + 256, err
	})
	if err != nil {
		return nil, err
	}
	return data.visible(b)
}

func decodeHistoryBlock(key string, raw []byte) (historyData, error) {
	var rows []json.RawMessage
	if json.Unmarshal(raw, &rows) != nil || len(rows) > historyEntries {
		return historyData{}, errMetadata
	}
	rs := make([]Receipt, 0, len(rows))
	checked := 0
	type receiptRow struct {
		Receipt
		CheckVersion int `json:"checkVersion"`
	}
	var r receiptRow
	for i, row := range rows {
		// A legacy row may omit both the check and retry fields.
		r = receiptRow{}
		if json.Unmarshal(row, &r) != nil || !validRecord(key, row) ||
			!revisionID(r.ID) || i > 0 && rs[i-1].Parent != r.ID {
			// A head that still needs this row fails below.
			break
		}
		if r.CheckVersion == 1 && checked == i {
			checked++
		}
		rs = append(rs, r.Receipt)
	}
	ids, tokens := historyHints(rs)
	return historyData{rs, checked, ids, tokens}, nil
}

func (x *Tx) retryBlock(b historyBlock) ([]Receipt, error) {
	data, err := freshRecord(x.ctx, x.Tree, b.Key, func(raw []byte) (historyData, error) {
		return decodeHistoryBlock(b.Key, raw)
	})
	if err != nil {
		return nil, err
	}
	return data.visible(b)
}

func (data historyData) visible(b historyBlock) ([]Receipt, error) {
	n := prefixHex * b.Count
	// Recheck the required prefix on hits, even if an older server
	// dropped the optional version when it wrote a previous head.
	if b.CheckVersion != 0 && (b.CheckVersion != 1 || b.Count > data.checked) {
		return nil, errMetadata
	}
	if b.Count <= 0 || b.Count > len(data.rows) || len(b.IDs) < n || len(b.Tokens) < n ||
		b.IDs[:n] != data.ids[:n] || b.Tokens[:n] != data.tokens[:n] {
		return nil, errMetadata
	}
	return data.rows[:b.Count], nil
}

// False positives (including a trimmed block suffix) only cost a view read.
func (h *Head) mayHaveToken(token string) bool {
	for i := range h.History {
		if h.History[i].Token == token {
			return true
		}
	}
	if len(h.Blocks) != 0 {
		hint := historyPrefix(token)
		for _, b := range h.Blocks {
			if strings.Contains(b.Tokens, hint) {
				return true
			}
		}
	}
	return false
}

func (x *Tx) receipts(id, token string) ([]Receipt, error) {
	out := x.Head.History
	if (id == "" && token == "") || len(x.Head.Blocks) == 0 {
		return out, nil
	}
	for _, r := range out {
		if id != "" && r.ID == id || token != "" && r.Token == token {
			return out, nil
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
		n := prefixHex * b.Count
		if b.Count <= 0 || b.Count > historyEntries || len(b.IDs) < n || len(b.Tokens) < n {
			return nil, errMetadata
		}
		if !(id != "" && strings.Contains(b.IDs[:n], idHint) || token != "" && strings.Contains(b.Tokens[:n], tokenHint)) {
			continue
		}
		var rs []Receipt
		var e error
		if token != "" {
			rs, e = x.retryBlock(b)
		} else {
			rs, e = x.readBlock(x.ctx, b)
		}
		if e != nil {
			return nil, e
		}
		out = append(out, rs...)
	}
	return out, nil
}

func (x *Tx) History() ([]Receipt, error) {
	if len(x.Head.Blocks) == 0 {
		return slices.Clone(x.Head.History), nil
	}
	total := len(x.Head.History)
	for _, b := range x.Head.Blocks {
		if b.Count <= 0 || b.Count > historyEntries {
			return nil, errMetadata
		}
		total += b.Count
	}
	out := make([]Receipt, total)
	n := copy(out, x.Head.History)
	// Independent blocks fill disjoint slices in newest-first order.
	parent, cancel := context.WithCancel(x.ctx)
	defer cancel()
	reads, ctx := errgroup.WithContext(parent)
	reads.SetLimit(4)
	for _, b := range x.Head.Blocks {
		if ctx.Err() != nil {
			break
		}
		dst := out[n : n+b.Count]
		n += b.Count
		// Only misses need a worker. Pending reads still join through
		// memo in a worker, so one slow block cannot stall the next.
		if data, ok := x.Cache.resident("history:" + x.Key(b.Key)).(historyData); ok {
			rs, err := data.visible(b)
			if err != nil {
				// A failed cached check must stop in-flight GETs just
				// like a failure inside a worker.
				cancel()
				_ = reads.Wait()
				return nil, err
			}
			copy(dst, rs)
			continue
		}
		reads.Go(func() error {
			rs, err := x.readBlock(ctx, b)
			if err == nil {
				copy(dst, rs)
			}
			return err
		})
	}
	if err := reads.Wait(); err != nil {
		return nil, err
	}
	if err := x.ctx.Err(); err != nil {
		return nil, err
	}
	// Blocks can be internally valid but missing or out of order.
	n = len(x.Head.History)
	for _, b := range x.Head.Blocks {
		if n > 0 && out[n-1].Parent != out[n].ID {
			return nil, errMetadata
		}
		n += b.Count
	}
	return out, nil
}

// History resolves retained receipts from the head. It needs no file view.
func (t *Tree) History(ctx context.Context) ([]Receipt, error) {
	x, err := t.readHead(ctx)
	if err != nil {
		return nil, err
	}
	return x.History()
}
