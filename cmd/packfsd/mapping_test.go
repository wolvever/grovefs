package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/server"
)

func TestSnapshotBindingReject(t *testing.T) {
	cfg := sourceFile{prefix: "packfs/v1"}
	for _, row := range []string{
		// A second list must not replace the set of writable IDs.
		`"root":"/apps/{app}","apps":["a"],"Apps":["b"],"snapshotKey":"projects/{app}/{version_id}.zip"`,
		// Expanding an ID must not create a placeholder.
		`"root":"/apps/{app}","apps":["_id"],"snapshotKey":"projects/{version{app}}.zip"`,
		`"root":"/apps/{app}","apps":["a","a"],"snapshotKey":"projects/{app}/{version_id}.zip"`,
		`"root":"/fixed","apps":[""],"snapshotKey":"projects/{version_id}.zip"`,
		`"root":"/apps/{app}","apps":["a"],"directory":"projects/{app}/","snapshotKey":"projects/{app}-other/{version_id}.zip"`,
		`"root":"/apps/{app}","apps":["a"],"directory":"projects/{app}/{app_id}","snapshotKey":"projects/{app}/{app_id}/{version_id}.zip"`,
		`"root":"/apps/{app}","apps":["a"],"snapshotKey":"projects/{app_id}/../other/{version_id}.zip"`,
	} {
		v, err := cfg.parse(strings.NewReader(`[{"mode":"hybrid",` + row + `}]`))
		if err == nil || v != nil {
			t.Errorf("accepted ambiguous mapping %s", row)
		}
	}
}

func TestSnapshotBindingScope(t *testing.T) {
	ctx := t.Context()
	cfg := sourceFile{prefix: "packfs/v1"}
	a, b := api.Hash([]byte("first")), api.Hash([]byte("second"))
	// Only the nested rule derives writable IDs from read grants. An app
	// with two retained inputs must still produce exactly one target.
	data := fmt.Sprintf(`[
      {"mode":"snapshot","root":"/nested/{app}","directory":"code/{app_id}/",
       "snapshotKey":"code/{app}/versions/{app_id}-{version_id}.zip",
       "releases":[{"app":"一","key":"v1.zip","sha256":%q},{"app":"一","key":"v2.zip","sha256":%q}]},
      {"mode":"hybrid","root":"/flat/{app_id}","directory":"code","apps":["one","two"],
       "snapshotKey":"code/{app}-{version_id}.zip",
       "releases":[{"app":"other","key":"reserved.zip","sha256":%q}]}
    ]`, a, b, a)
	bindings, err := cfg.parse(strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings.targets) != 3 || len(bindings.roots) != 2 || bindings.roots["/nested/一"][b] != "code/一/v2.zip" || bindings.roots["/flat/other"][a] != "code/reserved.zip" {
		t.Fatal("wrong read or write scope")
	}
	src := store.NewSimStore(47)
	s := server.Server{DB: store.NewSimStore(48), SourceDB: src, Prefix: cfg.prefix, SourceZIPs: bindings.roots, SnapshotTargets: bindings.targets}
	for _, root := range []string{"/nested/一", "/flat/one", "/flat/two", "/flat/other", "/flat/one/child"} {
		tr := s.Tree(root)
		r, err := tr.WriteContent(ctx, "/file", "0", "seed", false, strings.NewReader(root))
		if err != nil {
			t.Fatal(root, err)
		}
		switch root {
		case "/nested/一":
			if src.ObjectCount("code/一/versions/一-"+r.ID+".zip") != 1 {
				t.Fatal("wrong automatic key")
			}
		case "/flat/one", "/flat/two":
			res, err := tr.ExportSnapshot(ctx, r.ID, "v7")
			if err != nil || res.Key != "code/"+strings.TrimPrefix(root, "/flat/")+"-v7.zip" {
				t.Fatal(root, res.Key, err)
			}
		default:
			if _, err := tr.ExportSnapshot(ctx, r.ID, "v7"); err == nil {
				t.Fatal("granted release to another root", root)
			}
		}
	}
	if src.Puts != 3 {
		t.Fatal("unexpected external writes", src.Puts)
	}
}

// Compile this file in both revisions. Load includes JSON decoding,
// validation and target expansion. Lookup checks the cached file identity.
func BenchmarkSnapshotBindings(b *testing.B) {
	for _, mode := range []string{"hybrid", "snapshot"} {
		for _, n := range []int{1, 100, 1000, 10000} {
			b.Run(mode+"/"+strconv.Itoa(n), func(b *testing.B) {
				apps := make([]string, n)
				for i := range apps {
					apps[i] = strconv.Itoa(i)
				}
				data := fmt.Sprintf(`[{"mode":%q,"root":"/apps/{app_id}","directory":"source_code/projects/{app}","apps":["%s"],"snapshotKey":"source_code/projects/{app_id}/{version_id}.zip","sourceURLPrefix":"https://example.invalid"}]`, mode, strings.Join(apps, `","`))
				key := "/apps/" + apps[n-1]
				cfg := sourceFile{prefix: "packfs/v1", path: filepath.Join(b.TempDir(), "map.json")}
				defer cfg.close()
				if err := os.WriteFile(cfg.path, []byte(data), 0600); err != nil {
					b.Fatal(err)
				}
				b.Run("Load", func(b *testing.B) {
					for b.Loop() {
						v, err := cfg.parse(strings.NewReader(data))
						if err != nil || len(v.targets) != n || v.targets[key] == nil {
							b.Fatal("missing target", err)
						}
					}
				})
				b.Run("Lookup", func(b *testing.B) {
					prior, err := cfg.load()
					if err != nil || len(prior.targets) != n || prior.targets[key] == nil {
						b.Fatal("missing target", err)
					}
					for b.Loop() {
						v, err := cfg.load()
						if err != nil || v != prior || v.targets[key] != prior.targets[key] {
							b.Fatal("uncached or wrong target", err)
						}
					}
				})
			})
		}
	}
}
