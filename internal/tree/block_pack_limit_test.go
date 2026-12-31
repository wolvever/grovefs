package tree

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/wolvever/packfs/internal/store"
)

type paddedBlockPack struct {
	store.Store
	key string
	src *bytes.Reader
}

func (p paddedBlockPack) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if key == p.key && off == 0 && n < 0 {
		return io.NopCloser(p.src), "", nil
	}
	return p.Store.Get(ctx, key, off, n)
}

func TestBlockPackReadLimit(t *testing.T) {
	ctx := t.Context()
	tr := Tree{DB: store.Disk(t.TempDir()), Root: "test"}
	data := bytes.Repeat([]byte("x"), 2*maxChunk)
	x := putDiskFiles(t, &tr, data)
	r, err := x.recipe(verifyDiskFile(t, x, "/a", data))
	ok(t, err)
	key := tr.Key(r.Blocks[0].Key)
	raw, _, err := store.Read(ctx, tr.DB, key)
	ok(t, err)
	// Preserve every referenced byte. A checksum alone would still pass.
	padded := make([]byte, maxBlockPack+1024)
	copy(padded, raw)
	src := bytes.NewReader(padded[:maxBlockPack])
	tr.DB = paddedBlockPack{tr.DB, key, src}
	ok(t, tr.CheckContent(ctx))
	src.Reset(padded)
	err = tr.CheckContent(ctx)
	if err == nil || !strings.Contains(err.Error(), "chunk pack exceeds") {
		t.Fatalf("oversized pack accepted or wrong error: %v", err)
	}
	if got := len(padded) - src.Len(); got != maxBlockPack+1 {
		t.Fatalf("read %d bytes of an oversized pack", got)
	}
}
