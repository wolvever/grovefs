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

// The ZIP decoder writes through a hash and a file. Reuse the copy
// buffer across entries to save a 32 KiB allocation per name.
var checkoutBuffers = sync.Pool{New: func() any { return new([32 << 10]byte) }}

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

func (c *Client) pull(ctx context.Context, local, remote, rev string, src map[string]item, changed, remove []string, plan *Plan, allowFull bool, workers int) error {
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
		}
	}
	write := func(k string, copyTo func(io.Writer) error) error {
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
		e = copyTo(io.MultiWriter(f, h))
		if e == nil && hex.EncodeToString(h.Sum(nil)) != v.Digest {
			e = errors.New("download checksum mismatch")
		}
		if e == nil && stage == "" {
			e = f.Chmod(mode)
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
	full := allowFull && len(want) > 8 && len(want)*4 >= len(src) && skipped <= plan.Bytes && skipped <= 8<<20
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
	if err = runWorkers(ctx, len(direct), workers, func(ctx context.Context, i int) error {
		k := direct[i]
		return write(k, func(w io.Writer) error { return c.Download(ctx, k, rev, false, w) })
	}); err != nil {
		return err
	}
	for _, k := range direct {
		plan.Sent += src[k].Size
	}
	if full || len(want) >= 3 {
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
				k := path.Join(remote, v.Name)
				if !want[k] {
					continue
				}
				if v.UncompressedSize64 != uint64(src[k].Size) {
					return Invalid
				}
				jobs = append(jobs, job{k, v})
				delete(want, k)
			}
			return runWorkers(ctx, len(jobs), workers, func(_ context.Context, i int) error {
				j := jobs[i]
				return write(j.k, func(w io.Writer) error {
					r, e := j.file.Open()
					if e != nil {
						return e
					}
					defer r.Close()
					buf := checkoutBuffers.Get().(*[32 << 10]byte)
					defer checkoutBuffers.Put(buf)
					_, e = io.CopyBuffer(w, io.LimitReader(r, src[j.k].Size+1), buf[:])
					return e
				})
			})
		}
		if full {
			if err = receive(nil); err != nil {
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
				if err = receive(names[:n]); err != nil {
					return err
				}
				names = names[n:]
			}
		}
		if len(want) > 0 {
			return io.ErrUnexpectedEOF
		}
	} else {
		for k := range want {
			if err = write(k, func(w io.Writer) error { return c.Download(ctx, k, rev, false, w) }); err != nil {
				return err
			}
			plan.Sent += src[k].Size
		}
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
