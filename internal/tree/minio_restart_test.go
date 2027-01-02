package tree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/wolvever/packfs/internal/store"
)

type cancelReplicaHead struct {
	*store.S3
	head   string
	cancel context.CancelFunc
}

func (s cancelReplicaHead) Put(ctx context.Context, key string, r io.Reader, n int64, match string) error {
	if key == s.head {
		s.cancel()
	}
	return s.S3.Put(ctx, key, r, n, match)
}

// Simulate restarting the recovery client. Keep only the loopback store,
// trusted archives and independent receipts across attempts.
func TestMinIOReplicaRestart(t *testing.T) {
	ctx := t.Context()
	primary, replica := localMinIO(t), localMinIO(t)
	cold := func() *store.S3 {
		db := *replica
		opts := db.Client.Options()
		client := opts.HTTPClient.(*http.Client)
		transport := client.Transport.(*http.Transport).Clone()
		t.Cleanup(transport.CloseIdleConnections)
		opts.HTTPClient = &http.Client{Timeout: client.Timeout, Transport: transport}
		db.Client = s3.New(opts)
		return &db
	}
	src := Tree{DB: primary, Root: "restart"}
	head := src.Key("head")
	var full, delta bytes.Buffer
	base := func() *io.SectionReader {
		return io.NewSectionReader(bytes.NewReader(full.Bytes()), 0, int64(full.Len()))
	}
	const count = historyEntries + 3
	value := func(i int) string { return fmt.Sprintf("edit-%02d", i) }
	parent := "0"
	for i := range count {
		rev, err := src.WriteContent(ctx, "/main", parent, value(i), false, strings.NewReader(value(i)))
		ok(t, err)
		parent = rev.ID
		if i == 1 {
			ok(t, src.BackupMetadata(ctx, &full))
		}
	}
	ok(t, src.BackupMetadataSince(ctx, &delta, base()))
	tip, err := src.Open(ctx, "")
	ok(t, err)
	want, err := tip.History()
	ok(t, err)
	if len(tip.Head.Blocks) != 1 || len(want) != count {
		t.Fatal("expected one rotated block and all receipts")
	}
	block := src.Key(tip.Head.Blocks[0].Key)
	copyPayload := func(i int) {
		t.Helper()
		x, err := tip.At(want[i].ID)
		ok(t, err)
		key := src.Key(verifyDiskFile(t, x, "/main", []byte(value(count-1-i))))
		b, _, err := store.Read(ctx, primary, key)
		ok(t, err)
		ok(t, store.Save(ctx, replica, key, b, ""))
	}
	restore := func(ctx context.Context, db store.Store) error {
		node := Tree{DB: db, Root: src.Root}
		return node.RestoreMetadataWithBase(ctx, bytes.NewReader(delta.Bytes()), int64(delta.Len()), "", base())
	}
	unpublished := func() {
		t.Helper()
		node := Tree{DB: cold(), Root: src.Root}
		if _, err := node.Open(ctx, ""); !IsMetadataError(err) {
			t.Fatal("reader accepted incomplete replica", err)
		}
		if _, err := node.WriteContent(ctx, "/main", "0", "new", false, strings.NewReader("new")); !IsMetadataError(err) {
			t.Fatal("writer accepted incomplete replica", err)
		}
		if _, _, err := store.Read(ctx, node.DB, head); !errors.Is(err, Missing) {
			t.Fatal("unexpected partial publication", err)
		}
	}

	// Deliver newest first. The oldest file survives only in rotated history.
	for i := range count - 1 {
		copyPayload(i)
	}
	if err = restore(ctx, cold()); !errors.Is(err, Missing) {
		t.Fatal("accepted incomplete historical payloads", err)
	}
	unpublished()
	copyPayload(count - 1)
	if err = restore(ctx, lostRepairReply{cold(), block}); !errors.Is(err, store.ErrSimInjected) {
		t.Fatal("expected lost block reply", err)
	}
	unpublished()
	stop, cancel := context.WithCancel(ctx)
	defer cancel()
	if err = restore(stop, cancelReplicaHead{cold(), head, cancel}); !errors.Is(err, context.Canceled) {
		t.Fatal("expected cancellation before head publication", err)
	}
	unpublished()

	start := time.Now()
	if err = restore(ctx, lostRepairReply{cold(), head}); !errors.Is(err, store.ErrSimInjected) {
		t.Fatal("expected lost head reply", err)
	}
	published := time.Since(start)
	target := Tree{DB: cold(), Root: src.Root}
	cp, same, err := target.Checkpoint(ctx, io.NewSectionReader(bytes.NewReader(delta.Bytes()), 0, int64(delta.Len())), base())
	ok(t, err)
	if !same {
		t.Fatal("wrong checkpoint after lost reply")
	}
	ok(t, target.CheckAgainst(ctx, cp, true))
	got, err := target.History(ctx)
	ok(t, err)
	if !slices.Equal(got, want) {
		t.Fatal("wrong receipts after cold recovery")
	}
	t.Logf("replica receipts=%d cold_retry=%s retry_and_verify=%s", len(got), published, time.Since(start))

	// A delayed restore cannot undo a newer edit. The oldest retry still
	// resolves through the history block whose write response was lost.
	next, err := target.WriteContent(ctx, "/main", parent, "next", false, strings.NewReader("next"))
	ok(t, err)
	before, _, err := store.Read(ctx, replica, head)
	ok(t, err)
	if err = restore(ctx, cold()); !errors.Is(err, Conflict) {
		t.Fatal("late restore accepted a different head", err)
	}
	target.DB = cold()
	retry, err := target.WriteContent(ctx, "/main", "0", value(0), false, strings.NewReader(value(0)))
	ok(t, err)
	after, _, err := store.Read(ctx, replica, head)
	ok(t, err)
	if retry != want[count-1].Revision || !bytes.Equal(before, after) {
		t.Fatal("lost receipt or changed winning head")
	}
	x, err := target.Open(ctx, "")
	ok(t, err)
	if x.ID != next.ID || x.Parent != parent {
		t.Fatal("wrong winning edit")
	}
	verifyDiskFile(t, x, "/main", []byte("next"))
}
