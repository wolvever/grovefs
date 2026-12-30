package main

import (
	"context"
	"errors"

	"github.com/spf13/cobra"
	"github.com/wolvever/packfs/sdk"
)

// Named snapshots are available only when testing an older server.
func addLegacyCommands(root *cobra.Command, add func(*cobra.Command, string, string, int, func(context.Context, *packfs.Client, []string) (any, error)) *cobra.Command) {
	snapshots := &cobra.Command{Use: "snapshot", Hidden: true, Short: "Keep a named revision beyond normal history retention (v1 only)"}
	root.AddCommand(snapshots)
	add(snapshots, "create NAME REVISION", "Keep a revision without copying its files", 2, func(ctx context.Context, c *packfs.Client, a []string) (any, error) {
		return c.CreateSnapshot(ctx, a[0], a[1])
	})
	add(snapshots, "list", "List snapshot names and revision IDs", 0, func(ctx context.Context, c *packfs.Client, a []string) (any, error) { return c.Snapshots(ctx) })
	add(snapshots, "delete NAME REVISION", "Drop the name only if its revision still matches", 2, func(ctx context.Context, c *packfs.Client, a []string) (any, error) {
		return nil, c.DeleteSnapshot(ctx, a[0], a[1])
	})
}

func applyLegacyBatch(ctx context.Context, c *packfs.Client, raw []byte, base, token string) (packfs.Revision, error) {
	var batch packfs.Batch
	if err := decodeBatch(raw, &batch); err != nil {
		return packfs.Revision{}, err
	}
	if base != "" {
		if batch.Base != "" && batch.Base != base {
			return packfs.Revision{}, errors.New("--base must match base in the file")
		}
		batch.Base = base
	}
	if token != "" {
		if batch.Token != "" && batch.Token != token {
			return packfs.Revision{}, errors.New("--client-token must match clientToken in the file")
		}
		batch.Token = token
	}
	return c.ApplyBatch(ctx, batch)
}
