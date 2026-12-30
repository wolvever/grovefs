package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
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

func TestWorkspaceCapture(t *testing.T) {
	ctx := t.Context()
	token := packfs.Token()
	h := httptest.NewServer(server.Server{Token: token, DB: store.Disk(t.TempDir()), Prefix: "capture"})
	defer h.Close()
	c, e := packfs.New(h.URL, token, "/test")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(e)
	src, tmp := t.TempDir(), t.TempDir()
	file := func(path string) string { return filepath.Join(src, path) }
	write := func(path, data string) { must(os.WriteFile(file(path), []byte(data), 0700)) }
	check := func(rev, path, expect string) {
		t.Helper()
		var out bytes.Buffer
		must(c.Download(ctx, "/src/"+path, rev, false, &out))
		if out.String() != expect {
			t.Fatal(path, "unexpected bytes")
		}
	}
	capture := func(o packfs.CaptureOptions) *packfs.WorkspaceCapture {
		t.Helper()
		o.TempDir = tmp
		x, err := c.Capture(ctx, src, "/src", o)
		must(err)
		t.Cleanup(func() { must(x.Close()) })
		return x
	}
	must(os.Mkdir(file("app"), 0700))
	write("app/edit", "first")
	write("app/delete", "gone")
	write("keep", "old")
	x := capture(packfs.CaptureOptions{})
	if x.Base() != "0" {
		t.Fatal(x.Base())
	}
	write("app/edit", "second")
	write("keep", "new")
	must(os.Remove(file("app/delete")))
	first, e := x.Commit(ctx)
	must(e)
	check(first.Revision, "app/edit", "first")
	check(first.Revision, "app/delete", "gone")
	again, e := x.Commit(ctx)
	must(e)
	if again != first {
		t.Fatal(again)
	}
	must(x.Close())
	if _, err := x.Commit(ctx); !errors.Is(err, fs.ErrClosed) {
		t.Fatal(err)
	}
	if entries, e := os.ReadDir(tmp); e != nil || len(entries) != 0 {
		t.Fatal(entries, e)
	}

	names := []string{"app/edit", "app/delete", "app/edit"}
	y := capture(packfs.CaptureOptions{Changes: names, Delete: true})
	names[0] = "keep"
	if y.Base() != first.Revision {
		t.Fatal(y.Base())
	}
	write("app/edit", "third")
	write("app/delete", "restored")
	second, e := y.Commit(ctx)
	must(e)
	if second.Removed != 1 || second.Added != 1 {
		t.Fatal(second)
	}
	check(second.Revision, "app/edit", "second")
	check(second.Revision, "keep", "old")
	if _, e = c.Stat(ctx, "/src/app/delete", second.Revision); e == nil {
		t.Fatal("file still present")
	}
	must(y.Close())

	stale := capture(packfs.CaptureOptions{Base: first.Revision})
	if _, e = stale.Commit(ctx); e == nil {
		t.Fatal("published a stale capture")
	}
	must(stale.Close())
	none := capture(packfs.CaptureOptions{Changes: []string{}, Delete: true})
	empty, e := none.Commit(ctx)
	must(e)
	if empty.Revision != second.Revision || empty.Sent != 0 {
		t.Fatal(empty)
	}
	must(none.Close())

	sealed := capture(packfs.CaptureOptions{Sealed: true, Base: second.Revision})
	if entries, e := os.ReadDir(tmp); e != nil || len(entries) != 0 {
		t.Fatal(entries, e)
	}
	third, e := sealed.Commit(ctx)
	must(e)
	must(sealed.Close())
	check(third.Revision, "app/edit", "third")
	data, e := os.ReadFile(file("app/edit"))
	must(e)
	if string(data) != "third" {
		t.Fatal("capture removed the caller's snapshot")
	}
}

func TestCaptureLostReply(t *testing.T) {
	for name, changes := range map[string][]string{"full": nil, "known": {"a"}} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			token := packfs.Token()
			s := server.Server{DB: store.Disk(t.TempDir()), Token: token, Prefix: "replay"}
			var requests, commits atomic.Int32
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if strings.HasSuffix(r.URL.Path, "/commit") && commits.Add(1) == 1 {
					rr := httptest.NewRecorder()
					s.ServeHTTP(rr, r)
					if rr.Code/100 != 2 {
						t.Errorf("first commit failed: %d", rr.Code)
					}
					// The server published the revision. Simulate a lost
					// body or a valid JSON response with no revision ID.
					w.WriteHeader(rr.Code)
					if changes != nil {
						_, _ = w.Write([]byte("{}"))
					}
					return
				}
				s.ServeHTTP(w, r)
			}))
			defer h.Close()
			c, err := packfs.New(h.URL, token, "/test")
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err = os.WriteFile(filepath.Join(dir, "a"), []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			x, err := c.Capture(ctx, dir, "/", packfs.CaptureOptions{Changes: changes})
			if err != nil {
				t.Fatal(err)
			}
			defer x.Close()
			plan, err := x.Commit(ctx)
			if err == nil || plan.Sent == 0 || commits.Load() != 1 {
				t.Fatal(plan, err)
			}
			before := requests.Load()
			got, err := x.Commit(ctx)
			if err != nil {
				t.Fatal(err)
			}
			again, err := x.Commit(ctx)
			if err != nil || again != got || requests.Load() != before+1 || commits.Load() != 2 {
				t.Fatal("expected only a commit retry", got, again, err)
			}
			history, err := c.History(ctx)
			if err != nil || len(history) != 1 {
				t.Fatal(history, err)
			}
			plan.Revision = history[0].ID
			if got != plan {
				t.Fatal(got, plan)
			}
		})
	}
}

func TestCaptureCLI(t *testing.T) {
	token := packfs.Token()
	h := httptest.NewServer(server.Server{DB: store.Disk(t.TempDir()), Token: token, Prefix: "cmdcapture"})
	defer h.Close()
	t.Setenv("PACKFS_TOKEN", token)
	t.Setenv("PACKFS_URL", h.URL)
	dir := t.TempDir()
	for _, file := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(file), 0600); err != nil {
			t.Fatal(err)
		}
	}
	upload := func(args ...string) packfs.Plan {
		t.Helper()
		cmd := command()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(append([]string{"capture", dir, "/"}, args...))
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		var p packfs.Plan
		if err := json.Unmarshal(out.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	one := upload("--change", "a", "--base", "0")
	if one.Added != 1 {
		t.Fatal(one)
	}
	two := upload("--base", one.Revision, "--sealed")
	if two.Added != 1 || one.Revision == two.Revision {
		t.Fatal(two)
	}
	for _, name := range []string{"a", "c"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("changed"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	three := upload("--base", one.Revision, "--change", "a", "--change", "c", "--allow-disjoint", "--reuse-files")
	if three.Reused != 1 || three.Added != 2 || three.Revision == two.Revision {
		t.Fatal(three)
	}
}

func TestCaptureDeleteRequiresRetainedBase(t *testing.T) {
	ctx := t.Context()
	token := packfs.Token()
	h := httptest.NewServer(server.Server{DB: store.Disk(t.TempDir()), Token: token, Prefix: "delete-base"})
	defer h.Close()
	c, err := packfs.New(h.URL, token, "/")
	if err != nil {
		t.Fatal(err)
	}
	rev, err := c.Apply(ctx, "create", packfs.Operation{Path: "/other"})
	if err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{rev.ID, packfs.Token()} {
		x, err := c.Capture(ctx, t.TempDir(), "/", packfs.CaptureOptions{Base: base, Changes: []string{"missing"}, Delete: true})
		if err != nil {
			t.Fatal(err)
		}
		plan, err := x.Commit(ctx)
		if e := x.Close(); e != nil {
			t.Fatal(e)
		}
		if (err == nil) != (base == rev.ID) || plan.Removed != 0 {
			t.Fatal(base, plan, err)
		}
	}
}
