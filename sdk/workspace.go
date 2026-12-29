package packfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
)

// CaptureOptions describes a push from one workspace generation.
type CaptureOptions struct {
	// Base defaults to the head read before capture. Use "0" for an empty root.
	Base, Token string
	// Changes lists known regular-file changes relative to the local directory.
	// A nil list captures the tree. An empty, non-nil list captures nothing.
	Changes []string
	// Delete removes missing files in the selected scope, as in Sync or SyncChanges.
	Delete bool
	// Sealed borrows an immutable directory provided by the caller, for example
	// a read-only volume snapshot. Keep it mounted and unchanged until Close.
	Sealed bool
	// TempDir is the parent of the private staging directory. The default is
	// os.TempDir(). Staging must be outside the source tree.
	TempDir string
	// Paths permits disjoint changes with Changes. ReuseFiles enables optional
	// file content reuse within this root. Both default to false.
	Paths, ReuseFiles bool
}

// WorkspaceCapture pins one upload to a client, scope and revision.
// Always call Close, including when the upload fails.
type WorkspaceCapture struct {
	mu          sync.Mutex
	client      *Client
	dir, remote string
	opts        CaptureOptions
	pending     pendingCommit
	done        *Plan
	closed      bool
}

// If the server published the revision but its response was lost, a fresh
// sync could see a stale base. Replay only the original commit request.
type pendingCommit struct {
	id      string
	receipt Completion
	plan    Plan
}

// Capture stages regular files and directories without following symlinks.
// Pause local writers until Capture returns. Metadata checks catch common
// concurrent edits but cannot provide a filesystem snapshot on a live tree.
// With Sealed the caller owns that consistency boundary and no copy is made.
func (c *Client) Capture(ctx context.Context, local, remote string, o CaptureOptions) (*WorkspaceCapture, error) {
	if local == "" || !Valid(remote) || o.Paths && o.Changes == nil {
		return nil, Invalid
	}
	if len(o.Changes) > MaxFiles {
		return nil, TooManyFiles
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if o.Base == "" {
		head, err := c.syncList(ctx, remote, "", "", 1)
		if err != nil {
			return nil, err
		}
		o.Base = head.Revision
	}
	if o.Base != "0" && !validID(o.Base) {
		return nil, Invalid
	}
	if o.Token == "" {
		o.Token = Token()
	}
	o.Changes = slices.Clone(o.Changes)
	for _, name := range o.Changes {
		if name == "" || !Valid("/"+name) || !Valid(path.Join(remote, name)) || !filepath.IsLocal(filepath.FromSlash(name)) {
			return nil, Invalid
		}
	}
	dir, err := filepath.Abs(local)
	if err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, Invalid
	}
	x := &WorkspaceCapture{client: c, dir: dir, remote: remote, opts: o}
	if o.Sealed {
		return x, nil
	}
	parent := o.TempDir
	if parent == "" {
		parent = os.TempDir()
	}
	parent, err = filepath.Abs(parent)
	if err != nil {
		return nil, err
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return nil, err
	}
	source, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	if rel, e := filepath.Rel(source, parent); e == nil && filepath.IsLocal(rel) {
		return nil, errors.New("capture staging must be outside the workspace")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if opened, e := root.Stat("."); e != nil || !os.SameFile(st, opened) {
		return nil, errors.New("workspace directory changed during capture")
	}
	x.dir, err = os.MkdirTemp(parent, "packfs-capture-")
	if err != nil {
		return nil, err
	}
	if err = x.stage(ctx, root); err == nil {
		if after, e := os.Lstat(dir); e != nil || !sameSource(st, after) {
			err = errors.New("workspace directory changed during capture")
		}
	}
	if err != nil {
		return nil, errors.Join(err, x.Close())
	}
	return x, nil
}

// Base returns the pinned revision, including "0" for an empty root.
func (x *WorkspaceCapture) Base() string { return x.opts.Base }

// Commit publishes the captured files once. After a lost reply, call Commit
// again on the same capture to retry the original ticket. Repeated calls after
// success return the same plan. The server can reject a stale base.
func (x *WorkspaceCapture) Commit(ctx context.Context) (Plan, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.closed || x.client == nil {
		return Plan{}, fs.ErrClosed
	}
	if x.done != nil {
		return *x.done, nil
	}
	o := Options{Base: x.opts.Base, Token: x.opts.Token, Delete: x.opts.Delete, Paths: x.opts.Paths, ReuseFiles: x.opts.ReuseFiles, pending: &x.pending}
	var plan Plan
	var err error
	if p := &x.pending; p.id != "" {
		plan = p.plan
		var rev Revision
		rev, err = x.client.CommitWith(ctx, p.id, p.receipt)
		if err == nil {
			plan.Revision = rev.ID
		}
	} else if x.opts.Changes != nil {
		plan, err = x.client.SyncChanges(ctx, x.dir, x.remote, x.opts.Changes, o)
	} else {
		plan, err = x.client.Sync(ctx, x.dir, x.remote, o)
	}
	if err == nil {
		x.pending = pendingCommit{}
		x.done = &plan
	}
	return plan, err
}

// Close waits for an active Commit and removes only the private staging copy.
func (x *WorkspaceCapture) Close() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.closed = true
	x.pending = pendingCommit{}
	if x.opts.Sealed || x.dir == "" {
		return nil
	}
	if err := os.RemoveAll(x.dir); err != nil {
		return err
	}
	x.dir = ""
	return nil
}

// Record directory stamps too. A rename or create can invalidate an
// otherwise consistent set of individually copied files.
func (x *WorkspaceCapture) stage(ctx context.Context, src *os.Root) error {
	dst, err := os.OpenRoot(x.dir)
	if err != nil {
		return err
	}
	defer dst.Close()
	seen := make(map[string]fs.FileInfo)
	files, dirs := 0, 0
	var regular []string
	visit := func(name string, leaf bool) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if old, ok := seen[name]; ok {
			if leaf && old != nil && old.IsDir() || !leaf && (old == nil || !old.IsDir()) {
				return Invalid
			}
			return nil
		}
		if name != "." && (!Valid("/"+name) || !Valid(path.Join(x.remote, name))) {
			return Invalid
		}
		local := filepath.FromSlash(name)
		info, e := src.Lstat(local)
		if e != nil {
			if leaf && x.opts.Delete && errors.Is(e, fs.ErrNotExist) {
				seen[name] = nil
				return nil
			}
			return e
		}
		seen[name] = info
		if info.IsDir() {
			if leaf {
				return fmt.Errorf("capture %q requires a full directory sync", name)
			}
			if dirs++; dirs > MaxDirectories+1 {
				return TooManyDirs
			}
			if name == "." {
				return nil
			}
			return dst.Mkdir(local, 0700)
		}
		if x.opts.Changes != nil && !leaf {
			return Invalid
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			rawTarget, err := src.Readlink(local)
			if err != nil {
				return err
			}
			slashTarget := filepath.ToSlash(rawTarget)
			if !SafeSymlink(x.remote, path.Join(x.remote, name), slashTarget) {
				delete(seen, name)
				return nil
			}
			if files++; files > MaxFiles {
				return TooManyFiles
			}
			return dst.Symlink(filepath.FromSlash(slashTarget), local)
		}
		if !info.Mode().IsRegular() {
			delete(seen, name)
			return nil
		}
		if files++; files > MaxFiles {
			return TooManyFiles
		}
		if info.Size() > MaxFileSize {
			return TooLarge
		}
		if len(x.opts.Changes) == 1 {
			return stageFile(ctx, src, dst, local, info)
		}
		regular = append(regular, name)
		return nil
	}
	if x.opts.Changes == nil {
		err = fs.WalkDir(src.FS(), ".", func(name string, d fs.DirEntry, e error) error {
			if e != nil {
				return e
			}
			return visit(name, false)
		})
		if err != nil {
			return err
		}
	} else {
		if err = visit(".", false); err != nil {
			return err
		}
		for _, name := range x.opts.Changes {
			for i, r := range name {
				if r == '/' {
					if err = visit(name[:i], false); err != nil {
						return err
					}
				}
			}
			if err = visit(name, true); err != nil {
				return err
			}
		}
	}
	// Directory creation and duplicate detection stay serial. Once all
	// parents exist, regular files can use independent copy workers.
	copyOne := func(ctx context.Context, i int) error {
		name := regular[i]
		return stageFile(ctx, src, dst, filepath.FromSlash(name), seen[name])
	}
	if err = runWorkers(ctx, len(regular), 4, copyOne); err != nil {
		return err
	}
	for name, old := range seen {
		if err := ctx.Err(); err != nil {
			return err
		}
		now, e := src.Lstat(filepath.FromSlash(name))
		if old == nil && errors.Is(e, fs.ErrNotExist) {
			continue
		}
		if e != nil || old == nil || !sameSource(old, now) {
			return fmt.Errorf("workspace path %q changed during capture", name)
		}
	}
	return nil
}

func sameSource(a, b fs.FileInfo) bool {
	return a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && identity(a) == identity(b) && os.SameFile(a, b)
}

func stageFile(ctx context.Context, src, dst *os.Root, name string, before fs.FileInfo) error {
	in, err := src.Open(name)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	if !sameSource(before, st) {
		return fmt.Errorf("workspace file %q changed during capture", name)
	}
	mode := fs.FileMode(0600)
	if before.Mode()&0111 != 0 {
		mode = 0700
	}
	out, err := dst.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	for left := before.Size(); left > 0; {
		if err = ctx.Err(); err != nil {
			break
		}
		n, e := io.CopyN(out, in, min(left, 1<<20))
		if e != nil {
			err = e
			break
		}
		left -= n
	}
	return errors.Join(err, out.Close())
}
