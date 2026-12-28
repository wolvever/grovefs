package main

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	g "github.com/wolvever/packfs/sdk"
)

func addInspect(root *cobra.Command, add func(*cobra.Command, string, string, int, func(context.Context, *g.Client, []string) (any, error)) *cobra.Command, rev *string) {
	var lines string
	var cat *cobra.Command
	cat = add(root, "cat PATH", "Read file bytes or selected UTF-8 lines", 1, func(ctx context.Context, c *g.Client, a []string) (any, error) {
		if !cat.Flags().Changed("lines") {
			return nil, c.Download(ctx, a[0], *rev, false, cat.OutOrStdout())
		}
		start, end, ok := strings.Cut(lines, ":")
		first, e1 := strconv.Atoi(start)
		last, e2 := strconv.Atoi(end)
		if !ok || e1 != nil || e2 != nil || first < 1 || last < first || last-first >= 1000 {
			return nil, errors.New("use --lines FIRST:LAST with 1 to 1000 lines, starting at 1")
		}
		data, e := c.ReadLines(ctx, a[0], *rev, first, last)
		if e != nil {
			return nil, e
		}
		_, e = cat.OutOrStdout().Write(data)
		return nil, e
	})
	cat.Flags().StringVar(&lines, "lines", "", "Inclusive FIRST:LAST in a UTF-8 file up to 1 MiB")
	var globLimit, grepLimit, historyLimit int
	glob := add(root, "glob PATTERN", "Match absolute file paths. ** matches any directory depth", 1, func(ctx context.Context, c *g.Client, a []string) (any, error) {
		return c.Glob(ctx, a[0], *rev, globLimit)
	})
	grep := add(root, "grep TEXT PATH", "Find literal text in UTF-8 files (up to 64 files, 1 MiB each, 8 MiB total)", 2, func(ctx context.Context, c *g.Client, a []string) (any, error) {
		return c.Grep(ctx, a[0], a[1], *rev, grepLimit)
	})
	history := add(root, "history FILE", "Show changes at one file path in recent retained revisions", 1, func(ctx context.Context, c *g.Client, a []string) (any, error) {
		return c.FileHistory(ctx, a[0], *rev, historyLimit)
	})
	for _, c := range []*cobra.Command{cat, glob, grep, history} {
		c.Flags().StringVar(rev, "revision", "", "Read this revision")
	}
	glob.Flags().IntVar(&globLimit, "limit", 100, "Maximum matches (1-1000). Scans up to 16384 entries")
	grep.Flags().IntVar(&grepLimit, "limit", 100, "Maximum matches (1-1000). Scans up to 16384 entries")
	history.Flags().IntVar(&historyLimit, "limit", 20, "Maximum revisions to compare (1-100)")
}
