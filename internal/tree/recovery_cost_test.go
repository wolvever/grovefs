package tree

import (
	"bytes"
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

type recoveryMeter struct {
	*store.SimStore
	read, written, lists atomic.Int64
}

type meteredBody struct {
	io.ReadCloser
	total *atomic.Int64
}

func (b meteredBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.total.Add(int64(n))
	return n, err
}

func (m *recoveryMeter) Get(ctx context.Context, k string, off, n int64) (io.ReadCloser, string, error) {
	r, tag, err := m.SimStore.Get(ctx, k, off, n)
	if err != nil {
		return nil, tag, err
	}
	return meteredBody{r, &m.read}, tag, nil
}

func (m *recoveryMeter) Put(ctx context.Context, k string, r io.Reader, n int64, tag string) error {
	err := m.SimStore.Put(ctx, k, r, n, tag)
	if err == nil {
		m.written.Add(n)
	}
	return err
}

func (m *recoveryMeter) Walk(ctx context.Context, p string, fn func(string, time.Time) error) error {
	m.lists.Add(1)
	return m.SimStore.Walk(ctx, p, fn)
}

// Count store calls (including misses) and body bytes, excluding transport
// headers and listing results. SimStore uses the untagged reservation path.
func TestRecoveryCost(t *testing.T) {
	ctx := t.Context()
	for _, route := range []string{"direct", "ticket"} {
		for _, cached := range []bool{false, true} {
			m := &recoveryMeter{SimStore: store.NewSimStore(1)}
			tr := Tree{DB: m, Root: "project", GroupPages: true}
			if cached {
				tr.Cache = NewCache(1 << 20)
			}
			var objects, stored int
			report := func(op string) {
				// Inspect the simulator directly, outside the counters.
				count, size := 0, 0
				ok(t, m.SimStore.Walk(ctx, tr.Key(""), func(k string, _ time.Time) error {
					b, _ := m.SaveHeadBytes(k)
					count++
					size += len(b)
					return nil
				}))
				lists := m.lists.Swap(0)
				// Route, cache enabled, step, GET, PUT, LIST, bytes read,
				// bytes written, net objects and net stored bytes.
				t.Logf("COST %s,%t,%s,%d,%d,%d,%d,%d,%d,%d", route, cached, op,
					m.Gets, m.Puts, lists, m.read.Swap(0), m.written.Swap(0), count-objects, size-stored)
				readOnly := op != "first" && op != "edit"
				if readOnly && m.Puts != 0 || op == "edit" && lists != 0 || m.Deletes != 0 {
					t.Fatal("unexpected store operation", route, cached, op)
				}
				m.Gets, m.Puts = 0, 0
				objects, stored = count, size
			}
			base := "0"
			for _, op := range []string{"first", "edit"} {
				body := bytes.Repeat([]byte{op[0]}, 4096)
				var rev api.Revision
				var err error
				if route == "direct" {
					rev, err = tr.WriteContent(ctx, "/a", base, op, false, bytes.NewReader(body))
				} else {
					f := api.File{Path: "/a", Size: int64(len(body)), Digest: api.Hash(body)}
					ticket, e := tr.Begin(ctx, api.Upload{
						Operation: api.Operation{Path: "/", Base: base, Token: op}, FileCount: 1,
						Parts: []api.Part{{Kind: "blob", File: &f, Size: f.Size, Digest: f.Digest}},
					})
					ok(t, e)
					ok(t, tr.Put(ctx, ticket.ID, 0, bytes.NewReader(body)))
					rev, err = tr.Finish(ctx, ticket.ID)
				}
				ok(t, err)
				if rev.Parent != base || rev.ID == base {
					t.Fatal("unexpected revision", rev)
				}
				base = rev.ID
				report(op)
				x, err := tr.Open(ctx, base)
				ok(t, err)
				verifyDiskFile(t, x, "/a", body)
				report("read-" + op)
			}
			ok(t, tr.Check(ctx))
			report("check")
			ok(t, tr.BackupMetadata(ctx, io.Discard))
			report("backup")
		}
	}
}
