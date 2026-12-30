package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math/rand/v2"
	"sort"
	"strings"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

type Maintenance struct {
	Revision      string
	Repacked      int
	Read, Written int64
	Merged        int
}
type packed struct {
	rows       []Entry
	size, live int64
}

type blockPackInfo struct {
	key    string
	size   int64
	live   int64
	blocks map[string]block
}

const compactAttempts = 5

// Compact rewrites only the current view. Retained revisions keep their original
// physical addresses. Visibility changes with the same head CAS as a normal write.
func (t *Tree) Compact(ctx context.Context, budget int64) (Maintenance, error) {
	var lastErr error
	for attempt := range compactAttempts {
		out, err := t.compactOnce(ctx, budget)
		if !errors.Is(err, store.Conflict) {
			return out, err
		}
		lastErr = err
		if attempt == compactAttempts-1 {
			break
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(time.Duration(10+rand.IntN(20)) * time.Millisecond << attempt):
		}
	}
	return Maintenance{}, lastErr
}

func (t *Tree) compactOnce(ctx context.Context, budget int64) (Maintenance, error) {
	var out Maintenance
	x, e := t.Open(ctx, "")
	if e != nil {
		return out, e
	}
	out.Revision = x.ID
	groups := map[string]*packed{}
	recipeCache := map[string]recipe{}
	recipeOwners := map[string][]Entry{}
	blockPacks := map[string]*blockPackInfo{}

	for _, p := range x.Pages {
		if e = x.load(p); e != nil {
			return out, e
		}
		for _, v := range p.rows {
			if len(v.Data) != 1 {
				continue
			}
			s := v.Data[0]
			if blocked(s.Key) {
				r, loaded := recipeCache[s.Key]
				if !loaded {
					r, e = x.recipe(s.Key)
					if e != nil {
						return out, e
					}
					recipeCache[s.Key] = r
					for _, b := range r.Blocks {
						info := blockPacks[b.Key]
						if info == nil {
							info = &blockPackInfo{key: b.Key, blocks: map[string]block{}}
							blockPacks[b.Key] = info
						}
						if _, dup := info.blocks[b.Hash]; !dup {
							info.blocks[b.Hash] = b
							info.live += int64(b.Length)
						}
					}
				}
				recipeOwners[s.Key] = append(recipeOwners[s.Key], v)
				continue
			}
			if s.Offset == 0 || s.PackBytes == 0 || !strings.HasPrefix(s.Key, "uploads/") {
				continue
			}
			group := groups[s.Key]
			if group == nil {
				group = &packed{size: s.PackBytes}
				groups[s.Key] = group
			}
			group.live += s.Length + int64(2*len(v.Path)+76)
			group.rows = append(group.rows, v)
		}
	}
	var candidates []*packed
	var smallPacks []*packed
	const smallPackThreshold = 64 << 10
	for _, a := range groups {
		if 2*a.live < a.size {
			candidates = append(candidates, a)
		} else if a.size < smallPackThreshold {
			smallPacks = append(smallPacks, a)
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].size-candidates[i].live > candidates[j].size-candidates[j].live
	})
	repackRows := func(rows []Entry, readSize int64, packCount int, requireSmaller bool) error {
		var buf bytes.Buffer
		if e := x.WriteZIP(&buf, "/", rows); e != nil {
			return e
		}
		if (requireSmaller && int64(buf.Len()) >= readSize) || buf.Len() > packfs.PackLimit {
			return nil
		}
		key := partKey(ID(), 0)
		z, e := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		if e != nil {
			return e
		}
		packfs.RegisterFastFlate(z)
		for _, f := range z.File {
			p, e := x.page("/" + f.Name)
			if e != nil {
				return e
			}
			v, ok := p.rows["/"+f.Name]
			if !ok {
				return Bad
			}
			off, e := f.DataOffset()
			if e != nil {
				return e
			}
			r, e := f.Open()
			if e != nil {
				return e
			}
			h := sha256.New()
			n, e := io.Copy(h, r)
			r.Close()
			if e != nil || n != v.Size || hex.EncodeToString(h.Sum(nil)) != v.Digest {
				return Bad
			}
			seg := Segment{Key: key, Offset: off, Length: int64(f.CompressedSize64), Method: f.Method, PackBytes: int64(buf.Len())}
			v.Data = []Segment{seg}
			if canonical(buf.Bytes(), v, f.Name) {
				v.Data[0].RawName = f.Name
			}
			p.edit()
			p.rows[v.Path] = v
		}
		if e = store.Save(ctx, t.DB, t.Key(key), buf.Bytes(), ""); e != nil {
			return e
		}
		out.Repacked += packCount
		out.Read += readSize
		out.Written += int64(buf.Len())
		return nil
	}
	for _, a := range candidates {
		if out.Read+a.size > budget {
			continue
		}
		if e = repackRows(a.rows, a.size, 1, true); e != nil {
			return out, e
		}
	}
	// Coalesce many tiny (< 64 KiB) single-edit ZIP packs into dense packs.
	if len(smallPacks) >= 4 && out.Read < budget {
		sort.Slice(smallPacks, func(i, j int) bool { return smallPacks[i].rows[0].Path < smallPacks[j].rows[0].Path })
		const targetBatchBytes = 16 << 20
		for len(smallPacks) >= 2 && out.Read < budget {
			var batchRows []Entry
			var batchSize int64
			batchCount := 0
			for batchCount < len(smallPacks) {
				next := smallPacks[batchCount]
				if len(batchRows)+len(next.rows) > packfs.MaxEntries || out.Read+batchSize+next.size > budget || (batchCount > 0 && batchSize+next.size > targetBatchBytes) {
					break
				}
				batchRows = append(batchRows, next.rows...)
				batchSize += next.size
				batchCount++
			}
			if batchCount < 2 {
				break
			}
			if e = repackRows(batchRows, batchSize, batchCount, false); e != nil {
				return out, e
			}
			smallPacks = smallPacks[batchCount:]
		}
	}

	// Compact fragmented .blocks packs whose live chunk bytes are under 50%.
	if len(blockPacks) > 0 && out.Read < budget {
		if e = x.compactBlockPacks(ctx, budget, recipeCache, recipeOwners, blockPacks, &out); e != nil {
			return out, e
		}
	}

	var pages []*Page
	for _, p := range x.Pages {
		if n := len(pages); n > 0 && len(pages[n-1].rows)+len(p.rows) <= pageSize {
			left := pages[n-1]
			left.edit()
			for k, r := range p.rows {
				left.rows[k] = r
			}
			left.Max = p.Max
			out.Merged++
		} else {
			pages = append(pages, p)
		}
	}
	if out.Merged+out.Repacked == 0 {
		return out, nil
	}
	x.Pages = pages
	rev, e := x.Commit("", "")
	if e == nil {
		out.Revision = rev.ID
	}
	return out, e
}

func (x *Tx) compactBlockPacks(ctx context.Context, budget int64, recipeCache map[string]recipe, recipeOwners map[string][]Entry, packs map[string]*blockPackInfo, out *Maintenance) error {
	keys := make([]string, 0, len(packs))
	for k := range packs {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	victims := map[string][]byte{}
	var victimSize int64
	for _, k := range keys {
		info := packs[k]
		if out.Read+victimSize+info.live > budget {
			continue
		}
		raw, err := x.cached(k, 0, -1)
		if err != nil {
			return err
		}
		info.size = int64(len(raw))
		if 2*info.live < info.size {
			if out.Read+victimSize+info.size > budget {
				continue
			}
			victims[k] = raw
			victimSize += info.size
		}
	}
	if len(victims) == 0 {
		return nil
	}

	folder := "uploads/" + ID() + "/"
	packKey := folder + ID()
	var packed bytes.Buffer
	relocated := map[string]block{}
	var dec blockDecoder
	defer func() {
		if dec.zstd != nil {
			dec.zstd.Close()
		}
	}()
	flush := func() error {
		if packed.Len() == 0 {
			return nil
		}
		if err := store.Save(ctx, x.DB, x.Key(packKey), packed.Bytes(), ""); err != nil {
			return err
		}
		out.Written += int64(packed.Len())
		packed.Reset()
		packKey = folder + ID()
		return nil
	}

	for _, k := range keys {
		raw, ok := victims[k]
		if !ok {
			continue
		}
		info := packs[k]
		hashes := make([]string, 0, len(info.blocks))
		for h := range info.blocks {
			hashes = append(hashes, h)
		}
		sort.Strings(hashes)
		for _, h := range hashes {
			b := info.blocks[h]
			if _, done := relocated[h]; done {
				continue
			}
			if b.Offset < 0 || b.Length < 1 || b.Offset > len(raw)-b.Length {
				return Bad
			}
			src := raw[b.Offset : b.Offset+b.Length]
			if err := dec.decode(b, src); err != nil {
				return err
			}
			if packed.Len()+len(src) > maxBlockPack {
				if err := flush(); err != nil {
					return err
				}
			}
			nb := block{
				Key:    packKey,
				Hash:   b.Hash,
				Codec:  b.Codec,
				Offset: packed.Len(),
				Length: len(src),
				Size:   b.Size,
			}
			packed.Write(src)
			relocated[h] = nb
		}
		out.Read += info.size
	}
	if err := flush(); err != nil {
		return err
	}

	recipeKeys := make([]string, 0, len(recipeCache))
	for rk := range recipeCache {
		recipeKeys = append(recipeKeys, rk)
	}
	sort.Strings(recipeKeys)
	for _, rk := range recipeKeys {
		r := recipeCache[rk]
		changed := false
		newBlocks := make([]block, len(r.Blocks))
		for i, b := range r.Blocks {
			if _, isVictim := victims[b.Key]; isVictim {
				newBlocks[i] = relocated[b.Hash]
				changed = true
			} else {
				newBlocks[i] = b
			}
		}
		if !changed {
			continue
		}
		r.Blocks = newBlocks
		if r.FormatVersion < recipeVersion {
			r.FormatVersion = recipeVersion
		}
		if len(r.Headers) > 0 && r.HeaderHash == "" {
			r.HeaderHash = packfs.Hash(r.Headers)
		}
		newKey := folder + ID() + ".blocks"
		meta := JSON(r)
		if err := store.Save(ctx, x.DB, x.Key(newKey), meta, ""); err != nil {
			return err
		}
		out.Written += int64(len(meta))
		for _, v := range recipeOwners[rk] {
			p, err := x.page(v.Path)
			if err != nil {
				return err
			}
			v.Data = []Segment{{Key: newKey, Length: v.Size}}
			p.edit()
			p.rows[v.Path] = v
		}
	}
	out.Repacked += len(victims)
	return nil
}

// ArchiveDependencies includes references held by restored working revisions.
// External owners must separately check their own published versions.
func (t *Tree) ArchiveDependencies(ctx context.Context) ([]string, error) {
	x, e := t.Open(ctx, "")
	if e != nil {
		return nil, e
	}
	history, e := x.retained()
	if e != nil {
		return nil, e
	}
	x.Head.History = history
	x.Head.Blocks = nil
	seen := map[pageID]bool{}
	keys := map[string]bool{}
	for _, r := range history {
		v, e := x.At(r.ID)
		if e != nil {
			return nil, e
		}
		for _, p := range v.Pages {
			if seen[p.identity()] {
				continue
			}
			seen[p.identity()] = true
			if strings.HasPrefix(p.Key, "archives/") {
				keys[strings.Split(p.Key, "/")[1]] = true
			}
			if e = v.load(p); e != nil {
				return nil, e
			}
			for _, entry := range p.rows {
				for _, s := range entry.Data {
					if strings.HasPrefix(s.Key, "archives/") {
						keys[strings.Split(s.Key, "/")[1]] = true
					}
				}
			}
		}
	}
	results := []string{}
	for id := range keys {
		results = append(results, id)
	}
	sort.Strings(results)
	return results, nil
}
