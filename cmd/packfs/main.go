package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/spf13/cobra"
	g "github.com/wolvever/packfs/sdk"
	"os"
	"strings"
)

func main() {
	if e := command().Execute(); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
func command() *cobra.Command {
	root := &cobra.Command{Use: "packfs", Short: "Manage source trees and immutable revisions", SilenceErrors: true, SilenceUsage: true}
	var scope, rev, base, token string
	var recursive bool
	o := g.Options{CacheDir: g.DefaultCacheDir()}
	flags := root.PersistentFlags()
	flags.StringVar(&scope, "root", "/", "Logical root, such as /apps/app-123")
	flags.StringVar(&token, "client-token", "", "Idempotency key for one write")
	flags.StringVar(&base, "base", "", "Expected current revision")
	add := func(parent *cobra.Command, use, help string, n int, fn func(context.Context, *g.Client, []string) (any, error)) *cobra.Command {
		c := &cobra.Command{Use: use, Short: help, Args: cobra.ExactArgs(n), RunE: func(cmd *cobra.Command, args []string) error {
			client, e := g.New(os.Getenv("PACKFS_URL"), os.Getenv("PACKFS_TOKEN"), scope)
			if e != nil {
				return e
			}
			out, e := fn(cmd.Context(), client, args)
			if e != nil {
				return e
			}
			if out != nil {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
			}
			return nil
		}}
		parent.AddCommand(c)
		return c
	}
	addCapture(root, add, &base, &token)
	add(root, "apply FILE", "Apply JSON write, mkdir and remove edits at a fixed base. Use - for stdin", 1, batchRunner(root, &base, &token))
	versioned := func(c *cobra.Command) { c.Flags().StringVar(&rev, "revision", "", "Read this revision") }
	for _, verb := range []string{"upload", "sync", "download", "import"} {
		var excludes []string
		var watch bool
		usage := verb + " LOCAL REMOTE"
		if verb == "download" {
			usage = verb + " REMOTE LOCAL"
		}
		c := add(root, usage, "Transfer a file or directory", 2, func(ctx context.Context, c *g.Client, a []string) (any, error) {
			if len(excludes) != 0 {
				for _, name := range excludes {
					if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\\") {
						return nil, errors.New("--exclude requires one file or directory name")
					}
				}
				o.Exclude = func(rel string) bool {
					for _, name := range excludes {
						if rel == name || strings.HasSuffix(rel, "/"+name) {
							return true
						}
					}
					return false
				}
			}
			o.Base = base
			o.Token = token
			o.Revision = rev
			if verb == "download" {
				o.Pull = true
				o.NoClobber = !o.Overwrite
				o.Overwrite = false
				return c.Sync(ctx, a[1], a[0], o)
			}
			if verb == "import" {
				return c.Import(ctx, a[0], a[1], o)
			}
			if watch {
				return nil, watchSync(ctx, c, a[0], a[1], o)
			}
			return c.Sync(ctx, a[0], a[1], o)
		})
		c.Flags().BoolVar(&o.Verify, "verify", false, "Recheck all bytes and rebuild the local index")
		c.Flags().IntVar(&o.Workers, "workers", 4, "Concurrent transfer and checkout workers (1-8)")
		c.Flags().IntVar(&o.ScanWorkers, "scan-workers", 0, "Concurrent local file inspections (1-16, 0 for automatic)")
		if verb != "download" {
			c.Flags().BoolVar(&o.ReuseFiles, "reuse-files", false, "Reuse verified identical files within this root")
			c.Flags().IntVar(&o.PartMiB, "part-mib", 0, "Preferred large file part size in MiB (5-64, default 64)")
		}
		if verb == "sync" {
			c.Flags().BoolVar(&watch, "watch", false, "Batch local edits and reconcile periodically")
			c.Flags().BoolVar(&o.Delete, "delete", false, "Remove destination entries absent from source")
			c.Flags().BoolVar(&o.Pull, "pull", false, "Read from the server")
			versioned(c)
		} else {
			c.Flags().BoolVar(&o.Overwrite, "overwrite", false, "Replace existing destination content")
		}
		if verb == "download" {
			versioned(c)
		}
		c.Flags().StringArrayVar(&excludes, "exclude", nil, "Skip this file or directory name at any depth. Repeat to exclude more names")
		c.Flags().BoolVar(&o.DryRun, "dry-run", false, "Show file, ZIP pack and blob counts without writing")
	}
	versioned(add(root, "export REMOTE ZIP", "Write a complete source archive", 2, func(ctx context.Context, c *g.Client, a []string) (any, error) {
		f, e := os.OpenFile(a[1], os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return nil, e
		}
		e = c.Download(ctx, a[0], rev, true, f)
		if err := f.Close(); e == nil {
			e = err
		}
		if e != nil {
			os.Remove(a[1])
		}
		return nil, e
	}))
	addInspect(root, add, &rev)
	var ls *cobra.Command
	ls = add(root, "ls PATH", "Stream the tree as one JSON listing. Discard partial output on error", 1, func(ctx context.Context, c *g.Client, a []string) (any, error) {
		return nil, c.WriteListing(ctx, a[0], rev, ls.OutOrStdout())
	})
	versioned(ls)
	versioned(add(root, "stat PATH", "Read file metadata", 1, func(ctx context.Context, c *g.Client, a []string) (any, error) { return c.Stat(ctx, a[0], rev) }))
	versioned(add(root, "changes PATH SINCE", "Compare two revisions", 2, func(ctx context.Context, c *g.Client, a []string) (any, error) {
		return c.Changes(ctx, a[0], a[1], rev)
	}))
	for _, verb := range []string{"mkdir", "touch", "rm", "rmdir", "clear", "mv", "cp", "restore"} {
		n := 1
		use := verb + " PATH"
		if verb == "mv" || verb == "cp" {
			n = 2
			use += " DEST"
		}
		cmd := add(root, use, "Change the working tree", n, func(ctx context.Context, c *g.Client, a []string) (any, error) {
			op := g.Operation{Path: a[0], Token: token, Base: base, Revision: rev}
			switch verb {
			case "mkdir", "touch":
				op.Directory = verb == "mkdir"
				return c.Apply(ctx, "create", op)
			case "cp", "mv":
				op.To = a[1]
				if verb == "mv" {
					return c.Apply(ctx, "move", op)
				}
				return c.Apply(ctx, "copy", op)
			case "restore":
				if rev == "" {
					return nil, errors.New("supply --revision")
				}
				op.To = a[0]
				op.Overwrite = true
				return c.Apply(ctx, "copy", op)
			default:
				// Keep the type check and delete on the same revision.
				var v g.File
				var e error
				if op.Base == "" {
					v, op.Base, e = c.StatWithRevision(ctx, op.Path)
				} else {
					v, e = c.Stat(ctx, op.Path, op.Base)
				}
				if e != nil {
					return nil, e
				}
				if v.Directory != (verb != "rm") {
					return nil, g.Invalid
				}
				op.ContentsOnly = verb == "clear"
				op.Recursive = recursive || op.ContentsOnly
				return c.Apply(ctx, "delete", op)
			}
		})
		if verb == "rmdir" {
			cmd.Flags().BoolVarP(&recursive, "recursive", "r", false, "Delete non-empty tree")
		}
		if verb == "restore" || verb == "cp" {
			versioned(cmd)
		}
	}
	snapshots := &cobra.Command{Use: "snapshot", Short: "Keep a named revision beyond normal history retention"}
	root.AddCommand(snapshots)
	add(snapshots, "create NAME REVISION", "Keep a revision without copying its files", 2, func(ctx context.Context, c *g.Client, a []string) (any, error) {
		return c.CreateSnapshot(ctx, a[0], a[1])
	})
	add(snapshots, "list", "List snapshot names and revision IDs", 0, func(ctx context.Context, c *g.Client, a []string) (any, error) { return c.Snapshots(ctx) })
	add(snapshots, "delete NAME REVISION", "Drop the name only if its revision still matches", 2, func(ctx context.Context, c *g.Client, a []string) (any, error) {
		return nil, c.DeleteSnapshot(ctx, a[0], a[1])
	})
	group := &cobra.Command{Use: "revision", Short: "Inspect history"}
	root.AddCommand(group)
	add(group, "list", "List retained revisions", 0, func(ctx context.Context, c *g.Client, a []string) (any, error) { return c.History(ctx) })
	add(group, "archive ID", "Save a durable source ZIP", 1, func(ctx context.Context, c *g.Client, a []string) (any, error) { return c.Freeze(ctx, a[0]) })
	add(group, "get ID", "Read one revision", 1, func(ctx context.Context, c *g.Client, a []string) (any, error) { return c.Revision(ctx, a[0]) })
	return root
}
