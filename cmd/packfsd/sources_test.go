package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/server"
)

func sourceBindings(r io.Reader, prefix string) (map[string]map[string]string, error) {
	cfg, err := (&sourceFile{prefix: prefix}).parse(r)
	if err != nil {
		return nil, err
	}
	return cfg.roots, nil
}

func TestSourceBindings(t *testing.T) {
	digest := strings.Repeat("a", 64)
	p := filepath.Join(t.TempDir(), "sources.json")
	row := fmt.Sprintf(`{"root":"/a","key":"existing/v1.zip","sha256":%q}`, digest)
	for _, bad := range []string{row + "," + row, strings.Replace(row, "existing", "..", 1), strings.Replace(row, "existing", "packfs/v1", 1), strings.Replace(row, "existing", "https://other", 1), strings.Replace(row, "/a", "a", 1), strings.Replace(row, digest, "0", 1)} {
		if _, err := sourceBindings(strings.NewReader("["+bad+"]"), "packfs/v1"); err == nil {
			t.Fatal("accepted invalid binding")
		}
	}
	grants, err := sourceBindings(strings.NewReader("["+row+"]"), "packfs/v1")
	if err != nil || grants["/a"][digest] != "existing/v1.zip" || grants["/a/b"][digest] != "" {
		t.Fatal("wrong grants", err)
	}
	shared := row + "," + strings.Replace(row, "/a", "/b", 1)
	grants, err = sourceBindings(strings.NewReader("["+shared+"]"), "packfs/v1")
	if err != nil || grants["/b"][digest] != "existing/v1.zip" {
		t.Fatal("legacy explicit grants", err)
	}
	for _, m := range []maintenance{
		{replay: "/a"}, {revision: "abc"}, {recoverable: true}, {link: "/a", base: "abc", sha256: digest, recoverable: true},
		{replay: "/a", revision: "abc", file: p}, {replay: "/a", revision: "abc", gc: "/b"},
		{link: "/a", base: "0"}, {link: "/a", sha256: digest}, {base: "0"}, {salvage: "/a"}, {salvage: "/a", file: p, check: "/a"}, {backupDir: "dir", backup: "/a", file: p}, {backupDir: "dir", salvage: "/a"}} {
		if m.validate(0) == nil {
			t.Fatal("invalid flags", m)
		}
	}
}

func TestSourceDirectory(t *testing.T) {
	digest := strings.Repeat("a", 64)
	row := fmt.Sprintf(`{"root":"/apps/{app}","directory":"source_code/projects/{app}","releases":[{"app":"a","key":"v1.zip","sha256":%q}]}`, digest)
	for _, bad := range []string{
		row + "," + row, strings.Replace(row, "v1.zip", "../x.zip", 1),
		row + "," + strings.Replace(row, "/apps/", "/other/", 1),
		row + "," + strings.Replace(strings.Replace(row, "v1.zip", "v2.zip", 1), "projects", "other", 1),
		strings.Replace(row, "v1.zip", "/x.zip", 1),
		strings.Replace(row, "v1.zip", "https://other/f.zip", 1),
		strings.Replace(row, "v1.zip", "v1.zip?x.zip", 1),
		strings.Replace(row, `"a"`, `"a/b"`, 1), strings.Replace(row, `"a"`, `".."`, 1),
		strings.Replace(row, "projects/{app}", "projects", 1),
		strings.Replace(row, "apps/{app}", "apps/user-{app}", 1),
		strings.Replace(row, "source_code/projects", "packfs/v1", 1),
		strings.Replace(row, "releases", "release", 1),
		strings.Replace(row, `"releases"`, `"key":"a.zip","releases"`, 1),
	} {
		if _, err := sourceBindings(strings.NewReader("["+bad+"]"), "packfs/v1"); err == nil {
			t.Fatal("accepted invalid directory", bad)
		}
	}
	fixed := fmt.Sprintf(`{"root":"/fixed","directory":"existing/","releases":[{"key":"v2/project.zip","sha256":%q}]}`, digest)
	list, err := sourceBindings(strings.NewReader("["+row+","+fixed+"]"), "packfs/v1")
	if err != nil || len(list) != 2 || list["/apps/a"][digest] != "source_code/projects/a/v1.zip" ||
		list["/fixed"][digest] != "existing/v2/project.zip" {
		t.Fatal("wrong directory expansion", list, err)
	}
}

func TestLiveSourceDirectory(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, err := z.Create("main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(w, "verified"); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	sum := api.Hash(buf.Bytes())
	db := store.NewSimStore(1)
	src := store.NewSimStore(2)
	for _, app := range []string{"a", "b"} {
		if err = store.Save(ctx, src, "source_code/projects/"+app+"/v1.zip", buf.Bytes(), ""); err != nil {
			t.Fatal(err)
		}
	}
	cfg := sourceFile{path: filepath.Join(dir, "bindings.json"), prefix: "packfs/v1"}
	defer cfg.close()
	// Force equal timestamps, sizes and names across replacements.
	stamp := time.Unix(1700000000, 0)
	replace := func(body string) {
		t.Helper()
		next := filepath.Join(dir, "new")
		if err := os.WriteFile(next, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(next, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(next, cfg.path); err != nil {
			t.Fatal(err)
		}
	}
	row := func(app string) string {
		return fmt.Sprintf(`[{"root":"/apps/{app}","directory":"source_code/projects/{app}","releases":[{"app":%q,"key":"v1.zip","sha256":%q}]}]`, app, sum)
	}
	s := server.Server{DB: db, SourceDB: src, Prefix: cfg.prefix, Token: "source-test"}
	server := httptest.NewServer(cfg.handler(s))
	defer server.Close()
	read := func(app string, status int) {
		t.Helper()
		req, err := http.NewRequest("GET", server.URL+"/api/v2/files/content?path=/main", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-PackFS-Root", "/apps/"+app)
		if status == 206 || status == 500 {
			req.Header.Set("Range", "bytes=0-7")
		}
		req.Header.Set("Authorization", "Bearer "+s.Token)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status || (string(b) == "verified") != (status == 200 || status == 206) {
			t.Fatal(app, err, resp.StatusCode, string(b))
		}
	}
	publish := func(app string) {
		t.Helper()
		other := sourceFile{path: cfg.path, prefix: cfg.prefix}
		defer other.close()
		v, err := other.load()
		if err != nil {
			t.Fatal(err)
		}
		s.SourceZIPs = v.roots
		if _, err = s.Tree("/apps/"+app).LinkZIP(ctx, "0", sum); err != nil {
			t.Fatal(err)
		}
	}
	replace(row("a"))
	publish("a")
	read("a", 200)
	read("a", 206)
	// A pinned digest cannot authorize bytes cached under the previous key.
	if err := store.Save(ctx, src, "source_code/projects/a/v2.zip", []byte("damaged"), ""); err != nil {
		t.Fatal(err)
	}
	replace(strings.Replace(row("a"), "v1.zip", "v2.zip", 1))
	read("a", 500)
	replace(row("b"))
	publish("b")
	read("a", 500)
	read("b", 200)
	replace("{")
	read("b", 503)
	if err := os.Remove(cfg.path); err != nil {
		t.Fatal(err)
	}
	read("b", 503)
	replace(row("b"))
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			v, err := cfg.load()
			if err != nil || len(v.roots) != 1 || v.roots["/apps/b"][sum] != "source_code/projects/b/v1.zip" {
				t.Error("incomplete snapshot", err)
			}
		})
	}
	readers.Wait()
	read("b", 200)
	replace("[]")
	read("b", 500)
	read("unlinked", 404)
	replace("null")
	read("unlinked", 503)
}

func BenchmarkSourceBindings(b *testing.B) {
	for _, n := range []int{1, 100, 1000, 10000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			digest := strings.Repeat("a", 64)
			var rows []string
			for i := range n {
				rows = append(rows, fmt.Sprintf(`{"app":"%d","key":"v1.zip","sha256":%q}`, i, digest))
			}
			data := `[{"root":"/apps/{app}","directory":"source_code/projects/{app}","releases":[` + strings.Join(rows, ",") + `]}]`
			cfg := sourceFile{path: filepath.Join(b.TempDir(), "bindings.json"), prefix: "packfs/v1"}
			defer cfg.close()
			if err := os.WriteFile(cfg.path, []byte(data), 0600); err != nil {
				b.Fatal(err)
			}
			b.Run("Load", func(b *testing.B) {
				for b.Loop() {
					v, err := sourceBindings(strings.NewReader(data), cfg.prefix)
					if err != nil || len(v) != n {
						b.Fatal(err)
					}
				}
			})
			b.Run("Lookup", func(b *testing.B) {
				prior, err := cfg.load()
				if err != nil {
					b.Fatal(err)
				}
				for b.Loop() {
					v, err := cfg.load()
					if err != nil || v != prior || v.roots["/apps/0"][digest] != "source_code/projects/0/v1.zip" {
						b.Fatal("uncached or wrong binding", err)
					}
				}
			})
		})
	}
}
