package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
)

func TestTransferCommands(t *testing.T) {
	root := command()
	for _, name := range []string{"capture", "import", "export"} {
		if _, _, err := root.Find([]string{name}); err == nil {
			t.Errorf("still accepts %q", name)
		}
	}
	for _, name := range []string{"upload", "download", "sync"} {
		cmd, _, err := root.Find([]string{name})
		if err != nil || cmd.Name() != name || cmd.Hidden {
			t.Fatalf("missing command %q: %v", name, err)
		}
		for flag, owner := range map[string]string{"extract": "upload", "zip": "download", "sealed": ""} {
			if (cmd.Flags().Lookup(flag) != nil) != (name == owner) {
				t.Errorf("unexpected flag set for %s --%s", name, flag)
			}
			if name == owner && !strings.Contains(cmd.UsageString(), "--"+flag) {
				t.Errorf("%s help omits --%s", name, flag)
			}
		}
	}
}

func TestDefaultFileWorkflow(t *testing.T) {
	token := packfs.Token()
	s := server.Server{DB: store.Disk(t.TempDir()), Token: token, Prefix: "cli-v2"}
	var legacy atomic.Bool
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v2/") {
			legacy.Store(true)
		}
		s.ServeHTTP(w, r)
	}))
	defer h.Close()
	t.Setenv("PACKFS_TOKEN", token)
	t.Setenv("PACKFS_URL", h.URL)

	t.Setenv("PACKFS_CACHE_DIR", t.TempDir())
	run := func(args ...string) []byte {
		t.Helper()
		cmd := command()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(args)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatalf("%s: %v", args[0], err)
		}
		return out.Bytes()
	}
	reject := func(args ...string) {
		t.Helper()
		cmd := command()
		cmd.SetArgs(args)
		if err := cmd.ExecuteContext(t.Context()); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	publish := func(args ...string) string {
		t.Helper()
		var v packfs.Revision
		if err := json.Unmarshal(run(args...), &v); err != nil || v.ID == "" {
			t.Fatal("expected committed revision", err)
		}
		return v.ID
	}
	empty := filepath.Join(t.TempDir(), "empty.zip")
	run("download", "/", empty, "--zip", "--base", "0")
	archive, err := zip.OpenReader(empty)
	if err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil || len(archive.File) != 0 {
		t.Fatal("expected a valid empty ZIP for the initial root", err)
	}
	publish("mkdir", "/src", "--base", "0")
	reject("download", "/", empty, "--zip", "--base", "0", "--overwrite")
	local := filepath.Join(t.TempDir(), "file.txt")
	save := func(s string) {
		t.Helper()
		if err := os.WriteFile(local, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save("before")
	first := publish("upload", local, "/src/file.txt")
	reject("cat", "/src")
	checkUnchanged := func(args ...string) {
		t.Helper()
		var plan packfs.Plan
		if err := json.Unmarshal(run(args...), &plan); err != nil || plan.Sent != 0 || plan.Added != 0 || plan.Revision != first {
			t.Fatalf("repeated transfer %v: %+v, %v", args, plan, err)
		}
	}
	checkUnchanged("upload", local, "/src/file.txt")
	checkUnchanged("download", "/src/file.txt", local, "--overwrite")
	reject("touch", "/src/file.txt")
	save("after")
	var op packfs.RevisionOperation
	if err := json.Unmarshal(run("revision", "stage", local, "/src/file.txt"), &op); err != nil {
		t.Fatal(err)
	}
	batch, err := json.Marshal(packfs.RevisionRequest{Operations: []packfs.RevisionOperation{op, {Op: "mkdir", Path: "/src/new"}}})
	if err != nil {
		t.Fatal(err)
	}
	request := filepath.Join(t.TempDir(), "revision.json")
	if err := os.WriteFile(request, batch, 0600); err != nil {
		t.Fatal(err)
	}
	apply := []string{"apply", request, "--base", first, "--client-token", "v2-replay"}
	second := publish(apply...)
	if replayed := publish(apply...); replayed != second {
		t.Fatal("retry published a different revision")
	}
	publish("restore", "/src", "--revision", first, "--base", second)
	if got := string(run("cat", "/src/file.txt")); got != "before" {
		t.Fatalf("unexpected restored content %q", got)
	}
	dst := filepath.Join(t.TempDir(), "file.txt")
	reject("download", "/src/file.txt", dst, "--base", second)
	run("download", "/src/file.txt", dst)
	restored, err := os.ReadFile(dst)
	if err != nil || string(restored) != "before" {
		t.Fatal("incorrect restored bytes", err)
	}
	var listing packfs.Listing
	if err := json.Unmarshal(run("ls", "/src", "--revision", second), &listing); err != nil ||
		listing.Revision != second || len(listing.Files) != 2 || listing.Files[0].Digest != packfs.Hash([]byte("after")) ||
		listing.Files[1].Path != "/src/new" || !listing.Files[1].Directory {
		t.Fatal("incorrect pinned listing", err)
	}
	z := filepath.Join(t.TempDir(), "src.zip")
	reject("download", "/src/file.txt", z, "--zip")
	reject("download", "/src", z, "--zip", "--base", second)
	reject("download", "/src", z, "--zip", "--base", second, "--revision", second)
	reject("download", "/src", z, "--zip", "--dry-run")
	reject("download", "/src", z, "--zip", "--exclude", "file.txt")
	run("download", "/src", z, "--zip", "--revision", second)
	reject("download", "/src", z, "--zip")
	raw, err := os.ReadFile(z)
	if err != nil || !bytes.HasPrefix(raw, []byte("PK")) {
		t.Fatal("expected ZIP output", err)
	}
	run("upload", z, "/src.zip")
	roundtrip := filepath.Join(t.TempDir(), "raw.zip")
	run("download", "/src.zip", roundtrip)
	if got, err := os.ReadFile(roundtrip); err != nil || !bytes.Equal(got, raw) {
		t.Fatal("raw transfer changed ZIP bytes", err)
	}
	run("upload", z, "/clone", "--extract", "--dry-run")
	reject("stat", "/clone")
	publish("mkdir", "/clone")
	publish("touch", "/clone/keep")
	run("upload", z, "/clone", "--extract")
	run("stat", "/clone/keep")
	run("stat", "/clone/new")
	if got := string(run("cat", "/clone/file.txt")); got != "after" {
		t.Fatalf("expected contents from the selected revision, got %q", got)
	}
	reject("upload", filepath.Dir(local), "/clone", "--extract")
	reject("upload", filepath.Dir(local), "/clone", "--extract", "--dry-run")
	reject("upload", local, "/clone", "--extract", "--overwrite")
	run("stat", "/clone/keep")
	run("download", "/src", z, "--zip", "--overwrite")
	run("upload", z, "/clone", "--extract", "--overwrite")
	reject("stat", "/clone/keep")
	reject("stat", "/clone/new")
	if got := string(run("cat", "/clone/file.txt")); got != "before" {
		t.Fatalf("expected replacement from the current tree, got %q", got)
	}
	reject("sync", filepath.Dir(local), "/work", "--base", second)
	run("sync", filepath.Dir(local), "/work")
	copyDir := filepath.Join(t.TempDir(), "copy")
	run("download", "/work", copyDir)
	if got, err := os.ReadFile(filepath.Join(copyDir, "file.txt")); err != nil || string(got) != "after" {
		t.Fatal("sync checkout failed", err)
	}
	publish("touch", "/src/empty")
	publish("mv", "/src/empty", "/src/moved")
	publish("cp", "/src/moved", "/src/empty")
	publish("rm", "/src/moved")
	publish("clear", "/src")
	publish("rmdir", "/src")
	if legacy.Load() {
		t.Fatal("default file or sync workflow reached a legacy route")
	}
}

func TestUploadMissingPathWithoutStat(t *testing.T) {
	token := packfs.Token()
	s := server.Server{DB: store.Disk(t.TempDir()), Token: token, Prefix: "new-path"}
	var stats atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/files/stat" {
			stats.Add(1)
		}
		s.ServeHTTP(w, r)
	}))
	defer h.Close()
	c, err := packfs.New(h.URL, token, "/")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Mkdir(t.Context(), "/existing", "0", ""); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "new")
	if err := os.WriteFile(name, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := c.Sync(t.Context(), name, "/new", packfs.Options{})
	if err != nil || plan.Added != 1 || stats.Load() != 0 {
		t.Fatalf("plan=%+v stat calls=%d err=%v", plan, stats.Load(), err)
	}
}

func TestDownloadPinnedListing(t *testing.T) {
	token := packfs.Token()
	s := server.Server{DB: store.Disk(t.TempDir()), Token: token, Prefix: "pinned"}
	origin := httptest.NewServer(s)
	defer origin.Close()
	c, err := packfs.New(origin.URL, token, "/")
	if err != nil {
		t.Fatal(err)
	}
	var rev packfs.Revision
	// More than eight files select the packed directory read.
	for _, name := range []string{"file", "other", "a", "b", "c", "d", "e", "f", "g"} {
		rev, err = c.WriteContent(t.Context(), "/dir/"+name, rev.ID, "", false, strings.NewReader(name), int64(len(name)))
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PACKFS_TOKEN", token)
	t.Setenv("PACKFS_CACHE_DIR", t.TempDir())
	for _, test := range []struct{ name, remote string }{
		{"directory", "/dir"}, {"file", "/dir/file"}, {"corrupt", "/dir/file"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				switch requests.Add(1) {
				case 1:
					if r.Method != "GET" || r.URL.Path != "/api/v2/files" || q.Get("recursive") != "true" || q.Get("path") != test.remote {
						t.Errorf("expected a recursive listing, got %s %v", r.Method, r.URL)
					}
				case 2:
					if r.Method != "GET" || r.URL.Path != "/api/v2/files/content" || q.Get("revision") != rev.ID || q.Get("path") != test.remote {
						t.Errorf("expected content pinned to %s, got %s %v", rev.ID, r.Method, r.URL)
					}
					if test.name == "corrupt" {
						w.Header().Set("X-PackFS-Revision", rev.ID)
						w.Header().Set("X-PackFS-SHA256", packfs.Hash([]byte("file")))
						w.Header().Set("Content-Type", "application/octet-stream")
						_, _ = w.Write([]byte("FAIL")) // Same length as "file".
						return
					}
				}
				s.ServeHTTP(w, r)
			}))
			defer h.Close()
			t.Setenv("PACKFS_URL", h.URL)
			dst := filepath.Join(t.TempDir(), "result")
			download := func() error {
				cmd := command()
				cmd.SetOut(&bytes.Buffer{})
				cmd.SetArgs([]string{"download", test.remote, dst})
				return cmd.ExecuteContext(t.Context())
			}
			err := download()
			if requests.Load() != 2 {
				t.Fatalf("expected two requests, got %d, err %v", requests.Load(), err)
			}
			if test.name == "corrupt" {
				if _, statErr := os.Stat(dst); err == nil || !os.IsNotExist(statErr) {
					t.Fatalf("bad checksum did not protect destination: %v, %v", err, statErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			file := dst
			if test.name == "directory" {
				file = filepath.Join(dst, "file")
				if got, err := os.ReadFile(filepath.Join(dst, "other")); err != nil || string(got) != "other" {
					t.Fatal("second file mismatch", err)
				}
			}
			if got, err := os.ReadFile(file); err != nil || string(got) != "file" {
				t.Fatal("downloaded file mismatch", err)
			}
			if err := os.WriteFile(file, []byte("local"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := download(); err == nil {
				t.Fatal("accepted an existing destination")
			}
			if got, err := os.ReadFile(file); err != nil || string(got) != "local" {
				t.Fatal("lost local edit", err)
			}
		})
	}
}

func TestInvalidZIPReplacement(t *testing.T) {
	token := packfs.Token()
	h := httptest.NewServer(server.Server{DB: store.Disk(t.TempDir()), Token: token, Prefix: "zip-validate"})
	defer h.Close()
	t.Setenv("PACKFS_TOKEN", token)
	t.Setenv("PACKFS_URL", h.URL)
	t.Setenv("PACKFS_CACHE_DIR", t.TempDir())
	c, err := packfs.New(h.URL, token, "/")
	if err != nil {
		t.Fatal(err)
	}
	before, err := c.WriteContent(t.Context(), "/src/keep", "0", "", false, strings.NewReader("old"), 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"escaping-link", "duplicate-directory", "invalid-checksum"} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			w := zip.NewWriter(&buf)
			switch name {
			case "invalid-checksum":
				dst, err := w.CreateRaw(&zip.FileHeader{Name: "bad", CompressedSize64: 3, UncompressedSize64: 3})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := dst.Write([]byte("bad")); err != nil {
					t.Fatal(err)
				}
			case "escaping-link":
				link := &zip.FileHeader{Name: "outside"}
				link.SetMode(os.ModeSymlink | 0777)
				dst, err := w.CreateHeader(link)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := dst.Write([]byte("../other")); err != nil {
					t.Fatal(err)
				}
			case "duplicate-directory":
				for range 2 {
					if _, err := w.Create("dir/"); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			src := filepath.Join(t.TempDir(), "invalid.zip")
			if err := os.WriteFile(src, buf.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			// --verify selects the same per-entry path as a large ZIP.
			for _, verify := range []bool{false, true} {
				args := []string{"upload", src, "/src", "--extract", "--overwrite"}
				if verify {
					args = append(args, "--verify")
				}
				cmd := command()
				cmd.SetArgs(args)
				if err := cmd.ExecuteContext(t.Context()); err == nil {
					t.Fatalf("accepted invalid ZIP with %v", args)
				}
				_, id, err := c.StatWithRevision(t.Context(), "/src/keep")
				if err != nil || id != before.ID {
					t.Fatalf("rejected ZIP changed the tree with %v: %q, %v", args, id, err)
				}
			}
		})
	}
}

func TestZIPConcurrentDestination(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "src.zip")
	revision := packfs.Token()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := os.WriteFile(dst, []byte("other writer"), 0600); err != nil {
			t.Error(err)
		}
		w.Header().Set("X-PackFS-Revision", revision)
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK\x05\x06" + strings.Repeat("\x00", 18)))
	}))
	defer h.Close()
	t.Setenv("PACKFS_TOKEN", packfs.Token())
	t.Setenv("PACKFS_URL", h.URL)
	cmd := command()
	cmd.SetArgs([]string{"download", "/", dst, "--zip", "--revision", revision})
	if err := cmd.ExecuteContext(t.Context()); err == nil {
		t.Fatal("overwrote a concurrent download")
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "other writer" {
		t.Fatal("lost the other writer's data", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatal("temporary ZIP left behind", err)
	}
}

func TestInterruptedZIPDownload(t *testing.T) {
	var sent atomic.Bool
	interrupted, short := packfs.Token(), packfs.Token()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/files/content" || r.URL.Query().Get("path") != "/src" {
			t.Errorf("unexpected request %v", r.URL)
		}
		revision := r.URL.Query().Get("revision")
		w.Header().Set("X-PackFS-Revision", revision)
		w.Header().Set("Content-Type", "application/zip")
		switch revision {
		case interrupted:
			w.Header().Set("Content-Length", "4096")
		case short:
			// A complete HTTP response can still be an incomplete ZIP.
			w.Header().Set("Content-Length", "2")
		default:
			t.Errorf("unexpected revision %q", revision)
		}
		sent.Store(true)
		_, _ = w.Write([]byte("PK"))
	}))
	defer h.Close()
	t.Setenv("PACKFS_TOKEN", packfs.Token())
	t.Setenv("PACKFS_URL", h.URL)
	dir := t.TempDir()
	dst := filepath.Join(dir, "src.zip")
	for wantFiles, existing := range []bool{false, true} {
		args := []string{"download", "/src", dst, "--zip"}
		if existing {
			if err := os.WriteFile(dst, []byte("previous"), 0600); err != nil {
				t.Fatal(err)
			}
			args = append(args, "--overwrite")
		}
		for _, revision := range []string{interrupted, short} {
			sent.Store(false)
			cmd := command()
			cmd.SetArgs(append(args, "--revision", revision))
			if err := cmd.ExecuteContext(t.Context()); err == nil || !sent.Load() {
				t.Fatalf("expected incomplete ZIP with %v, got %v", args, err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != wantFiles {
				t.Fatalf("unexpected files after incomplete download: %v, %v", entries, err)
			}
			if existing {
				if got, err := os.ReadFile(dst); err != nil || string(got) != "previous" {
					t.Fatal("incomplete download changed the destination", err)
				}
			}
		}
	}
}
