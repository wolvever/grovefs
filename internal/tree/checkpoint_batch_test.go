package tree

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
)

// The member passes archive verification. On the next read only, make
// the view unreadable. Track active reads through all exits from Checkpoint.
type changedView struct {
	*bytes.Reader
	offset, peer          int64
	ready                 chan struct{}
	reads, others, active atomic.Int32
	cancel                context.CancelFunc
}

func (a *changedView) ReadAt(p []byte, off int64) (int, error) {
	a.active.Add(1)
	defer a.active.Add(-1)
	n, err := a.Reader.ReadAt(p, off)
	if off == a.peer && a.others.Add(1) == 2 {
		close(a.ready)
	}
	if n > 0 && off == a.offset && a.reads.Add(1) == 2 {
		// The first view cannot complete until the second is read.
		select {
		case <-a.ready:
		case <-time.After(5 * time.Second):
			return 0, io.ErrNoProgress
		}
		if a.cancel != nil {
			a.cancel()
		} else {
			p[0] ^= 1
		}
	}
	return n, err
}

func TestCheckpointViewBatch(t *testing.T) {
	ctx := t.Context()
	db := store.NewSimStore(42)
	x, _ := fragmentedSnapshot(t, db, 16)
	for range 36 {
		_, err := x.Commit(ID(), "edit")
		ok(t, err)
		x, err = x.Open(ctx, "")
		ok(t, err)
	}
	var buf bytes.Buffer
	ok(t, x.BackupMetadata(ctx, &buf))
	offset := func(i int) int64 {
		raw, _, err := store.Read(ctx, db, x.Key("views/"+x.Head.History[i].ID))
		ok(t, err)
		off := bytes.Index(buf.Bytes(), raw)
		if off < 0 {
			t.Fatal("missing view")
		}
		return int64(off)
	}
	for _, stop := range []bool{false, true} {
		ctx, cancel := context.WithCancel(ctx)
		r := &changedView{Reader: bytes.NewReader(buf.Bytes()), offset: offset(0), peer: offset(1), ready: make(chan struct{})}
		if stop {
			r.cancel = cancel
		}
		_, _, err := x.Checkpoint(ctx, io.NewSectionReader(r, 0, r.Size()), nil)
		cancel()
		if err == nil || !stop && !IsMetadataError(err) || r.reads.Load() != 2 || r.others.Load() != 2 || r.active.Load() != 0 {
			t.Fatalf("cancel=%v, reads=%d/%d active=%d error=%v", stop, r.reads.Load(), r.others.Load(), r.active.Load(), err)
		}
	}
}

// Build synthetic receipt chains using the production view and history
// encoders. The measured work includes both ZIP passes and a live head GET.
func BenchmarkCheckpointHistory(b *testing.B) {
	for _, count := range []int{1000, 10000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			ctx := b.Context()
			db := store.NewSimStore(42)
			x, _ := fragmentedSnapshot(b, db, 16)
			h := Head{History: make([]Receipt, count)}
			h.History[count-1] = x.Head.History[0]
			save := func(key string, data []byte) {
				if err := store.Save(ctx, db, x.Key(key), data, ""); err != nil {
					b.Fatal(err)
				}
			}
			v := x.View
			for i := count - 2; i >= 0; i-- {
				v.Parent, v.ID = v.ID, ID()
				h.History[i] = Receipt{Revision: v.Revision, Token: ID(), Hash: "edit"}
				save("views/"+v.ID, encodeViewBytes(v, true))
			}
			x.rotate(&h, save)
			_, tag, err := store.Read(ctx, db, x.Key("head"))
			if err != nil {
				b.Fatal(err)
			}
			if err := store.Save(ctx, db, x.Key("head"), storedHead(h), tag); err != nil {
				b.Fatal(err)
			}
			var buf bytes.Buffer
			if err := x.BackupMetadata(ctx, &buf); err != nil {
				b.Fatal(err)
			}
			src := io.NewSectionReader(bytes.NewReader(buf.Bytes()), 0, int64(buf.Len()))
			before, puts := db.Gets, db.Puts
			for b.Loop() {
				if _, same, err := x.Checkpoint(ctx, src, nil); err != nil || !same {
					b.Fatal("checkpoint changed", err)
				}
			}
			if db.Gets-before != int64(b.N) || db.Puts != puts {
				b.Fatal("unexpected store calls")
			}
			b.ReportMetric(1, "GET/op")
		})
	}
}
