package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"unicode/utf8"

	"github.com/spf13/cobra"
	g "github.com/wolvever/packfs/sdk"
)

func batchRunner(root *cobra.Command, base, token *string) func(context.Context, *g.Client, []string) (any, error) {
	return func(ctx context.Context, c *g.Client, args []string) (any, error) {
		r := root.InOrStdin()
		if args[0] != "-" {
			f, err := os.Open(args[0])
			if err != nil {
				return nil, err
			}
			defer f.Close()
			r = f
		}
		const maxJSON = 8 << 20
		raw, err := io.ReadAll(io.LimitReader(r, maxJSON+1))
		if err != nil {
			return nil, err
		}
		if len(raw) > maxJSON || !utf8.Valid(raw) {
			return nil, errors.New("apply requires a UTF-8 JSON file of at most 8 MiB")
		}
		var batch g.Batch
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err = dec.Decode(&batch); err != nil {
			return nil, err
		}
		if dec.Decode(new(any)) != io.EOF {
			return nil, errors.New("apply requires one JSON object")
		}
		if *base != "" {
			if batch.Base != "" && batch.Base != *base {
				return nil, errors.New("--base must match base in the file")
			}
			batch.Base = *base
		}
		if *token != "" {
			if batch.Token != "" && batch.Token != *token {
				return nil, errors.New("--client-token must match clientToken in the file")
			}
			batch.Token = *token
		}
		return c.ApplyBatch(ctx, batch)
	}
}
