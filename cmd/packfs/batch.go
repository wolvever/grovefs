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
	"github.com/wolvever/packfs/sdk"
)

func batchRunner(root *cobra.Command, base, token *string) func(context.Context, *packfs.Client, []string) (any, error) {
	return func(ctx context.Context, c *packfs.Client, args []string) (any, error) {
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
		if c.APIVersion() == "v1" {
			return applyLegacyBatch(ctx, c, raw, *base, *token)
		}
		var batch packfs.RevisionRequest
		if err := decodeBatch(raw, &batch); err != nil {
			return nil, err
		}
		return c.Publish(ctx, *base, *token, batch)
	}
}

func decodeBatch(raw []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("apply requires one JSON object")
	}
	return nil
}
