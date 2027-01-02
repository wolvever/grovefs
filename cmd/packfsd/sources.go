package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/server"
)

// Expand operator-supplied releases and targets once. A client cannot
// choose a bucket, template, application ID or business version ID.
type sourceRule struct {
	Root, SHA256, Key, Directory               string
	Mode, Bucket, SnapshotKey, SourceURLPrefix string
	Apps                                       sourceApps
	Releases                                   []struct{ App, SHA256, Key string }
}

// An explicit null or empty list must not grant access to all releases.
type sourceApps []string

func (a *sourceApps) UnmarshalJSON(data []byte) error {
	var ids []string
	if *a != nil || json.Unmarshal(data, &ids) != nil || len(ids) == 0 {
		return errors.New("expected one non-empty application list")
	}
	*a = ids
	return nil
}

func (c sourceRule) expand(app string) (string, string, error) {
	if app != "" && (!api.Valid("/"+app) || strings.ContainsAny(app, "/{}?#")) {
		return "", "", errors.New("expected a single application path segment")
	}
	root, ok := sourcePath(c.Root, app)
	if !ok || !api.Valid(root) {
		return "", "", errors.New("invalid source root or application")
	}
	dir := strings.TrimSuffix(c.Directory, "/")
	if c.Directory != "" {
		if dir == "" {
			return "", "", errors.New("invalid source directory")
		}
		// Keep legacy directory rules strict. Explicit modes may share
		// one flat directory with a different exact key per release.
		if c.Mode == "" || strings.ContainsAny(dir, "{}") {
			dir, ok = sourcePath(dir, app)
		}
		if !ok || !api.Valid("/"+dir) || strings.ContainsAny(dir, "?#") {
			return "", "", errors.New("invalid source directory")
		}
	}
	return root, dir, nil
}

func (c *sourceFile) parse(r io.Reader) (*sourceSnapshot, error) {
	var grants []sourceRule
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if d.Decode(&grants) != nil || grants == nil || d.Decode(new(any)) != io.EOF {
		return nil, errors.New("expected a list of source ZIP bindings")
	}
	roots := make(map[string]map[string]string)
	listed := 0
	for i := range grants {
		listed += len(grants[i].Apps)
	}
	targets := make(map[string]*tree.SnapshotTarget, listed)
	type grant struct {
		sum       string
		directory bool
	}
	keys := make(map[string]grant)
	add := func(root, sum, key string, directory bool) error {
		if !api.Valid(root) || !tree.ValidSource(sum, key) || strings.HasPrefix(key, c.prefix+"/") || key == c.prefix {
			return errors.New("expected an exact root, SHA-256 and relative ZIP key outside the PackFS namespace")
		}
		if roots[root] == nil {
			roots[root] = make(map[string]string)
		}
		// Only legacy exact grants may explicitly share a pinned archive.
		prev, used := keys[key]
		if roots[root][sum] != "" || used && (directory || prev.directory || prev.sum != sum) {
			return errors.New("duplicate or conflicting source ZIP binding")
		}
		roots[root][sum], keys[key] = key, grant{sum, directory}
		return nil
	}
	for _, g := range grants {
		write := g.Mode == "snapshot" || g.Mode == "hybrid"
		if g.Bucket != "" && g.Bucket != c.bucket {
			return nil, errors.New("source bucket must match the configured bucket")
		}
		if !write && (g.Mode != "" && g.Mode != "linked" || g.SnapshotKey != "" || g.SourceURLPrefix != "" || g.Apps != nil) {
			return nil, errors.New("expected linked, snapshot or hybrid mode with matching options")
		}
		if g.Key != "" || g.SHA256 != "" {
			if g.Directory != "" || g.Releases != nil || g.Apps != nil {
				return nil, errors.New("expected an exact source ZIP or directory releases")
			}
			if err := add(g.Root, g.SHA256, g.Key, false); err != nil {
				return nil, err
			}
		} else if !write && len(g.Releases) == 0 {
			return nil, errors.New("expected source ZIP releases")
		}
		// Normalize aliases once per rule. Application IDs cannot contain
		// braces and must never supply the version placeholder.
		g.Root = strings.ReplaceAll(g.Root, "{app_id}", "{app}")
		g.Directory = strings.ReplaceAll(g.Directory, "{app_id}", "{app}")
		g.SnapshotKey = strings.ReplaceAll(g.SnapshotKey, "{app_id}", "{app}")
		if write && !strings.Contains(g.SnapshotKey, "{version_id}") {
			return nil, errors.New("missing {version_id} in snapshotKey")
		}
		apps := g.Apps
		seen := make(map[string]bool)
		for _, v := range g.Releases {
			root, dir, err := g.expand(v.App)
			if err != nil || dir == "" {
				return nil, errors.New("expected matching root and directory")
			}
			if err := add(root, v.SHA256, dir+"/"+v.Key, true); err != nil {
				return nil, err
			}
			// Only infer writable IDs when there is no explicit list.
			if write && g.Apps == nil && !seen[v.App] {
				seen[v.App] = true
				apps = append(apps, v.App)
			}
		}
		if !write {
			continue
		}
		if len(apps) == 0 {
			apps = sourceApps{""}
		}
		for _, app := range apps {
			if g.Apps != nil && app == "" {
				return nil, errors.New("missing application ID")
			}
			root, dir, err := g.expand(app)
			if err != nil {
				return nil, err
			}
			if targets[root] != nil {
				return nil, errors.New("duplicate snapshot target for root")
			}
			pattern := g.SnapshotKey
			if app != "" {
				pattern = strings.ReplaceAll(pattern, "{app}", app)
			}
			if dir != "" && !strings.HasPrefix(pattern, dir+"/") {
				return nil, errors.New("snapshotKey must be under the source directory")
			}
			target, err := tree.NewSnapshotTarget(pattern, c.prefix, c.bucket, g.SourceURLPrefix, g.Mode == "snapshot")
			if err != nil {
				return nil, errors.New("expected a relative snapshotKey with one {version_id} and an optional HTTPS sourceURLPrefix")
			}
			targets[root] = target
		}
	}
	if len(targets) > 0 && len(keys) > 0 {
		// Protect every input key, even if an operator removes its object.
		reserved := make(map[string]bool, len(keys))
		for key := range keys {
			reserved[strings.ToLower(key)] = true
		}
		for _, t := range targets {
			t.ReservedKeys = reserved
		}
	}
	return &sourceSnapshot{roots: roots, targets: targets, cache: tree.NewCache(cacheLimit)}, nil
}

func sourcePath(pattern, app string) (string, bool) {
	if app == "" {
		return pattern, !strings.ContainsAny(pattern, "{}")
	}
	before, after, found := strings.Cut(pattern, "{app}")
	if !found || before != "" && !strings.HasSuffix(before, "/") || after != "" && !strings.HasPrefix(after, "/") {
		return "", false
	}
	p := before + app + after
	return p, !strings.ContainsAny(p, "{}")
}

type sourceSnapshot struct {
	targets map[string]*tree.SnapshotTarget
	roots   map[string]map[string]string
	cache   *tree.Cache
}

// Pin the open file so a later rename cannot reuse the cached file ID.
// An in-flight request retains its immutable snapshot until it finishes.
type sourceFile struct {
	path, prefix, bucket string
	mu                   sync.Mutex
	file                 *os.File
	info                 os.FileInfo
	active               *sourceSnapshot
	err                  error
}

func (c *sourceFile) close() {
	if c.file != nil {
		c.file.Close()
	}
}

func (c *sourceFile) load() (*sourceSnapshot, error) {
	info, err := os.Stat(c.path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular source ZIP bindings file")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.info != nil && os.SameFile(info, c.info) && info.Size() == c.info.Size() && info.ModTime().Equal(c.info.ModTime()) {
		return c.active, c.err
	}
	// OpenInRoot supports renaming an open file on Windows too.
	f, err := os.OpenInRoot(filepath.Dir(c.path), filepath.Base(c.path))
	if err != nil {
		return nil, err
	}
	info, err = f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	c.close()
	c.file, c.info = f, info
	c.active, c.err = c.parse(f)
	return c.active, c.err
}

func (c *sourceFile) handler(s server.Server) http.Handler {
	s.SourceZIPs = nil
	s.SnapshotTargets = nil
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reject unauthorized requests before touching the configuration.
		if s.Token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.Token)) != 1 {
			s.ServeHTTP(w, r)
			return
		}
		v, err := c.load()
		if err != nil {
			http.Error(w, "source ZIP configuration unavailable", http.StatusServiceUnavailable)
			return
		}
		current := s
		current.SourceZIPs = v.roots
		current.SnapshotTargets = v.targets
		root := r.Header.Get("X-PackFS-Root")
		if v.roots[root] != nil || v.targets[root] != nil {
			current.Cache = v.cache
		}
		current.ServeHTTP(w, r)
	})
}
