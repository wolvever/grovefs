package tree

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/wolvever/packfs/sdk"
	"golang.org/x/sync/errgroup"
)

// Files lists a published view. Keep only the public fields in the cache.
// Scans for mutation or export still need the complete entries and segments.
func (x *Tx) Files(dir, after string, limit int) ([]packfs.File, error) {
	if !packfs.Valid(dir) || limit < 1 {
		return nil, Bad
	}
	prefix := strings.TrimSuffix(dir, "/") + "/"
	start := sort.Search(len(x.Pages), func(i int) bool { k := x.Pages[i].Max; return k >= prefix && k > after })
	out := make([]packfs.File, 0, min(limit, (len(x.Pages)-start)*pageSize))
	for start < len(x.Pages) {
		n := min(6, len(x.Pages)-start, 1+(limit-len(out)-1)/pageSize)
		var rows [6][]packfs.File
		var tasks errgroup.Group
		for i := 0; i < n; i++ {
			p := x.Pages[start+i]
			if p.Max >= prefix+"\xff" {
				n = i + 1
			}
			read := func() error {
				entries, e := x.listPage(p)
				rows[i] = entries
				return e
			}
			if n == 1 {
				if err := read(); err != nil {
					return nil, err
				}
			} else {
				tasks.Go(read)
			}
		}
		if err := tasks.Wait(); err != nil {
			return nil, err
		}
		for _, page := range rows[:n] {
			first := sort.Search(len(page), func(i int) bool { return page[i].Path >= prefix && page[i].Path > after })
			for _, v := range page[first:] {
				if !strings.HasPrefix(v.Path, prefix) {
					return out, nil
				}
				out = append(out, v)
				if len(out) == limit {
					return out, nil
				}
			}
		}
		start += n
		if x.Pages[start-1].Max >= prefix+"\xff" {
			break
		}
	}
	return out, nil
}

func (x *Tx) listPage(p *Page) ([]packfs.File, error) {
	if p.dirty {
		return nil, Bad
	}
	key := fmt.Sprintf("files:%s:%d:%d", x.Key(p.Key), p.Start, p.Length)
	rows, err := memo(x.Cache, x.ctx, key, func() ([]packfs.File, int, error) {
		data, err := x.pageBytes(p, true)
		if err != nil {
			return nil, 0, metadataReadError(p.Key, err)
		}
		// JSON leaves an integer unchanged for null or absent fields. Seed
		// each possible row with an invalid size without allocating pointers.
		// Reject any growth past this bound before accepting decoded rows.
		const shortest = len(`{"path":"/a","size":0}`)
		bound := min(pageSize, len(data)/shortest)
		rows := make([]packfs.File, bound)
		for i := range rows {
			rows[i].Size = -1
		}
		if json.Unmarshal(data, &rows) != nil || len(rows) == 0 || len(rows) > bound {
			return nil, 0, errMetadata
		}
		compare := func(a, b packfs.File) int { return strings.Compare(a.Path, b.Path) }
		if !slices.IsSortedFunc(rows, compare) {
			slices.SortFunc(rows, compare)
		}
		size := cap(rows) * 96
		for i, v := range rows {
			if !packfs.Valid(v.Path) || v.Path == "/" || v.Size < 0 || v.Directory && (v.Symlink != "" || v.Executable || v.Size != 0) || i > 0 && rows[i-1].Path == v.Path {
				return nil, 0, errMetadata
			}
			if v.Symlink != "" && (v.Executable || v.Verification != "" || v.Size != 0 || !packfs.SafeSymlink("/", v.Path, v.Symlink) || v.Digest != packfs.Hash([]byte(v.Symlink))) {
				return nil, 0, errMetadata
			}
			size += len(v.Path) + len(v.Digest) + len(v.Verification) + len(v.Symlink)
		}
		return rows, size, nil
	})
	if err != nil {
		return nil, err
	}
	if !p.matches(rows[0].Path, rows[len(rows)-1].Path) {
		return nil, errMetadata
	}
	return rows, nil
}
