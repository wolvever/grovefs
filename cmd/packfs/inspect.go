package main

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/wolvever/packfs/sdk"
)

func addInspect(root *cobra.Command, add func(*cobra.Command, string, string, int, func(context.Context, *packfs.Client, []string) (any, error)) *cobra.Command) {
	var catRev, lines string
	var cat *cobra.Command
	cat = add(root, "cat PATH", "Read file bytes or selected UTF-8 lines", 1, func(ctx context.Context, c *packfs.Client, a []string) (any, error) {
		if !cat.Flags().Changed("lines") {
			file, id, err := c.StatWithRevision(ctx, a[0], catRev)
			if err != nil {
				return nil, err
			}
			if file.Directory {
				return nil, errors.New("cat requires a file. Use ls to inspect a directory")
			}
			return nil, c.Download(ctx, a[0], id, cat.OutOrStdout())
		}
		start, end, ok := strings.Cut(lines, ":")
		first, e1 := strconv.Atoi(start)
		last, e2 := strconv.Atoi(end)
		if !ok || e1 != nil || e2 != nil || first < 1 || last < first || last-first >= 1000 {
			return nil, errors.New("use --lines FIRST:LAST with 1 to 1000 lines, starting at 1")
		}
		data, e := c.ReadLines(ctx, a[0], catRev, first, last)
		if e != nil {
			return nil, e
		}
		_, e = cat.OutOrStdout().Write(data)
		return nil, e
	})
	cat.Flags().StringVar(&catRev, "revision", "", "Read this revision")
	cat.Flags().StringVar(&lines, "lines", "", "Inclusive FIRST:LAST in a UTF-8 file up to 1 MiB")

	var globRev string
	var globLimit int
	glob := add(root, "glob PATTERN", "Match absolute file paths. ** matches any directory depth", 1, func(ctx context.Context, c *packfs.Client, a []string) (any, error) {
		return c.Glob(ctx, a[0], globRev, globLimit)
	})
	glob.Flags().StringVar(&globRev, "revision", "", "Read this revision")
	glob.Flags().IntVar(&globLimit, "limit", 100, "Maximum matches (1-1000). Scans up to 16384 entries")

	var grepRev string
	var grepLimit int
	grep := add(root, "grep TEXT PATH", "Find literal text in UTF-8 files (up to 64 files, 1 MiB each, 8 MiB total)", 2, func(ctx context.Context, c *packfs.Client, a []string) (any, error) {
		return c.Grep(ctx, a[0], a[1], grepRev, grepLimit)
	})
	grep.Flags().StringVar(&grepRev, "revision", "", "Read this revision")
	grep.Flags().IntVar(&grepLimit, "limit", 100, "Maximum matches (1-1000). Scans up to 16384 entries")

	var historyRev string
	var historyLimit int
	history := add(root, "history FILE", "Show changes at one file path in recent retained revisions", 1, func(ctx context.Context, c *packfs.Client, a []string) (any, error) {
		return c.FileHistory(ctx, a[0], historyRev, historyLimit)
	})
	history.Flags().StringVar(&historyRev, "revision", "", "Read this revision")
	history.Flags().IntVar(&historyLimit, "limit", 20, "Maximum revisions to compare (1-100)")
}
