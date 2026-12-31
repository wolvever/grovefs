package main

import (
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/tree"
)

// Require exact grants. A shared bucket prefix does not prove ownership.
func sourceBindings(file, prefix string) (map[string]map[string]string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var grants []struct{ Root, SHA256, Key string }
	if json.Unmarshal(b, &grants) != nil || len(grants) == 0 {
		return nil, errors.New("expected a nonempty list of source ZIP bindings")
	}
	roots := make(map[string]map[string]string)
	for _, g := range grants {
		if !api.Valid(g.Root) || !tree.ValidSource(g.SHA256, g.Key) || strings.HasPrefix(g.Key, prefix+"/") {
			return nil, errors.New("expected an exact root, SHA-256 and relative ZIP key outside the PackFS namespace")
		}
		if roots[g.Root] == nil {
			roots[g.Root] = make(map[string]string)
		}
		if roots[g.Root][g.SHA256] != "" {
			return nil, errors.New("duplicate source ZIP binding")
		}
		roots[g.Root][g.SHA256] = g.Key
	}
	return roots, nil
}
