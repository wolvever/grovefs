package tree

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
	"golang.org/x/sync/errgroup"
)

// A key can hold several independently referenced pages. A later revision
// can replace one of them and still depend on the other ranges.
type pageID struct {
	key, digest   string
	start, length int64
}

func (p *Page) identity() pageID { return pageID{p.Key, p.SHA256, p.Start, p.Length} }

const editPageSize = 64
const maxPageGroup = 1 << 20

// Keep a small tail with the first eight pages to avoid a second GET.
// Bound extra read and retention costs for sparse edits. The on-disk
// format and the existing 1 MiB limit for groups do not change.
func fullPageGroup(count, size int) bool {
	return count >= 16 || size > maxPageGroup || (count >= 8 && size > maxPageGroup/2)
}

// Track sparse replacements by leaf, even when one capture edits several
// leaves. Split only on a second hit. Creation, compaction and bulk edits
// within one leaf do not qualify. Hints never affect visible contents.
func (x *Tx) editedPages() (map[*Page]bool, []int) {
	if !x.GroupPages {
		return nil, nil
	}
	// Keep hints small even when a capture touches thousands of files.
	const window = 64
	prior := x.RecentEdits[max(0, len(x.RecentEdits)-window):]
	var split map[*Page]bool
	var recent []int
	eligible := false
	for i, p := range x.Pages {
		if !p.dirty || !p.replaced || p.Key == "" || len(p.rows) > pageSize {
			continue
		}
		eligible = true
		if len(p.rows) <= editPageSize {
			continue
		}
		hint := i + 1
		if hint == x.LastEdit || slices.Contains(prior, hint) {
			if split == nil {
				split = make(map[*Page]bool)
			}
			split[p] = true
		}
		recent = append(recent, hint)
	}
	if !eligible || len(split) > 0 {
		return split, nil
	}
	recent = append(slices.Clip(prior), recent...)
	if len(recent) > window {
		recent = recent[len(recent)-window:]
	}
	return nil, recent
}

// A fresh leaf can contain an entire import. Compress a bounded batch in
// parallel, then let the caller assign offsets in path order. Existing
// leaves keep their balanced split rule.
func encodeRows(p *Page, names []string) []byte {
	rows := make([]Entry, len(names))
	for i, k := range names {
		rows[i] = p.rows[k]
	}
	return JSON(rows)
}

// Assign ranges in path order. The caller must wait for all queued writes
// before publishing the head, even if every page now has a storage key.
func (x *Tx) queuePages(ctx context.Context, writes *errgroup.Group, split map[*Page]bool) []*Page {
	var pages []*Page
	var key string
	var blocks [][]byte
	var first *Page
	var standalone []byte
	size := 0
	flush := func() {
		data := blocks[0]
		if len(blocks) == 1 {
			first.Length = 0
		} else {
			data = bytes.Join(blocks, nil)
		}
		name := x.Key(key)
		// A second edit often needs this same leaf. Keep its original JSON
		// instead of inflating it again. Charge the full size to the cache.
		page, cached := first, data
		if page.Length == 0 && standalone != nil && x.Cache != nil && len(standalone) <= x.Cache.limit/64 {
			cached = standalone
		}
		standalone = nil
		writes.Go(func() error {
			if err := store.Save(ctx, x.DB, name, data, ""); err != nil {
				return err
			}
			if x.Cache != nil && x.GroupPages && x.ID != "0" && len(data) <= maxPageGroup {
				_, _ = x.Cache.get(ctx, page.cacheKey(name), func() ([]byte, error) { return cached, nil })
			}
			return nil
		})
		blocks = nil
		size = 0
	}

outer:
	for _, p := range x.Pages {
		if !p.dirty {
			if p.Key != "" {
				pages = append(pages, p)
			}
			continue
		}
		names := make([]string, 0, len(p.rows))
		for k := range p.rows {
			names = append(names, k)
		}
		sort.Strings(names)
		limit := pageSize
		if split[p] {
			limit = editPageSize
		}
		type frame struct {
			data []byte
			sum  string
		}
		var pending []frame
		for len(names) > 0 {
			n := min(limit, len(names))
			// Do not leave a one-row page after inserting into a full leaf.
			// Keep the initial bulk load dense and split existing leaves evenly.
			if p.Key != "" && n < len(names) {
				parts := (len(names) + limit - 1) / limit
				n = (len(names) + parts - 1) / parts
			}
			if len(pending) == 0 && x.GroupPages && p.Key == "" && len(names) >= 2*pageSize {
				pending = make([]frame, min(4, len(names)/pageSize))
				var enc sync.WaitGroup
				for i := range pending {
					chunk := names[i*pageSize : (i+1)*pageSize]
					enc.Go(func() {
						raw := encodeRows(p, chunk)
						pending[i] = frame{encodePage(raw), api.Hash(raw)}
					})
				}
				enc.Wait()
			}
			var data, plain []byte
			var sum string
			if len(pending) > 0 {
				data, sum, pending = pending[0].data, pending[0].sum, pending[1:]
			} else {
				data = encodeRows(p, names[:n])
				sum = api.Hash(data)
				if x.GroupPages {
					if p.Key != "" && n <= editPageSize && len(data) <= 64<<10 {
						plain = data
					}
					data = encodePage(data)
				}
			}
			if size > 0 && (!x.GroupPages || fullPageGroup(len(blocks), size+len(data))) {
				flush()
				if ctx.Err() != nil {
					break outer
				}
			}
			if size == 0 {
				key = "pages/" + ID()
			}
			page := &Page{Min: names[0], Max: names[n-1], Key: key, SHA256: sum, Start: int64(size), Length: int64(len(data))}
			if size == 0 {
				first = page
				standalone = plain
			}
			pages = append(pages, page)
			blocks = append(blocks, data)
			size += len(data)
			names = names[n:]
		}
	}

	if size > 0 && ctx.Err() == nil {
		flush()
	}
	return pages
}

// Old pages are JSON arrays. A compressed frame is self-contained so that
// point reads and immutable references can continue to use byte ranges.
const pageMagic = "PFZ1"
const maxPlainPage = 8 << 20

var pageEncoders = sync.Pool{New: func() any {
	w, _ := zlib.NewWriterLevel(io.Discard, zlib.BestSpeed)
	return w
}}

func encodePage(src []byte) []byte {
	// A split leaf often produces a 1–4 KiB view. Its repeated page keys
	// and path prefixes compress well even if the old view was plain JSON.
	if len(src) < 1024 || len(src) > maxPlainPage {
		return src
	}
	var dst bytes.Buffer
	dst.WriteString(pageMagic)
	w := pageEncoders.Get().(*zlib.Writer)
	w.Reset(&dst)
	_, err := w.Write(src)
	closeErr := w.Close()
	w.Reset(io.Discard)
	pageEncoders.Put(w)
	if err != nil || closeErr != nil || dst.Len() >= len(src) {
		return src
	}
	return dst.Bytes()
}

// Reset the source after each frame so a pooled decoder cannot keep a
// grouped object or its backing array alive beyond cache eviction.
type pageDecoder struct {
	src bytes.Reader
	z   io.ReadCloser
}

var pageDecoders = sync.Pool{New: func() any { return new(pageDecoder) }}

func decodePage(data []byte) ([]byte, error) {
	return decodePageInto(data, new(bytes.Buffer))
}

func decodePageInto(data []byte, dst *bytes.Buffer) ([]byte, error) {
	if !bytes.HasPrefix(data, []byte(pageMagic)) {
		if bytes.HasPrefix(data, []byte("PF")) {
			return nil, errMetadata
		}
		return data, nil
	}
	d := pageDecoders.Get().(*pageDecoder)
	d.src.Reset(data[len(pageMagic):])
	var e error
	if d.z == nil {
		d.z, e = zlib.NewReader(&d.src)
	} else {
		e = d.z.(zlib.Resetter).Reset(&d.src, nil)
	}
	if e != nil {
		return nil, e
	}
	dst.Reset()
	// Compressed metadata is usually 4–6 times smaller. Bound the initial
	// reservation independently of the hard decoded size limit.
	dst.Grow(min(256<<10, 6*min(len(data), maxPlainPage)))
	n, e := dst.ReadFrom(io.LimitReader(d.z, maxPlainPage+1))
	closeErr := d.z.Close()
	if e != nil {
		return nil, e
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if n > maxPlainPage || d.src.Len() != 0 {
		return nil, Bad
	}
	d.src.Reset(nil)
	pageDecoders.Put(d)
	return dst.Bytes(), nil
}

// Only a full standalone read can use the plain copy. Group offsets
// and lengths always refer to the encoded object.
func (p *Page) cacheKey(key string) string {
	if p.Length == 0 && p.Start == 0 {
		return "single:" + key
	}
	return "group:" + key
}

// A listing can use several ranges of a grouped page object. Share the
// bounded read across those requests.
func (x *Tx) pageBytes(p *Page, listing bool) ([]byte, error) {
	return p.checked(x.readPage(p, listing))
}

func matchesDigest(data []byte, want string) bool {
	sum := sha256.Sum256(data)
	var digest [sha256.Size * 2]byte
	hex.Encode(digest[:], sum[:])
	return string(digest[:]) == want
}

func (p *Page) checked(data []byte, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	// Check the decoded JSON for both range reads and cached groups.
	if p.SHA256 != "" && !matchesDigest(data, p.SHA256) {
		return nil, errMetadata
	}
	return data, nil
}

func (x *Tx) readPage(p *Page, listing bool) ([]byte, error) {
	key := x.Key(p.Key)
	if p.Start < 0 || p.Length < 0 {
		return nil, Bad
	}
	// A standalone page and a grouped page both serve the listing and
	// subsequent download. Cache their immutable bytes under one key so a
	// point lookup after a listing need not load the same page again.
	if !listing && strings.HasPrefix(p.Key, "pages/") && x.Cache != nil {
		data, err := memo[[]byte](x.Cache, x.ctx, p.cacheKey(key), nil)
		if err != nil {
			return nil, err
		}
		if data != nil {
			return p.decodeRange(data)
		}
	}
	if listing && strings.HasPrefix(p.Key, "pages/") && x.Cache != nil {
		data, e := x.Cache.get(x.ctx, p.cacheKey(key), func() ([]byte, error) {
			r, _, err := x.DB.Get(x.ctx, key, 0, -1)
			if err != nil {
				return nil, err
			}
			// Legacy single pages can exceed the grouped page limit.
			var body io.Reader = r
			if p.Length > 0 {
				body = io.LimitReader(r, maxPageGroup+1)
			}
			b, err := io.ReadAll(body)
			err = finishRead(r, err)
			if p.Length > 0 && len(b) > maxPageGroup {
				return nil, Bad
			}
			return b, err
		})
		if e != nil {
			return nil, e
		}
		return p.decodeRange(data)
	}
	data, err := x.pageRange(key, p.Start, p.Length, false)
	if err != nil {
		return nil, err
	}
	return decodePage(data)
}

func (x *Tx) pageRange(key string, start, length int64, bounded bool) ([]byte, error) {
	if length == 0 {
		length = -1
	}
	r, _, err := x.DB.Get(x.ctx, key, start, length)
	if err != nil {
		return nil, err
	}
	var body io.Reader = r
	if length > 0 && length <= maxPageGroup {
		body = io.LimitReader(r, length+1)
	} else if bounded {
		body = io.LimitReader(r, maxPageGroup+1)
	}
	b, err := io.ReadAll(body)
	err = finishRead(r, err)
	if err != nil {
		return nil, err
	}
	if length > 0 && int64(len(b)) != length {
		return nil, io.ErrUnexpectedEOF
	}
	return b, nil
}

func (p *Page) decodeRange(data []byte) ([]byte, error) {
	if p.Length == 0 {
		if p.Start != 0 {
			return nil, Bad
		}
		return decodePage(data)
	}
	if p.Start > int64(len(data))-p.Length {
		return nil, Bad
	}
	return decodePage(data[p.Start : p.Start+p.Length])
}

func (p *Page) matches(first, last string) bool {
	// Legacy pages only recorded Max.
	return p.Max == last && (p.Min == "" || p.Min == first)
}

// A published page always has rows. An absent size must not turn a
// damaged reference into an empty file during collection.
func decodeEntries(data []byte) ([]Entry, error) {
	type row struct {
		Entry
		Size *int64 `json:"size"`
	}
	// Reuse the embedded size for each decoded integer. The sentinel
	// rejects missing fields and the pointer still distinguishes null.
	rows := make([]row, min(pageSize, len(data)/128))
	for i := range rows {
		rows[i].Entry.Size = -1
		rows[i].Size = &rows[i].Entry.Size
	}
	if json.Unmarshal(data, &rows) != nil || len(rows) == 0 || len(rows) > pageSize {
		return nil, errMetadata
	}
	entries := make([]Entry, len(rows))
	for i, r := range rows {
		if r.Size == nil || *r.Size < 0 || !api.Valid(r.Path) || r.Path == "/" {
			return nil, errMetadata
		}
		v := r.Entry
		v.Size = *r.Size
		if v.Directory && (v.Symlink != "" || v.Executable || v.Size != 0 || len(v.Data) != 0) {
			return nil, errMetadata
		}
		if v.Symlink != "" {
			if v.Executable || v.Verification != "" || v.Size != 0 || len(v.Data) != 0 || !api.SafeSymlink("/", v.Path, v.Symlink) || v.Digest != api.Hash([]byte(v.Symlink)) {
				return nil, errMetadata
			}
		}
		remaining := v.Size
		for _, s := range v.Data {
			if sum, linked := strings.CutPrefix(s.Key, sourcePrefix); linked {
				if !validDigest(sum) || len(v.Data) != 1 || s.Offset <= 0 || s.PackBytes <= 0 || s.PackBytes > api.PackLimit {
					return nil, errMetadata
				}
			} else if !strings.HasPrefix(s.Key, "uploads/") {
				return nil, errMetadata
			}
			if !fs.ValidPath(s.Key) || strings.ContainsAny(s.Key, "\\:") ||
				s.Offset < 0 || s.Length < 0 || s.Length > math.MaxInt64-s.Offset ||
				s.PackBytes != 0 && s.PackBytes < s.Offset+s.Length || v.Size > 0 && s.Length == 0 {
				return nil, errMetadata
			}
			switch s.Method {
			case zip.Store:
				if s.Length > remaining {
					return nil, errMetadata
				}
				remaining -= s.Length
			case zip.Deflate:
				if len(v.Data) != 1 {
					return nil, errMetadata
				}
				remaining = 0
			default:
				return nil, errMetadata
			}
		}
		if remaining != 0 {
			return nil, errMetadata
		}
		entries[i] = v
	}
	// A sequential scan does not need to build a path index. Preserve
	// duplicate detection and support legacy pages in arbitrary order.
	if !slices.IsSortedFunc(entries, comparePath) {
		slices.SortFunc(entries, comparePath)
	}
	for i := 1; i < len(entries); i++ {
		if entries[i-1].Path == entries[i].Path {
			return nil, errMetadata
		}
	}
	return entries, nil
}
