package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
	"io"
	"os"
	"sort"
	"strings"
)

func archiveKey(id string) string { return "archives/" + id + "/source.zip" }
func isArchive(id string) bool {
	if len(id) != 36 || !strings.HasPrefix(id, "arc-") {
		return false
	}
	_, e := hex.DecodeString(id[4:])
	return e == nil
}

type archiveIndex struct {
	packfs.Revision
	Entries []Entry
}

func (x *Tx) openArchive(id string) (*Tx, error) {
	b, e := x.cached(archiveKey(id)+".meta", 0, -1)
	if e != nil {
		return nil, e
	}
	y := *x
	y.View = View{}
	if e = decodeView(b, id, &y.View); e != nil {
		return nil, e
	}
	return &y, nil
}

// Freeze makes one portable source archive per revision. The index is the
// publication point. A retry may finish an interrupted publication.
func (t *Tree) Freeze(ctx context.Context, id string) (packfs.Revision, error) {
	var zero packfs.Revision
	if !isArchive("arc-" + id) {
		return zero, Bad
	}
	x := &Tx{Tree: t, ctx: ctx}
	if old, e := x.openArchive("arc-" + id); e == nil {
		return old.Revision, nil
	} else if !errors.Is(e, Missing) {
		return zero, e
	}
	x, e := t.Open(ctx, id)
	if e != nil {
		return zero, e
	}
	f, e := os.CreateTemp(store.TempDir(t.DB), "packfs-version-*.zip")
	if e != nil {
		return zero, e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	rev := packfs.Revision{ID: "arc-" + id, Parent: id, Created: x.Created}
	idx := archiveIndex{Revision: rev}
	key := archiveKey(rev.ID)
	if c, ok := t.DB.(store.Composer); ok {
		if e = x.compose(c, f, key, &idx); e != nil && !errors.Is(e, Conflict) {
			return zero, e
		}
	} else {
		if e = x.Archive(f, "/"); e != nil {
			return zero, e
		}
		size, e := f.Seek(0, io.SeekCurrent)
		if e != nil {
			return zero, e
		}
		z, e := zip.NewReader(f, size)
		if e != nil {
			return zero, e
		}
		for _, v := range z.File {
			row, e := x.Lookup("/" + strings.TrimSuffix(v.Name, "/"))
			if e != nil {
				return zero, e
			}
			if !row.Directory && row.Symlink == "" {
				off, e := v.DataOffset()
				if e != nil {
					return zero, e
				}
				row.Data = []Segment{{Key: key, Offset: off, Length: int64(v.CompressedSize64), Method: v.Method}}
			}
			idx.Entries = append(idx.Entries, row)
		}
		if _, e = f.Seek(0, 0); e != nil {
			return zero, e
		}
		if e = t.DB.Put(ctx, t.Key(key), f, size, ""); e != nil && !errors.Is(e, Conflict) {
			return zero, e
		}
	}
	sort.Slice(idx.Entries, func(i, j int) bool { return idx.Entries[i].Path < idx.Entries[j].Path })
	var data bytes.Buffer
	view := View{Revision: rev}
	for start := 0; start < len(idx.Entries); start += pageSize {
		rows := idx.Entries[start:min(start+pageSize, len(idx.Entries))]
		b := JSON(rows)
		view.Pages = append(view.Pages, &Page{Min: rows[0].Path, Max: rows[len(rows)-1].Path, Key: key + ".idx", Start: int64(data.Len()), Length: int64(len(b))})
		data.Write(b)
	}
	if e = store.Save(ctx, t.DB, t.Key(key+".idx"), data.Bytes(), ""); e != nil && !errors.Is(e, Conflict) {
		return zero, e
	}
	if e = store.Save(ctx, t.DB, t.Key(key+".meta"), encodeView(view), ""); e != nil && !errors.Is(e, Conflict) {
		return zero, e
	}
	return rev, nil
}
func (x *Tx) Direct(p string) (packfs.Target, error) {
	s, ok := x.DB.(store.SignedReader)
	if !ok {
		return packfs.Target{}, nil
	}
	if p == "/" && isArchive(x.ID) {
		u, err := s.SignGet(x.ctx, x.Key(archiveKey(x.ID)))
		return toTarget(u, false), mapStoreErr(err)
	}
	v, e := x.Lookup(p)
	if e != nil {
		return packfs.Target{}, e
	}
	if len(v.Data) == 1 && v.Data[0].Offset == 0 && v.Data[0].Length == v.Size && !strings.HasSuffix(v.Data[0].Key, ".blocks") {
		u, err := s.SignGet(x.ctx, x.Key(v.Data[0].Key))
		return toTarget(u, false), mapStoreErr(err)
	}
	return packfs.Target{}, nil
}
