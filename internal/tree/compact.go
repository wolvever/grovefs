package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"github.com/wolvever/packfs/internal/store"
	g "github.com/wolvever/packfs/sdk"
	"io"
	"sort"
	"strings"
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

// Compact rewrites only the current view. Retained revisions keep their original
// physical addresses. Visibility changes with the same head CAS as a normal write.
func (t *Tree) Compact(ctx context.Context, budget int64) (Maintenance, error) {
	var out Maintenance
	x, e := t.Open(ctx, "")
	if e != nil {
		return out, e
	}
	out.Revision = x.ID
	groups := map[string]*packed{}
	for _, p := range x.Pages {
		if e = x.load(p); e != nil {
			return out, e
		}
		for _, v := range p.rows {
			if len(v.Data) != 1 {
				continue
			}
			s := v.Data[0]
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
	for _, a := range groups {
		if 2*a.live < a.size {
			candidates = append(candidates, a)
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].size-candidates[i].live > candidates[j].size-candidates[j].live
	})
	for _, a := range candidates {
		if out.Read+a.size > budget {
			continue
		}
		var buf bytes.Buffer
		if e = x.WriteZIP(&buf, "/", a.rows); e != nil {
			return out, e
		}
		if int64(buf.Len()) >= a.size || buf.Len() > g.PackLimit {
			continue
		}
		key := partKey(ID(), 0)
		z, e := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		if e != nil {
			return out, e
		}
		for _, f := range z.File {
			p, e := x.page("/" + f.Name)
			if e != nil {
				return out, e
			}
			v, ok := p.rows["/"+f.Name]
			if !ok {
				return out, Bad
			}
			off, e := f.DataOffset()
			if e != nil {
				return out, e
			}
			r, e := f.Open()
			if e != nil {
				return out, e
			}
			h := sha256.New()
			n, e := io.Copy(h, r)
			r.Close()
			if e != nil || n != v.Size || hex.EncodeToString(h.Sum(nil)) != v.Digest {
				return out, Bad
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
			return out, e
		}
		out.Repacked++
		out.Read += a.size
		out.Written += int64(buf.Len())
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
