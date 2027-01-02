package store

import (
	"context"
	"errors"
	"io"
	"testing"
)

// Emulate stores that implement only part of the conditional PUT contract.
type conditionalFault struct {
	*SimStore
	mode string
}

func (s conditionalFault) Put(ctx context.Context, key string, r io.Reader, n int64, tag string) error {
	if tag != "" && s.ObjectCount(key) == 0 {
		switch s.mode {
		case "missing":
			return s.SimStore.Put(ctx, key, r, n, "")
		case "no-quorum":
			return ErrSimInjected
		case "false-conflict":
			if err := s.SimStore.Put(ctx, key, r, n, ""); err != nil {
				return err
			}
			return Conflict
		case "404":
			return Missing
		}
	}
	err := s.SimStore.Put(ctx, key, r, n, tag)
	if s.mode == "late-write" && tag != "" && errors.Is(err, Conflict) {
		s.DeleteKeyRaw(key)
		if err := Save(ctx, s.SimStore, key, []byte("fourth"), ""); err != nil {
			return err
		}
	}
	return err
}

func TestProbeConditions(t *testing.T) {
	for _, mode := range []string{"strict", "404", "missing", "no-quorum", "false-conflict", "late-write"} {
		t.Run(mode, func(t *testing.T) {
			db := conditionalFault{NewSimStore(48), mode}
			err := Probe(t.Context(), db, "test/probe")
			if good := mode == "strict" || mode == "404"; (err == nil) != good {
				t.Fatalf("wrong probe verdict for %s: %v", mode, err)
			}
			if db.ObjectCount("test/") != 0 {
				t.Fatal("probe left objects")
			}
		})
	}
}
