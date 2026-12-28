package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/fsnotify/fsnotify"
	g "github.com/wolvever/packfs/sdk"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"time"
)

func watchSync(ctx context.Context, c *g.Client, local, remote string, o g.Options) error {
	if o.Pull || o.DryRun || o.Token != "" {
		return errors.New("--watch requires a push without --dry-run or --client-token")
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	w, e := fsnotify.NewWatcher()
	if e != nil {
		return e
	}
	defer w.Close()
	local, e = filepath.Abs(local)
	if e != nil {
		return e
	}
	out := json.NewEncoder(os.Stdout)
	full := func() error {
		e := filepath.WalkDir(local, func(p string, d os.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if !d.IsDir() {
				if p == local {
					return errors.New("--watch requires a directory")
				}
				return nil
			}
			rel, e := filepath.Rel(local, p)
			if e != nil {
				return e
			}
			if rel != "." && o.Exclude != nil && o.Exclude(filepath.ToSlash(rel)) {
				return filepath.SkipDir
			}
			return w.Add(p)
		})
		if e != nil {
			return e
		}
		opts := o
		// Events before startup or during an overflow are unknown.
		opts.Verify = true
		p, e := c.Sync(ctx, local, remote, opts)
		if e != nil {
			return e
		}
		o.Base = p.Revision
		return out.Encode(p)
	}
	if e = full(); e != nil {
		return e
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	rescan := time.NewTicker(15 * time.Minute)
	defer rescan.Stop()
	pending := map[string]bool{}
	reconcile := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case err, ok := <-w.Errors:
			if !ok {
				return nil
			}
			if !errors.Is(err, fsnotify.ErrEventOverflow) {
				return err
			}
			reconcile = true
		case ev, ok := <-w.Events:
			if !ok {
				return nil
			}
			if reconcile {
				continue
			}
			rel, err := filepath.Rel(local, ev.Name)
			if err != nil {
				return err
			}
			if rel == "." || !filepath.IsLocal(rel) || len(pending) >= 4096 {
				reconcile = true
				continue
			}
			if ev.Has(fsnotify.Remove | fsnotify.Rename) {
				if o.Delete {
					pending[filepath.ToSlash(rel)] = true
				} else if slices.Contains(w.WatchList(), ev.Name) {
					reconcile = true
				}
				continue
			}
			st, err := os.Lstat(ev.Name)
			if err != nil && !os.IsNotExist(err) || err == nil && st.IsDir() {
				reconcile = true
				continue
			}
			pending[filepath.ToSlash(rel)] = true
		case <-rescan.C:
			reconcile = true
		case <-tick.C:
			if len(pending) == 0 && !reconcile {
				continue
			}
			if !reconcile {
				var names []string
				for k := range pending {
					names = append(names, k)
				}
				p, err := c.SyncChanges(ctx, local, remote, names, o)
				if errors.Is(err, os.ErrNotExist) {
					reconcile = true
				} else if err != nil {
					return err
				} else if p.Added+p.Removed > 0 {
					o.Base = p.Revision
					if e = out.Encode(p); e != nil {
						return e
					}
				}
			}
			if reconcile {
				if e = full(); e != nil {
					return e
				}
				reconcile = false
			}
			clear(pending)
		}
	}
}
