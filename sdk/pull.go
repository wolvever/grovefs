package packfs

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/errgroup"
)

// Keep small selection responses in memory. A full ZIP can be much larger
// than the checkout budget, so spill it before opening its central directory.
type zipBuffer struct {
	mem  bytes.Buffer
	file *os.File
	n    int64
}

func (b *zipBuffer) Write(data []byte) (int, error) {
	if b.file == nil && b.n+int64(len(data)) > 8<<20 {
		f, err := os.CreateTemp("", "packfs-*.zip")
		if err != nil {
			return 0, err
		}
		b.file = f
		if _, err = b.mem.WriteTo(f); err != nil {
			return 0, err
		}
		b.mem = bytes.Buffer{}
	}
	var dst io.Writer = &b.mem
	if b.file != nil {
		dst = b.file
	}
	n, e := dst.Write(data)
	b.n += int64(n)
	return n, e
}
func (b *zipBuffer) reader() io.ReaderAt {
	if b.file != nil {
		return b.file
	}
	return bytes.NewReader(b.mem.Bytes())
}
func (b *zipBuffer) close() {
	if b.file != nil {
		b.file.Close()
		os.Remove(b.file.Name())
	}
}

// Share scratch buffers between local hashing and ZIP extraction.
var copyBuffers = sync.Pool{New: func() any { return new([32 << 10]byte) }}

func runWorkers(ctx context.Context, count, limit int, fn func(context.Context, int) error) error {
	if count == 0 {
		return ctx.Err()
	}
	if limit <= 0 {
		limit = 4
	}
	group, ctx := errgroup.WithContext(ctx)
	var next atomic.Int64
	for range min(limit, count, 8) {
		group.Go(func() error {
			for ctx.Err() == nil {
				i := int(next.Add(1) - 1)
				if i >= count {
					return nil
				}
				if err := fn(ctx, i); err != nil {
					return err
				}
			}
			return ctx.Err()
		})
	}
	return group.Wait()
}

// The byte limit applies to direct downloads as well as ZIP entries.
type checkoutWriter struct {
	ctx  context.Context
	dst  io.Writer
	left int64
}

func (w *checkoutWriter) Write(p []byte) (int, error) {
	if e := w.ctx.Err(); e != nil {
		return 0, e
	}
	if int64(len(p)) > w.left {
		return 0, Invalid
	}
	n, e := w.dst.Write(p)
	w.left -= int64(n)
	return n, e
}

func (c *Client) pull(ctx context.Context, local, remote, rev string, src map[string]File, changed, remove []string, plan *Plan, o Options, cache map[string]*item) error {
	workers := o.Workers
	if workers <= 0 {
		workers = 4
	}
	workers = min(workers, 8)
	local = filepath.Clean(local)
	dir := local
	if !src[remote].Directory {
		dir = filepath.Dir(local)
	}
	// A new directory can publish once. Avoid a temp file, chmod and rename
	// per entry. Existing destinations retain atomic replacement per file.
	stage := ""
	if src[remote].Directory {
		if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
			if err = os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
				return err
			}
			stage, err = os.MkdirTemp(filepath.Dir(dir), ".packfs-checkout-")
			if err != nil {
				return err
			}
			defer func() {
				if stage != "" {
					os.RemoveAll(stage)
				}
			}()
			dir = stage
		}
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	relative := func(k string) string {
		if k == remote && !src[k].Directory {
			return filepath.Base(local)
		}
		if k == remote {
			return "."
		}
		return filepath.FromSlash(strings.TrimPrefix(strings.TrimPrefix(k, remote), "/"))
	}
	want := map[string]bool{}
	for _, k := range changed {
		rel := relative(k)
		if !filepath.IsLocal(rel) {
			return Invalid
		}
		if src[k].Directory {
			if rel != "." {
				if err = root.MkdirAll(rel, 0755); err != nil {
					return err
				}
			}
		} else {
			want[k] = true
			if o.CacheDir != "" {
				// A worker owns one slot. Never carry over old part checksums.
				cache[k] = &item{File: src[k], partSize: PackLimit}
			}
		}
	}
	var slots chan struct{}
	write := func(ctx context.Context, k string, copyTo func(io.Writer) error) error {
		if slots != nil {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		v := src[k]
		name := relative(k)
		temp := name
		mode := fs.FileMode(0644)
		if v.Executable {
			mode = 0755
		}
		createMode := mode
		if stage == "" {
			temp = filepath.Join(filepath.Dir(name), ".packfs-"+Token())
			createMode = 0600
		}
		f, e := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, createMode)
		if e != nil {
			return e
		}
		h := sha256.New()
		dst := checkoutWriter{ctx: ctx, dst: io.MultiWriter(f, h), left: v.Size}
		e = copyTo(&dst)
		if e == nil && dst.left != 0 {
			e = io.ErrUnexpectedEOF
		}
		if e == nil && hex.EncodeToString(h.Sum(nil)) != v.Digest {
			e = errors.New("download checksum mismatch")
		}
		if e == nil && stage == "" {
			e = f.Chmod(mode)
		}
		if e == nil {
			e = ctx.Err()
		}
		if e == nil && o.CacheDir != "" {
			// Only stamp the verified handle, never a replacement at its path.
			// If rename changes its identity the next scan safely rehashes it.
			if info, err := f.Stat(); err == nil && info.Size() == v.Size {
				entry := cache[k]
				entry.modified = info.ModTime().UnixNano()
				entry.identity = identity(info)
			} else {
				cache[k].Digest = ""
			}
		}
		if closeErr := f.Close(); e == nil {
			e = closeErr
		}
		if stage == "" {
			if e == nil {
				e = root.Rename(temp, name)
			}
			if e != nil {
				root.Remove(temp)
			}
		}
		return e
	}
	var skipped int64
	for k, f := range src {
		if !f.Directory && !want[k] {
			skipped += f.Size
		}
	}
	full := o.Exclude == nil && len(want) > 8 && len(want)*4 >= len(src) && skipped <= plan.Bytes && skipped <= 8<<20
	var direct []string
	if remote != "/" || !strings.HasPrefix(rev, "arc-") || !full {
		for k := range want {
			if src[k].Size > SmallFile {
				direct = append(direct, k)
				delete(want, k)
				full = false
			}
		}
	}
	if full {
		// The map also tracks unchanged files in a full ZIP. Consume each
		// name once, even if its local copy needs no write.
		for k, f := range src {
			if !f.Directory && !want[k] {
				want[k] = false
			}
		}
	}
	if !full && len(want) < 3 {
		for k := range want {
			direct = append(direct, k)
		}
		want = nil
	}
	blobs := func(ctx context.Context, n int) error {
		return runWorkers(ctx, len(direct), n, func(ctx context.Context, i int) error {
			k := direct[i]
			return write(ctx, k, func(w io.Writer) error { return c.Download(ctx, k, rev, false, w) })
		})
	}
	archives := func(ctx context.Context) error {
		receive := func(names []string) error {
			var buf zipBuffer
			defer buf.close()
			var e error
			if full {
				e = c.Download(ctx, remote, rev, true, &buf)
			} else {
				e = c.DownloadSelection(ctx, Selection{remote, rev, names}, &buf)
			}
			if e != nil {
				return e
			}
			plan.Sent += buf.n
			z, e := zip.NewReader(buf.reader(), buf.n)
			if e != nil {
				return e
			}
			type job struct {
				k    string
				file *zip.File
			}
			jobs := make([]job, 0, len(z.File))
			for _, v := range z.File {
				if v.Mode().IsDir() {
					continue
				}
				if !v.Mode().IsRegular() || !Valid("/"+v.Name) {
					return Invalid
				}
				k := path.Join(remote, v.Name)
				changed, expected := want[k]
				if !expected || v.UncompressedSize64 != uint64(src[k].Size) {
					return Invalid
				}
				delete(want, k)
				if changed {
					jobs = append(jobs, job{k, v})
				}
			}
			return runWorkers(ctx, len(jobs), workers, func(ctx context.Context, i int) error {
				j := jobs[i]
				return write(ctx, j.k, func(w io.Writer) error {
					r, e := j.file.Open()
					if e != nil {
						return e
					}
					defer r.Close()
					buf := copyBuffers.Get().(*[32 << 10]byte)
					defer copyBuffers.Put(buf)
					_, e = io.CopyBuffer(w, io.LimitReader(r, src[j.k].Size+1), buf[:])
					return e
				})
			})
		}
		if full {
			if err := receive(nil); err != nil {
				return err
			}
		} else {
			names := make([]string, 0, len(want))
			for k := range want {
				names = append(names, k)
			}
			slices.Sort(names)
			for len(names) > 0 {
				size, n := 0, 0
				for n < len(names) && n < MaxEntries && size+len(names[n]) <= 1<<20 {
					size += len(names[n])
					n++
				}
				if n == 0 {
					return Invalid
				}
				if err := receive(names[:n]); err != nil {
					return err
				}
				names = names[n:]
			}
		}
		if len(want) > 0 {
			return io.ErrUnexpectedEOF
		}
		return nil
	}
	if workers > 1 && len(direct) > 0 && len(want) > 0 {
		// Reserve one slot for each ZIP request. During extraction both
		// paths share the worker limit, even if the direct requests finish.
		slots = make(chan struct{}, workers)
		group, child := errgroup.WithContext(ctx)
		group.Go(func() error { return blobs(child, workers-1) })
		group.Go(func() error { return archives(child) })
		err = group.Wait()
	} else if err = blobs(ctx, workers); err == nil && len(want) > 0 {
		err = archives(ctx)
	}
	if err != nil {
		return err
	}
	for _, k := range direct {
		plan.Sent += src[k].Size
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	slices.Reverse(remove)
	for _, k := range remove {
		if k == remote {
			return Invalid
		}
		if err = root.Remove(relative(k)); err != nil {
			return err
		}
	}
	if stage != "" {
		if err = root.Close(); err != nil {
			return err
		}
		if err = os.Chmod(stage, 0755); err != nil {
			return err
		}
		if err = os.Rename(stage, local); err != nil {
			return err
		}
		stage = ""
	}
	return nil
}
