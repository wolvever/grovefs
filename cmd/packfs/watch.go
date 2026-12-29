package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
	g "github.com/wolvever/packfs/sdk"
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
	watched := map[string]bool{}
	dropWatched := func(dir string) {
		delete(watched, dir)
		prefix := dir + string(filepath.Separator)
		for k := range watched {
			if strings.HasPrefix(k, prefix) {
				delete(watched, k)
			}
		}
	}
	full := func(verify, initial bool) error {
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
			if !watched[p] {
				if err := w.Add(p); err != nil {
					return err
				}
				watched[p] = true
			}
			return nil
		})
		if e != nil {
			return e
		}
		opts := o
		if verify {
			// Events before startup, during an overflow, or on periodic rescan are unknown.
			opts.Verify = true
		}
		p, e := c.Sync(ctx, local, remote, opts)
		if e != nil {
			return e
		}
		o.Base = p.Revision
		if initial || p.Added+p.Removed > 0 {
			return out.Encode(p)
		}
		return nil
	}
	if e = full(true, true); e != nil {
		return e
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	rescan := time.NewTicker(15 * time.Minute)
	defer rescan.Stop()
	pending := map[string]bool{}
	reconcile := false
	verifyFull := false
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
			verifyFull = true
		case ev, ok := <-w.Events:
			if !ok {
				return nil
			}
			if reconcile && verifyFull {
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
				if watched[ev.Name] {
					dropWatched(ev.Name)
					reconcile = true
				} else if o.Delete {
					pending[filepath.ToSlash(rel)] = true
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
			verifyFull = true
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
				if e = full(verifyFull, false); e != nil {
					return e
				}
				reconcile = false
				verifyFull = false
			}
			clear(pending)
		}
	}
}
