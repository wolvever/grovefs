package main

import (
	"context"
	"errors"

	"github.com/spf13/cobra"
	"github.com/wolvever/packfs/sdk"
)

func addCapture(root *cobra.Command, add func(*cobra.Command, string, string, int, func(context.Context, *packfs.Client, []string) (any, error)) *cobra.Command, base, token *string) {
	var opts packfs.CaptureOptions
	cmd := add(root, "capture LOCAL REMOTE", "Stage and publish a workspace at a fixed revision", 2, func(ctx context.Context, c *packfs.Client, args []string) (any, error) {
		o := opts
		if o.Paths && o.Changes == nil {
			return nil, errors.New("--allow-disjoint requires --change")
		}
		o.Base, o.Token = *base, *token
		capture, err := c.Capture(ctx, args[0], args[1], o)
		if err != nil {
			return nil, err
		}
		plan, err := capture.Commit(ctx)
		return plan, errors.Join(err, capture.Close())
	})
	cmd.Long = "Pause writers while capturing a directory. By default, copy its contents to a private temporary directory before upload. Set --base to the revision you checked out. Without --base, capture uses the head at start."
	flags := cmd.Flags()
	flags.StringArrayVar(&opts.Changes, "change", nil, "Capture only this relative file path. Repeat for more files")
	flags.BoolVar(&opts.Delete, "delete", false, "Remove missing files within the capture scope")
	flags.BoolVar(&opts.Sealed, "sealed", false, "Use a caller-owned immutable directory without copying it")
	flags.BoolVar(&opts.Paths, "allow-disjoint", false, "Allow independent edits since --base. Requires --change")
	flags.BoolVar(&opts.ReuseFiles, "reuse-files", false, "Reuse verified file content when possible")
}
