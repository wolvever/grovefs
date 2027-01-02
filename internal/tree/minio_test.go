package tree

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// This destructive test accepts a local binary only. Never use an existing
// service, bucket, data directory or credentials.
func localMinIO(t *testing.T) *store.S3 {
	t.Helper()
	bin := os.Getenv("PACKFS_TEST_MINIO")
	if bin == "" {
		t.Skip("set PACKFS_TEST_MINIO to the absolute path of the MinIO binary")
	}
	if !filepath.IsAbs(bin) {
		t.Fatal("expected an absolute path to MinIO")
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	ok(t, err)
	addr := l.Addr().String()
	ok(t, l.Close())
	dir, user, secret := t.TempDir(), ID()[:20], ID()
	cmd := exec.Command(bin, "server", "--address", addr, filepath.Join(dir, "data"))
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir, "MINIO_BROWSER=off", "MINIO_UPDATE=off",
		"MINIO_ROOT_USER=" + user, "MINIO_ROOT_PASSWORD=" + secret}
	ok(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	// Even a redirect or a proxy in the parent environment cannot change
	// the TCP destination of the readiness probe or SDK calls.
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "tcp4", addr)
		},
	}}
	t.Cleanup(client.CloseIdleConnections)
	url := "http://" + addr
	// A cold start on busy external storage can exceed a minute.
	deadline := time.Now().Add(2 * time.Minute)
	for {
		resp, err := client.Get(url + "/minio/health/ready")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("local MinIO did not become ready")
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Bucket creation can stall on a busy external disk even after the
	// readiness probe succeeds. Only the loopback test client uses this.
	client.Timeout = 30 * time.Second
	db := store.NewS3("packfs-"+ID(), "us-east-1", url, user, secret)
	opts := db.Client.Options()
	opts.HTTPClient = client
	db.Client = s3.New(opts)
	_, err = db.Client.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: &db.Bucket})
	ok(t, err)
	return db
}

func TestMinIORestoreFaults(t *testing.T) {
	db := localMinIO(t)
	ctx := t.Context()
	cold := Tree{DB: db, Root: "project", Keep: 3, GroupPages: true}
	warm := cold
	warm.Cache = NewCache(2 << 20)
	raw := storedSource(t, "old")
	first, err := warm.MergeZIP(ctx, "/", "0", "seed", bytes.NewReader(raw), api.Hash(raw))
	ok(t, err)
	tip, err := cold.WriteContent(ctx, "/main", first.ID, "edit", false, strings.NewReader("new"))
	ok(t, err)
	old, err := warm.Open(ctx, first.ID)
	ok(t, err)
	pack := verifyDiskFile(t, old, "/main", []byte("old"))
	current, err := warm.Open(ctx, "")
	ok(t, err)
	verifyDiskFile(t, current, "/main", []byte("new"))
	page, _, err := store.Read(ctx, db, cold.Key(current.Pages[0].Key))
	ok(t, err)
	restore := func(node *Tree) (api.Revision, error) {
		return node.Publish(ctx, tip.ID, "restore", api.RevisionRequest{Operations: []api.RevisionOperation{
			{Op: "copy", Path: "/", From: &api.RevisionSource{Path: "/", Revision: first.ID}, Overwrite: true},
		}})
	}
	for _, fault := range []struct {
		key  string
		data []byte
	}{
		{old.Pages[0].Key, page}, // valid replacement page with the same names
		{"views/" + first.ID, nil},
		{pack, nil},
		{"head", nil},
		{pack, raw[:1]},
		{pack, raw[:len(raw)-1]},
	} {
		key := cold.Key(fault.key)
		saved, tag, err := store.Read(ctx, db, key)
		ok(t, err)
		if fault.data == nil {
			ok(t, db.Delete(ctx, key))
		} else {
			ok(t, store.Save(ctx, db, key, fault.data, tag))
		}
		if fault.key == pack && fault.data != nil {
			if warm.CheckContent(ctx) == nil {
				t.Fatal("content check accepted truncated pack")
			}
		}
		for _, node := range []*Tree{&warm, &cold} {
			if _, err = restore(node); !IsMetadataError(err) {
				t.Fatalf("restore with damaged %s: %v", fault.key, err)
			}
			if fault.key == "head" {
				_, err = node.WriteContent(ctx, "/reset", "0", "reset", false, strings.NewReader("wrong"))
				if !IsMetadataError(err) {
					t.Fatal("lost head allowed root replacement", err)
				}
			}
		}
		if fault.data != nil {
			ok(t, db.Delete(ctx, key))
		}
		ok(t, store.Save(ctx, db, key, saved, ""))
		ok(t, cold.CheckContent(ctx))
	}
	recovered, err := restore(&cold)
	ok(t, err)
	retry, err := restore(&warm)
	ok(t, err)
	if recovered.Parent != tip.ID || retry != recovered {
		t.Fatal("wrong restore parent or duplicate publication")
	}
	for id, want := range map[string]string{"": "old", tip.ID: "new", first.ID: "old"} {
		tx, err := cold.Open(ctx, id)
		ok(t, err)
		verifyDiskFile(t, tx, "/main", []byte(want))
	}
}
