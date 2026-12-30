package tree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func TestSimDeterministicCampaign(t *testing.T) {
	seeds := 50
	if raw := os.Getenv("PACKFS_SIM_SEEDS"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			t.Fatalf("invalid PACKFS_SIM_SEEDS=%q", raw)
		}
		seeds = n
	}
	for i := range seeds {
		seed := uint64(i + 1)
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			runSimSeed(t, seed)
		})
	}
}

func runSimSeed(t *testing.T, seed uint64) {
	t.Helper()
	ctx := context.Background()
	sim := store.NewSimStore(seed)
	sim.DropAfterPutRate = 0.05
	sim.FailGetRate = 0.02

	rootKey := "sim/" + packfs.Hash([]byte("/project"))
	tr := &Tree{
		GroupPages: true,
		ChunkCloud: true,
		DB:         sim,
		Root:       rootKey,
		Keep:       12,
		Cache:      NewCache(2 << 20),
	}

	rng := rand.New(rand.NewPCG(seed, seed^0xa5a5a5a5a5a5a5a5))
	expected := map[string]map[string][]byte{}
	pinned := map[string]string{}
	headRev := "0"

	commitFile := func(path string, content []byte, token string) (string, error) {
		for range 6 {
			x, err := tr.Open(ctx, "")
			if err != nil {
				if errors.Is(err, store.ErrSimInjected) {
					continue
				}
				return "", err
			}
			hash := packfs.Hash([]byte(token + path + packfs.Hash(content)))
			if rev, err := x.Check(x.ID, token, hash); err != nil {
				if errors.Is(err, store.ErrSimInjected) {
					continue
				}
				return "", err
			} else if rev != nil {
				return rev.ID, nil
			}
			key := "uploads/" + ID() + "/0"
			if err := store.Save(ctx, sim, tr.Key(key), content, ""); err != nil && !errors.Is(err, store.ErrSimLostReply) {
				if errors.Is(err, store.ErrSimInjected) {
					continue
				}
				return "", err
			}
			if err := x.Set(Entry{
				File: packfs.File{Path: path, Size: int64(len(content)), Digest: packfs.Hash(content)},
				Data: []Segment{{Key: key, Length: int64(len(content))}},
			}); err != nil {
				if errors.Is(err, store.ErrSimInjected) {
					continue
				}
				return "", err
			}
			rev, err := x.Commit(token, hash)
			if err != nil {
				if errors.Is(err, store.ErrSimLostReply) {
					// Verify idempotency via token replay on next iteration.
					continue
				}
				if errors.Is(err, store.ErrSimInjected) || errors.Is(err, store.Conflict) {
					continue
				}
				return "", err
			}
			return rev.ID, nil
		}
		return "", errors.New("retries exhausted")
	}

	readFile := func(rev, path string) ([]byte, error) {
		for range 5 {
			x, err := tr.Open(ctx, rev)
			if err != nil {
				if errors.Is(err, store.ErrSimInjected) {
					continue
				}
				return nil, err
			}
			v, err := x.Lookup(path)
			if err != nil {
				if errors.Is(err, store.ErrSimInjected) {
					continue
				}
				return nil, err
			}
			var buf bytes.Buffer
			if err := x.File(&buf, v); err != nil {
				if errors.Is(err, store.ErrSimInjected) {
					continue
				}
				return nil, err
			}
			return buf.Bytes(), nil
		}
		return nil, errors.New("read retries exhausted")
	}

	currentState := map[string][]byte{}
	for step := range 18 {
		// Step 0 establishes the initial head cleanly; PackFS intentionally refuses
		// to recover an interrupted first commit without a published head.
		if step == 0 {
			sim.DropAfterPutRate = 0
		} else {
			sim.DropAfterPutRate = 0.05
		}
		name := fmt.Sprintf("/dir%d/file%d.txt", rng.IntN(3), rng.IntN(5))
		payload := []byte(fmt.Sprintf("seed=%d step=%d val=%d", seed, step, rng.IntN(1000)))
		token := fmt.Sprintf("tok-%d-%d", seed, step)
		rev, err := commitFile(name, payload, token)
		if err != nil {
			t.Fatalf("seed %d step %d commit failed: %v", seed, step, err)
		}
		currentState[name] = payload
		snap := make(map[string][]byte, len(currentState))
		for k, v := range currentState {
			snap[k] = v
		}
		expected[rev] = snap
		headRev = rev

		if step%5 == 2 {
			snapName := fmt.Sprintf("s%d", step)
			sim.DropAfterPutRate = 0
			sim.FailGetRate = 0
			if err := tr.Snapshot(ctx, packfs.Snapshot{Name: snapName, Revision: rev}, false); err != nil {
				t.Fatalf("seed %d snapshot %s failed: %v", seed, snapName, err)
			}
			pinned[snapName] = rev
			sim.DropAfterPutRate = 0.05
			sim.FailGetRate = 0.02
		}
		// Advance time periodically and simulate aborted multipart uploads.
		if step%6 == 5 {
			id, err := sim.Start(ctx, tr.Key("uploads/abort-me/0.blob"))
			if err != nil {
				t.Fatalf("start multipart: %v", err)
			}
			if err := sim.Abort(ctx, tr.Key("uploads/abort-me/0.blob"), id); err != nil {
				t.Fatalf("abort multipart: %v", err)
			}
			sim.Advance(3 * time.Hour)
		}
	}

	// Disable fault injection for deterministic maintenance & verification phase.
	sim.DropAfterPutRate = 0
	sim.FailGetRate = 0

	if sim.ActiveMultiparts() != 0 {
		t.Fatalf("seed %d leaked multiparts: %d", seed, sim.ActiveMultiparts())
	}

	if _, err := tr.Compact(ctx, 16<<20); err != nil {
		t.Fatalf("seed %d compact failed: %v", seed, err)
	}

	// Two-pass GC across virtual 26h window.
	if _, err := tr.Collect(ctx, sim.Now()); err != nil {
		t.Fatalf("seed %d GC pass 1 failed: %v", seed, err)
	}
	sim.Advance(26 * time.Hour)
	if _, err := tr.Collect(ctx, sim.Now()); err != nil {
		t.Fatalf("seed %d GC pass 2 failed: %v", seed, err)
	}

	if err := tr.Check(ctx); err != nil {
		t.Fatalf("seed %d Check after GC failed: %v", seed, err)
	}

	// Verify pinned snapshots survived retention expiry + GC.
	for snapName, rev := range pinned {
		for p, want := range expected[rev] {
			got, err := readFile(rev, p)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("seed %d snapshot %s (%s) path %s mismatch: err=%v", seed, snapName, rev, p, err)
			}
		}
	}
	// Verify current head contents.
	for p, want := range expected[headRev] {
		got, err := readFile("", p)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("seed %d head path %s mismatch: err=%v", seed, p, err)
		}
	}

	// Simulate missing head and RestoreHead from saved backup.
	savedHead, ok := sim.SaveHeadBytes(tr.Key("head"))
	if !ok {
		t.Fatalf("seed %d missing head bytes", seed)
	}
	sim.DeleteKeyRaw(tr.Key("head"))
	if err := tr.Check(ctx); err == nil {
		t.Fatalf("seed %d expected Check to fail with missing head", seed)
	}
	if err := tr.RestoreHead(ctx, savedHead); err != nil {
		t.Fatalf("seed %d RestoreHead failed: %v", seed, err)
	}
	if err := tr.Check(ctx); err != nil {
		t.Fatalf("seed %d Check after RestoreHead failed: %v", seed, err)
	}
	if sim.DeleteBatches == 0 {
		t.Fatalf("seed %d expected batched GC deletes", seed)
	}
}

func TestBlockPackCompactionAndConcurrentRetry(t *testing.T) {
	ctx := context.Background()
	sim := store.NewSimStore(123)
	tr := &Tree{
		GroupPages: true,
		ChunkCloud: true,
		DB:         sim,
		Root:       "cmp/" + packfs.Hash([]byte("/root")),
		Keep:       1, // Expire old revisions immediately so live check applies to head only.
		Cache:      NewCache(8 << 20),
	}

	// Build a direct recipe where pack holds 100 KiB live + 900 KiB dead trailing bytes.
	deadTail := bytes.Repeat([]byte("D"), 900<<10)
	liveChunk := bytes.Repeat([]byte("L"), packfs.MinChunk)
	var packBuf bytes.Buffer
	packBuf.Write(liveChunk)
	packBuf.Write(deadTail)
	packKey := "uploads/" + ID() + "/" + ID()
	if err := store.Save(ctx, sim, tr.Key(packKey), packBuf.Bytes(), ""); err != nil {
		t.Fatal(err)
	}
	r := recipe{
		FormatVersion: recipeVersion,
		Blocks:        []block{{Key: packKey, Hash: packfs.Hash(liveChunk), Offset: 0, Length: len(liveChunk), Size: len(liveChunk)}},
	}
	recKey := "uploads/" + ID() + "/" + ID() + ".blocks"
	if err := store.Save(ctx, sim, tr.Key(recKey), JSON(r), ""); err != nil {
		t.Fatal(err)
	}
	x, err := tr.Open(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := x.Set(Entry{
		File: packfs.File{Path: "/sparse.bin", Size: int64(len(liveChunk)), Digest: packfs.Hash(liveChunk)},
		Data: []Segment{{Key: recKey, Length: int64(len(liveChunk))}},
	}); err != nil {
		t.Fatal(err)
	}
	rev1, err := x.Commit("t1", "h1")
	if err != nil {
		t.Fatal(err)
	}

	m, err := tr.Compact(ctx, 16<<20)
	if err != nil {
		t.Fatal(err)
	}
	if m.Repacked != 1 || m.Written >= int64(packBuf.Len())/2 {
		t.Fatalf("expected fragmented .blocks pack repacked smaller, got %+v (orig=%d)", m, packBuf.Len())
	}
	if err := tr.Check(ctx); err != nil {
		t.Fatal(err)
	}
	// Verify file contents unchanged after .blocks compaction.
	x2, err := tr.Open(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	v, err := x2.Lookup("/sparse.bin")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := x2.File(&out, v); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), liveChunk) {
		t.Fatal("sparse.bin mismatch after compaction")
	}

	// Retain the compacted revision across all six competing commits.
	// With Keep=1 a writer can expire it before Snapshot reads the head.
	const writes = 6
	tr.Keep = writes + 1
	ref := packfs.Snapshot{Name: "keep-me", Revision: x2.ID}
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range writes {
			tx, err := tr.Open(ctx, "")
			if err != nil {
				t.Error(err)
				return
			}
			if err := tx.Set(Entry{File: packfs.File{Path: fmt.Sprintf("/c/%d", i), Size: 0, Digest: packfs.Hash(nil)}}); err != nil {
				t.Error(err)
				return
			}
			if _, err := tx.Commit(fmt.Sprintf("ct-%d", i), fmt.Sprintf("ch-%d", i)); err != nil && !errors.Is(err, store.Conflict) {
				t.Error(err)
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	})
	err = tr.Snapshot(ctx, ref, false)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.Snapshot(ctx, packfs.Snapshot{Name: ref.Name, Revision: rev1.ID}, false); !errors.Is(err, Conflict) {
		t.Fatalf("expected snapshot name conflict, got %v", err)
	}
}
