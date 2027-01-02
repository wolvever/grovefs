package store

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
)

func TestSnapshotCreate(t *testing.T) {
	ctx := t.Context()
	const key = "source_code/projects/a/v1.zip"
	db := NewSimStore(46)
	data := bytes.Repeat([]byte("verified"), 8193)
	if err := CreateSnapshot(ctx, db, key, data); err != nil || db.Puts != 1 || db.Gets != 0 {
		t.Fatal("expected one create-only PUT", err)
	}
	for _, other := range [][]byte{data[:len(data)-1], append(bytes.Clone(data), 0), bytes.Repeat([]byte{'x'}, len(data))} {
		if err := CreateSnapshot(ctx, db, key, other); !errors.Is(err, Conflict) {
			t.Fatal("accepted different contents", err)
		}
	}
	if err := CreateSnapshot(ctx, db, key, data); err != nil {
		t.Fatal("identical retry", err)
	}
	db.DropAfterPutRate = 1
	if err := CreateSnapshot(ctx, db, "v2.zip", data); err != nil || db.LostReplies != 1 {
		t.Fatal("lost response", err)
	}
	db.FailPutRate = 1
	if err := CreateSnapshot(ctx, db, "absent.zip", data); !errors.Is(err, ErrSimInjected) {
		t.Fatal("confirmed absent object", err)
	}
}

func TestSnapshotConcurrent(t *testing.T) {
	const key = "source_code/projects/a/v1.zip"
	for _, db := range []Store{NewSimStore(46), Disk(t.TempDir())} {
		var wg sync.WaitGroup
		start := make(chan struct{})
		var results [12]error
		for i := range results {
			wg.Go(func() {
				<-start
				results[i] = CreateSnapshot(t.Context(), db, key, []byte{byte(i % 2)})
			})
		}
		close(start)
		wg.Wait()
		data, _, err := Read(t.Context(), db, key)
		if err != nil || len(data) != 1 || data[0] > 1 {
			t.Fatal("missing winner", err)
		}
		for i, err := range results {
			same := data[0] == byte(i%2)
			if same && err != nil || !same && !errors.Is(err, Conflict) {
				t.Fatalf("%T wrong result for writer %d: %v", db, i, err)
			}
		}
	}
}

func TestSnapshotDiskLinks(t *testing.T) {
	d := Disk(t.TempDir())
	if err := os.Mkdir(d.name("private"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("private", d.name("link")); err != nil {
		t.Skip("symlinks unavailable")
	}
	other := t.TempDir()
	if err := os.Symlink(other, d.name("outside")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.name("real.zip"), []byte("same"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.zip", d.name("linked.zip")); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"link/a/v1.zip", "outside/a/v1.zip", "linked.zip", "a/../v1.zip"} {
		if err := CreateSnapshot(t.Context(), d, key, []byte("same")); err == nil {
			t.Fatalf("accepted %s", key)
		}
	}
	for _, dir := range []string{d.name("private"), other} {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatal("wrote through symlink", err)
		}
	}
}

// A visible ZIP with the expected bytes still needs a durable directory
// entry. A retry must not turn a failed directory sync into success.
func TestSnapshotDirectorySync(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix directory permissions")
	}
	d := Disk(t.TempDir())
	const key = "releases/a/source/v1.zip"
	data := []byte("zip")
	if err := CreateSnapshot(t.Context(), d, key, data); err != nil {
		t.Fatal(err)
	}
	dir := d.name("releases")
	if err := os.Chmod(dir, 0300); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if f, err := os.Open(dir); err == nil {
		f.Close()
		t.Skip("can open an unreadable directory")
	}
	if _, err := os.Stat(d.name(key)); err != nil {
		t.Fatal("missing release", err)
	}
	if err := SyncPublished(d, key); !errors.Is(err, os.ErrPermission) {
		t.Fatal("skipped a parent", err)
	}
	if err := CreateSnapshot(t.Context(), d, key, data); !errors.Is(err, os.ErrPermission) {
		t.Fatal("acknowledged an unsynced release", err)
	}
}

type failedSnapshotRead struct {
	Store
	body io.ReadCloser
}

func (s failedSnapshotRead) Get(context.Context, string, int64, int64) (io.ReadCloser, string, error) {
	return s.body, "", nil
}

func TestSnapshotReadFailure(t *testing.T) {
	db := NewSimStore(46)
	data := []byte("archive")
	if err := Save(t.Context(), db, "v1.zip", data, ""); err != nil {
		t.Fatal(err)
	}
	fault := errors.New("verification failed")
	for _, body := range []io.ReadCloser{headBody{bytes.NewReader(data), fault}, io.NopCloser(io.MultiReader(bytes.NewReader(data), iotest.ErrReader(fault)))} {
		if err := CreateSnapshot(t.Context(), failedSnapshotRead{db, body}, "v1.zip", data); !errors.Is(err, fault) {
			t.Fatal("swallowed read failure", err)
		}
	}
}

func TestSnapshotCloudCreate(t *testing.T) {
	var puts atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || r.Header.Get("If-None-Match") != "*" || r.Header.Get("Content-Type") != "application/zip" {
			t.Errorf("unexpected snapshot request %s %s", r.Method, r.Header.Get("Content-Type"))
		}
		puts.Add(1)
		io.Copy(io.Discard, r.Body)
		w.Header().Set("ETag", `"opaque"`)
	}))
	defer h.Close()
	bos, err := NewBOS("test-bucket", h.URL, "test", "test")
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range []Store{bos, NewS3("test-bucket", "us-west-2", h.URL, "test", "test")} {
		if err := CreateSnapshot(t.Context(), db, "source_code/projects/a.zip", []byte("archive")); err != nil {
			t.Errorf("%T snapshot PUT failed: %T", db, err)
		}
	}
	if puts.Load() != 2 {
		t.Fatal("unexpected request count", puts.Load())
	}
}
