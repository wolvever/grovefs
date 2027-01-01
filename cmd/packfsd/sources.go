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

// Expand operator-supplied releases once. No request path, ZIP member or
// bucket listing can create a grant for an application.
func sourceBindings(r io.Reader, prefix string) (map[string]map[string]string, error) {
	var grants []struct {
		Root, SHA256, Key, Directory string
		Releases                     []struct{ App, SHA256, Key string }
	}
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if d.Decode(&grants) != nil || grants == nil || d.Decode(new(any)) != io.EOF {
		return nil, errors.New("expected a list of source ZIP bindings")
	}
	roots := make(map[string]map[string]string)
	type grant struct {
		sum       string
		directory bool
	}
	keys := make(map[string]grant)
	add := func(root, sum, key string, directory bool) error {
		if !api.Valid(root) || !tree.ValidSource(sum, key) || strings.HasPrefix(key, prefix+"/") || key == prefix {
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
		if g.Directory == "" && g.Releases == nil {
			if err := add(g.Root, g.SHA256, g.Key, false); err != nil {
				return nil, err
			}
			continue
		}
		dir := strings.TrimSuffix(g.Directory, "/")
		if dir == "" || len(g.Releases) == 0 || g.SHA256 != "" || g.Key != "" {
			return nil, errors.New("expected a source directory with explicit ZIP releases")
		}
		for _, v := range g.Releases {
			if v.App != "" && (!api.Valid("/"+v.App) || strings.ContainsAny(v.App, "/{}?#")) {
				return nil, errors.New("expected a single application path segment")
			}
			root, ok := sourcePath(g.Root, v.App)
			folder, valid := sourcePath(dir, v.App)
			if !ok || !valid {
				return nil, errors.New("expected matching {app} segments in root and directory")
			}
			if err := add(root, v.SHA256, folder+"/"+v.Key, true); err != nil {
				return nil, err
			}
		}
	}
	return roots, nil
}

func sourcePath(pattern, app string) (string, bool) {
	if app == "" {
		return pattern, !strings.ContainsAny(pattern, "{}")
	}
	if !strings.Contains("/"+pattern+"/", "/{app}/") {
		return "", false
	}
	p := strings.Replace(pattern, "{app}", app, 1)
	return p, !strings.ContainsAny(p, "{}")
}

type sourceSnapshot struct {
	roots map[string]map[string]string
	cache *tree.Cache
}

// Pin the open file so a later rename cannot reuse the cached file ID.
// An in-flight request retains its immutable snapshot until it finishes.
type sourceFile struct {
	path, prefix string
	mu           sync.Mutex
	file         *os.File
	info         os.FileInfo
	active       *sourceSnapshot
	err          error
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
	roots, err := sourceBindings(f, c.prefix)
	c.active, c.err = &sourceSnapshot{roots, tree.NewCache(cacheLimit)}, err
	return c.active, c.err
}

func (c *sourceFile) handler(s server.Server) http.Handler {
	s.SourceZIPs = nil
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
		if v.roots[r.Header.Get("X-PackFS-Root")] != nil {
			current.Cache = v.cache
		}
		current.ServeHTTP(w, r)
	})
}
