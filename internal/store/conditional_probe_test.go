package store

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	smithyhttp "github.com/aws/smithy-go/transport/http"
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

// Interrupt the first valid conditional replacement. A retry is safe only
// if both the original value and its condition are still current.
type probeInterrupt struct {
	*SimStore
	mode     string
	attempts int
}

func (s *probeInterrupt) Put(ctx context.Context, key string, r io.Reader, n int64, tag string) error {
	if tag == "" {
		err := s.SimStore.Put(ctx, key, r, n, tag)
		if s.mode == "damaged" && errors.Is(err, Conflict) {
			s.mu.Lock()
			s.objects[key].data[0] ^= 1 // Same tag, wrong bytes after a rejected create.
			s.mu.Unlock()
		}
		return err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	r = bytes.NewReader(data)
	if string(data) != "third" {
		if s.mode == "stale-drop" {
			return io.ErrUnexpectedEOF
		}
		return s.SimStore.Put(ctx, key, r, n, tag)
	}
	s.attempts++
	if s.attempts == 1 {
		switch s.mode {
		case "after":
			if err := s.SimStore.Put(ctx, key, r, n, tag); err != nil {
				return err
			}
			return io.ErrUnexpectedEOF
		case "changed":
			if err := Save(ctx, s.SimStore, key, []byte("first"), tag); err != nil {
				return err
			}
			return io.ErrUnexpectedEOF
		case "before":
			return &smithyhttp.RequestSendError{Err: errors.New("connection reset")}
		case "denied":
			return ErrSimInjected
		}
	}
	if s.mode == "persistent" {
		return io.ErrUnexpectedEOF
	}
	return s.SimStore.Put(ctx, key, r, n, tag)
}

func TestProbeInterruptedUpdate(t *testing.T) {
	for _, tc := range []struct {
		mode     string
		ok       bool
		attempts int
	}{
		{"damaged", false, 0}, {"before", true, 2}, {"after", true, 1}, {"changed", false, 1},
		{"persistent", false, 2}, {"denied", false, 1}, {"stale-drop", false, 1},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			db := &probeInterrupt{SimStore: NewSimStore(48), mode: tc.mode}
			err := Probe(t.Context(), db, "test/conditional")
			if (err == nil) != tc.ok || db.attempts != tc.attempts || db.ObjectCount("test/") != 0 {
				t.Fatalf("result %v attempts %d remaining %d", err, db.attempts, db.ObjectCount("test/"))
			}
		})
	}
}
