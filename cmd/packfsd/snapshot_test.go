package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/server"
)

func TestSnapshotRules(t *testing.T) {
	c := sourceFile{prefix: "packfs/v1", bucket: "op-sourcecode"}
	rule := `{"root":"/apps/{app_id}","mode":"snapshot","apps":["a"],"bucket":"op-sourcecode","directory":"source_code/projects/{app_id}","snapshotKey":"source_code/projects/{app_id}/{version_id}.zip"}`
	for _, bad := range []string{
		rule + "," + rule,
		`{"root":"/a","mode":"snapshot","apps":null,"snapshotKey":"projects/{version_id}.zip"}`,
		`{"root":"/a","mode":"snapshot","snapshotKey":"PACKFS/V1/{version_id}.zip"}`,
		`{"root":"/a","mode":"snapshot","apps":[],"snapshotKey":"projects/{version_id}.zip"}`,
		`{"root":"/a","mode":"snapshot","snapshotKey":"projects/{version_id}.zip","sourceURLPrefix":"https://example.invalid/path"}`,
		`{"root":"/a","mode":"snapshot","snapshotKey":"projects/{version_id}.zip","sourceURLPrefix":"http://example.invalid"}`,
		strings.Replace(rule, "op-sourcecode", "other", 1),
		strings.Replace(rule, "snapshot", "linked", 1),
		strings.Replace(rule, "snapshot", "unknown", 1),
		strings.Replace(rule, `["a"]`, "[]", 1),
		strings.Replace(rule, `["a"]`, `["a/b"]`, 1),
		strings.Replace(rule, `["a"]`, `[".."]`, 1),
		strings.Replace(rule, "/apps/{app_id}", "/fixed", 1),
		strings.Replace(rule, "source_code/projects", "source_code/project", 1),
		strings.ReplaceAll(rule, "source_code/projects", "packfs/v1"),
		strings.Replace(rule, "{version_id}", "../outside/{version_id}", 1),
		strings.Replace(rule, "{version_id}", "{version_id}-{version_id}", 1),
		strings.Replace(rule, "{version_id}", "constant", 1),
		strings.Replace(rule, "{version_id}", "{other}/{version_id}", 1),
	} {
		if _, err := c.parse(strings.NewReader("[" + bad + "]")); err == nil {
			t.Fatal("accepted invalid snapshot rule", bad)
		}
	}
	if _, err := c.parse(strings.NewReader("[" + rule + "]")); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotRelease(t *testing.T) {
	ctx := t.Context()
	c := sourceFile{prefix: "packfs/v1", bucket: "op-sourcecode"}
	const dir = "source_code/projects/"
	const origin = "https://op-sourcecode.cdn.bcebos.com"
	sum := api.Hash([]byte("missing archive"))
	v, err := c.parse(strings.NewReader(`[{"root":"/apps/{app}","mode":"hybrid","apps":["a"],
		"directory":"source_code/projects","releases":[{"app":"b","key":"reserved.zip","sha256":"` + sum + `"}],
		"snapshotKey":"source_code/projects/{version_id}.zip","sourceURLPrefix":"https://op-sourcecode.cdn.bcebos.com/"}]`))
	if err != nil {
		t.Fatal(err)
	}
	if v.roots["/apps/b"][sum] != dir+"reserved.zip" || len(v.targets) != 1 || v.targets["/apps/a"] == nil {
		t.Fatal("a read grant expanded the set of writable roots")
	}
	src := store.NewSimStore(46)
	s := server.Server{DB: store.NewSimStore(47), SourceDB: src, SourceZIPs: v.roots, SnapshotTargets: v.targets, Prefix: c.prefix}
	rev, err := s.Tree("/apps/a").WriteContent(ctx, "/main", "0", "first", false, strings.NewReader("code"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []maintenance{
		{snapshot: "/apps/a"}, {versionID: "v7"}, {revision: rev.ID},
		{snapshot: "relative", revision: rev.ID},
		{check: "/apps/a", versionID: "v7"},
		{check: "/apps/a", revision: rev.ID, verifyContent: true},
		{check: "/apps/a", revision: rev.ID, backupDir: "d"},
		{snapshot: "/apps/a", revision: rev.ID, check: "/apps/a"},
		{replay: "/apps/a", revision: rev.ID, versionID: "v7"},
	} {
		if m.validate(0) == nil {
			t.Fatal("accepted invalid flags", m)
		}
	}
	// A missing original is still reserved for its owner, even across roots.
	var out bytes.Buffer
	for _, version := range []string{"reserved", "../other", "a/b", "v?x", "v#x"} {
		m := maintenance{snapshot: "/apps/a", revision: rev.ID, versionID: version}
		if m.run(ctx, s, nil, &out) == nil || out.Len() != 0 {
			t.Fatal("released invalid version", version)
		}
	}
	if src.Puts != 0 {
		t.Fatal("unexpected external write")
	}
	var m maintenance
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	m.register(fs)
	if err := fs.Parse([]string{"-snapshot", "/apps/a", "-revision", rev.ID, "-version-id", "版 100%"}); err != nil {
		t.Fatal(err)
	}
	if err := m.validate(fs.NArg()); err != nil {
		t.Fatal(err)
	}
	if err := m.run(ctx, s, nil, &out); err != nil {
		t.Fatal(err)
	}
	key := dir + "版 100%.zip"
	data, _, err := store.Read(ctx, src, key)
	if err != nil {
		t.Fatal(err)
	}
	var receipt map[string]string
	if err := json.Unmarshal(out.Bytes(), &receipt); err != nil || receipt["revision"] != rev.ID || receipt["key"] != key ||
		receipt["source_url"] != origin+"/"+dir+"%E7%89%88%20100%25.zip" || receipt["sha256"] != api.Hash(data) {
		t.Fatal("wrong snapshot receipt", out.String(), err)
	}
	ops := s.DB.(*store.SimStore)
	puts := ops.Puts + src.Puts
	check := maintenance{check: "/apps/a", revision: rev.ID, versionID: m.versionID}
	var verified bytes.Buffer
	if !check.readOnly() || check.validate(0) != nil {
		t.Fatal("invalid release check")
	}
	if err := check.run(ctx, s, nil, &verified); err != nil || !bytes.Equal(out.Bytes(), verified.Bytes()) || puts != ops.Puts+src.Puts {
		t.Fatal("release check", err)
	}
	check.versionID = "other"
	verified.Reset()
	if err := check.run(ctx, s, nil, &verified); err == nil || verified.Len() != 0 || puts != ops.Puts+src.Puts {
		t.Fatal("unexpected receipt or write for missing version", err)
	}
}

func TestSnapshotReload(t *testing.T) {
	dir := t.TempDir()
	c := sourceFile{path: filepath.Join(dir, "bindings.json"), prefix: "packfs/v1"}
	defer c.close()
	const rule = `[{"root":"/apps/{app}","apps":["a"],"mode":"snapshot","snapshotKey":"projects/{app}/{version_id}.zip"}]`
	replace := func(data string) {
		t.Helper()
		tmp := filepath.Join(dir, "next")
		if err := os.WriteFile(tmp, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, c.path); err != nil {
			t.Fatal(err)
		}
	}
	src := store.NewSimStore(46)
	s := server.Server{DB: store.NewSimStore(47), SourceDB: src, Prefix: c.prefix, Token: "snapshot-test"}
	h := c.handler(s)
	write := func(root, base string, status int) string {
		t.Helper()
		r := httptest.NewRequest("PUT", "/api/v2/files/content?path=/main&baseRevision="+base, strings.NewReader(base))
		r.Header.Set("Authorization", "Bearer "+s.Token)
		r.Header.Set("X-PackFS-Root", root)
		r.Header.Set("Idempotency-Key", "write-"+base)
		r.Header.Set("Content-Type", "application/octet-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatal(root, w.Code, w.Body.String())
		}
		return w.Header().Get("X-PackFS-Revision")
	}
	replace(rule)
	first := write("/apps/a", "0", 200)
	write("/apps/a/child", "0", 200)
	write("/apps/b", "0", 200)
	for _, next := range []string{"[]", strings.Replace(rule, "snapshot", "hybrid", 1), strings.Replace(rule, "projects", "archived", 1)} {
		replace(next)
		write("/apps/a", first, 500)
	}
	if src.Puts != 1 || src.ObjectCount("projects/a/"+first+".zip") != 1 {
		t.Fatal("unauthorized export or missing first ZIP")
	}
	replace(rule)
	second := write("/apps/a", first, 200)
	if first == second || src.Puts != 2 || src.ObjectCount("projects/a/"+second+".zip") != 1 {
		t.Fatal("did not resume automatic export after restoring the mapping")
	}
}
