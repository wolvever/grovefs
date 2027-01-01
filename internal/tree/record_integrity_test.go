package tree

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestChangedStoredRequest(t *testing.T) {
	for _, kind := range []string{"head", "plan", "transplanted"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			db := store.NewSimStore(219)
			tr := Tree{DB: db, Root: "project", Keep: 3}
			rev, err := tr.WriteContent(ctx, "/keep", "0", "original", false, strings.NewReader("important"))
			ok(t, err)
			u := api.Upload{Operation: api.Operation{Path: "/", Base: rev.ID, Token: "request"}, Remove: []string{"/jeep"}}
			ticket, err := tr.Begin(ctx, u)
			ok(t, err)
			key := tr.Key(ticketKey(ticket.ID))
			if kind == "head" {
				key = tr.Key("head")
			}
			raw, _, err := store.Read(ctx, db, key)
			ok(t, err)
			altered := bytes.Replace(raw, []byte("/jeep"), []byte("/keep"), 1)
			if kind == "head" {
				altered = bytes.Replace(raw, []byte("original"), []byte("originaL"), 1)
			}
			if kind == "transplanted" {
				ticket.ID = ID()
				key, altered = tr.Key(ticketKey(ticket.ID)), raw
			} else if bytes.Equal(raw, altered) {
				t.Fatal("fixture did not change")
			}
			prior, err := tr.Open(ctx, "")
			ok(t, err)
			db.DeleteKeyRaw(key)
			ok(t, store.Save(ctx, db, key, altered, ""))
			writes := db.Puts
			if _, err := tr.Finish(ctx, ticket.ID); !errors.Is(err, errMetadata) || db.Puts != writes {
				t.Fatalf("changed request was trusted: %v, %d writes", err, db.Puts-writes)
			}
			if kind == "head" {
				for _, cause := range []error{Missing, Conflict} {
					if _, err := prior.resolveRetry("request", "hash", cause); !IsMetadataError(err) {
						t.Fatal("retry masked damaged head", err)
					}
				}
				if _, err := tr.Collect(ctx, db.Now()); !errors.Is(err, errMetadata) || db.Puts != writes {
					t.Fatal("collector accepted a changed receipt", err)
				}
			} else {
				x, err := tr.Open(ctx, "")
				ok(t, err)
				if x.ID != rev.ID {
					t.Fatal("advanced head")
				}
				verifyDiskFile(t, x, "/keep", []byte("important"))
			}
		})
	}
}

func TestRecordCompatibility(t *testing.T) {
	legacy := []byte(`{"kind":"sync","clientToken":"recordSHA256","expires":"2030-01-01T00:00:00Z"}`)
	if !validRecord("plan", legacy) {
		t.Fatal("rejected an old plan")
	}
	for _, invalid := range []string{`{"checkVersion" : 2}`, `{"recordSHA256":null}`, `{"check\u0056ersion":1}`} {
		if validRecord("plan", []byte(invalid)) {
			t.Fatal("accepted incomplete or unknown checksum")
		}
	}
	sealed := checkedRecord("plan", bytes.Clone(legacy))
	var previous session
	ok(t, json.Unmarshal(sealed, &previous))
	if previous.Token != "recordSHA256" || previous.Kind != "sync" || !validRecord("plan", sealed) {
		t.Fatal("old reader could not read new plan")
	}
	for i := range sealed {
		for bit := byte(1); bit != 0; bit <<= 1 {
			sealed[i] ^= bit
			if validRecord("plan", sealed) {
				t.Fatalf("accepted bit flip at byte %d mask %x", i, bit)
			}
			sealed[i] ^= bit
		}
	}
	for i := range sealed {
		if validRecord("plan", sealed[:i]) {
			t.Fatalf("accepted truncation to %d bytes", i)
		}
	}
}

func TestStoredViewDigest(t *testing.T) {
	view := View{Revision: api.Revision{ID: ID(), Parent: "0"}, Pages: []*Page{{Min: "/a", Max: "/c", Key: "pages/" + ID()}}}
	for _, legacy := range []bool{false, true} {
		raw := encodeViewBytes(view, false)
		if legacy {
			raw = encodeView(view)
		}
		var checked View
		ok(t, decodeView(raw, view.ID, &checked))
		if !legacy {
			raw = bytes.Replace(raw, []byte("/c"), []byte("/b"), 1)
			if err := decodeView(raw, view.ID, &checked); !errors.Is(err, errMetadata) {
				t.Fatal("accepted a changed range", err)
			}
		}
	}
}
