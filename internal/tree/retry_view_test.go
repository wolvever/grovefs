package tree

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

func TestConcurrentRetryView(t *testing.T) {
	for _, warm := range []bool{false, true} {
		mode := "cold"
		if warm {
			mode = "warm"
		}
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			db := store.NewSimStore(40)
			tr := Tree{DB: db, Root: "retry"}
			if warm {
				tr.Cache = NewCache(2 << 20)
			}
			_, err := tr.WriteContent(ctx, "/a", "0", "seed", false, strings.NewReader("old"))
			ok(t, err)
			loser, err := tr.Open(ctx, "")
			ok(t, err)
			winner, err := tr.Open(ctx, "")
			ok(t, err)
			hash := api.Hash([]byte("same request"))
			rev, err := winner.Commit("edit", hash)
			ok(t, err)
			key := tr.Key("views/" + rev.ID)
			saved, _, err := store.Read(ctx, db, key)
			ok(t, err)
			ok(t, db.Delete(ctx, key))
			if _, err = loser.Commit("edit", hash); !IsMetadataError(err) {
				t.Fatalf("acknowledged a missing winning view: %v", err)
			}
			gets := db.Gets
			if _, err = loser.resolveRetry("another", hash, Conflict); !errors.Is(err, Conflict) || db.Gets != gets+1 {
				t.Fatal("ordinary conflict must only read the head", err, db.Gets-gets)
			}
			ok(t, store.Save(ctx, db, key, saved, ""))
			got, err := loser.resolveRetry("edit", hash, Conflict)
			ok(t, err)
			if got != rev {
				t.Fatal("lost the original receipt")
			}
		})
	}
}

func TestPartTerminalError(t *testing.T) {
	data := []byte("complete")
	part := api.Part{Size: int64(len(data)), Digest: api.Hash(data)}
	for _, err := range []error{io.ErrUnexpectedEOF, store.ErrSimInjected} {
		r := io.MultiReader(bytes.NewReader(data), iotest.ErrReader(err))
		if _, e := verifiedPart(r, part); e == nil {
			t.Fatalf("accepted a failed transfer: %v", err)
		}
	}
	got, err := verifiedPart(iotest.DataErrReader(bytes.NewReader(data)), part)
	ok(t, err)
	if !bytes.Equal(got, data) {
		t.Fatal("clean EOF changed the bytes")
	}
}
