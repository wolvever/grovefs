package tree

import (
	"bytes"
	"context"
	"errors"
	"hash/crc32"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// Exit only the child, without running deferred cleanup. This tests process
// death and lock release on a live filesystem, not a power failure.
func TestDiskCommitCrash(t *testing.T) {
	const exit = 79
	const token = "update"
	key := partKey("11111111111111111111111111111111", 0)
	old, next := []byte("old"), []byte("new")
	node := func(dir string) Tree { return Tree{Root: "project", DB: store.Disk(dir), Keep: 4} }
	if phase := os.Getenv("PACKFS_TEST_COMMIT_EXIT"); phase != "" {
		tr := node(".")
		x, err := tr.Open(t.Context(), "")
		ok(t, err)
		verifyDiskFile(t, x, "/f", old)
		switch phase {
		case "before":
			file := api.File{Path: "/f", Size: int64(len(next)), Digest: api.Hash(next)}
			ok(t, x.Set(Entry{File: file, CRC: crc32.ChecksumIEEE(next), Data: []Segment{{Key: key, Length: file.Size}}}))
			_, err = x.commitWith(token, file.Digest, func(ctx context.Context) error {
				// The root lock is held until this callback returns.
				if err := store.Save(ctx, tr.DB, tr.Key(key), next, ""); err != nil {
					return err
				}
				os.Exit(exit)
				return nil
			})
			t.Fatal("did not exit before publication", err)
		case "after":
			_, err := tr.WriteContent(t.Context(), "/f", x.ID, token, false, bytes.NewReader(next))
			ok(t, err)
			os.Exit(exit)
		}
		t.Fatal("invalid crash phase")
	}

	bin, err := os.Executable()
	ok(t, err)
	for _, phase := range []string{"before", "after"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			dir := t.TempDir()
			tr := node(dir)
			first, err := tr.WriteContent(ctx, "/f", "0", "seed", false, bytes.NewReader(old))
			ok(t, err)

			cmd := exec.CommandContext(ctx, bin, "-test.run=^TestDiskCommitCrash$")
			cmd.Dir = dir
			cmd.Env = []string{"PACKFS_TEST_COMMIT_EXIT=" + phase}
			out, err := cmd.CombinedOutput()
			var stopped *exec.ExitError
			if !errors.As(err, &stopped) || stopped.ExitCode() != exit {
				t.Fatalf("child: %v %s", err, out)
			}

			tr = node(dir)
			x, err := tr.Open(ctx, "")
			ok(t, err)
			if phase == "before" {
				raw, _, err := store.Read(ctx, tr.DB, tr.Key(key))
				ok(t, err)
				if !bytes.Equal(raw, next) || x.ID != first.ID {
					t.Fatal("expected an unpublished payload")
				}
				verifyDiskFile(t, x, "/f", old)
			} else {
				verifyDiskFile(t, x, "/f", next)
			}
			retry, err := tr.WriteContent(ctx, "/f", first.ID, token, false, bytes.NewReader(next))
			ok(t, err)
			if phase == "after" && retry != x.Revision {
				t.Fatal("retry changed a committed revision")
			}
			tip, err := tr.Open(ctx, "")
			ok(t, err)
			if tip.Revision != retry || retry.Parent != first.ID || len(tip.Head.History) != 2 {
				t.Fatal("lost or duplicated revision")
			}
			verifyDiskFile(t, tip, "/f", next)
			base, err := tr.Open(ctx, first.ID)
			ok(t, err)
			verifyDiskFile(t, base, "/f", old)
			ok(t, tr.CheckContent(ctx))
		})
	}
}
