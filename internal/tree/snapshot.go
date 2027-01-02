package tree

import (
	"bytes"
	"context"
	"net/url"
	"strings"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// SnapshotTarget is an operator-selected object key, never a client path.
// A nonempty policy pins automatic exports across writers and restarts.
type SnapshotTarget struct {
	pattern, prefix, origin, policy string
	ReservedKeys                    map[string]bool // Lowercase source keys shared by all roots in this configuration.
}

const versionSlot = "{version_id}"

func NewSnapshotTarget(pattern, prefix, namespace, origin string, automatic bool) (*SnapshotTarget, error) {
	if strings.Count(pattern, versionSlot) != 1 || strings.ContainsAny(strings.Replace(pattern, versionSlot, "", 1), "{}") {
		return nil, Bad
	}
	if origin != "" {
		origin = strings.TrimSuffix(origin, "/")
		u, err := url.Parse(origin)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || strings.ContainsAny(origin, "?#") {
			return nil, Bad
		}
	}
	t := &SnapshotTarget{pattern: pattern, prefix: strings.ToLower(prefix), origin: origin}
	if _, err := t.key(strings.Repeat("0", 32)); err != nil {
		return nil, err
	}
	if automatic {
		t.policy = api.Hash([]byte("snapshot\x00" + namespace + "\x00" + pattern))
	}
	return t, nil
}

func (s *SnapshotTarget) key(version string) (string, error) {
	if version == "" || strings.ContainsAny(version, "/{}?#") || !api.Valid("/"+version) {
		return "", Bad
	}
	key := strings.Replace(s.pattern, versionSlot, version, 1)
	fold := strings.ToLower(key)
	if len(key) > 1024 || !validSourceKey(key) || fold == s.prefix || strings.HasPrefix(fold, s.prefix+"/") || s.ReservedKeys[fold] {
		return "", Bad
	}
	return key, nil
}

func (t *Tree) snapshotPolicy() string {
	if t.Snapshot == nil {
		return ""
	}
	return t.Snapshot.policy
}

func (t *Tree) acceptsHead(h Head) bool {
	return (!h.Linked || t.SourceDB != nil && len(t.SourceZIPs) > 0) &&
		(h.SnapshotPolicy == "" || t.SourceDB != nil && h.SnapshotPolicy == t.snapshotPolicy())
}

type SnapshotResult struct {
	Revision  string `json:"revision"`
	Key       string `json:"key"`
	SHA256    string `json:"sha256"`
	SourceURL string `json:"source_url,omitempty"`
}

// ExportSnapshot materializes a retained revision without advancing the head.
// Only the trusted release service may assign an external version ID.
func (t *Tree) ExportSnapshot(ctx context.Context, revision, version string) (SnapshotResult, error) {
	if t.Snapshot == nil || !api.ValidID(revision) {
		return SnapshotResult{}, Bad
	}
	if version == "" {
		version = revision
	}
	// Keep the automatic revision namespace immutable even after object loss.
	if t.snapshotPolicy() != "" && version != revision {
		return SnapshotResult{}, Conflict
	}
	cold := *t
	cold.Cache = nil
	x, err := cold.Open(ctx, revision)
	if err != nil {
		return SnapshotResult{}, err
	}
	return x.saveSnapshot(version)
}

type snapshotBuffer struct{ data bytes.Buffer }

func (b *snapshotBuffer) Write(p []byte) (int, error) {
	if len(p) > api.PackLimit-b.data.Len() {
		return 0, api.TooLarge
	}
	return b.data.Write(p)
}

func (x *Tx) saveSnapshot(version string) (SnapshotResult, error) {
	key, err := x.Snapshot.key(version)
	if err != nil || x.SourceDB == nil {
		return SnapshotResult{}, Bad
	}
	var buf snapshotBuffer
	if err := x.WriteSnapshot(&buf); err != nil {
		return SnapshotResult{}, err
	}
	data := buf.data.Bytes()
	if err := store.CreateSnapshot(x.ctx, x.SourceDB, key, data); err != nil {
		return SnapshotResult{}, err
	}
	r := SnapshotResult{Revision: x.ID, Key: key}
	if x.Snapshot.origin != "" {
		r.SourceURL = x.Snapshot.origin + (&url.URL{Path: "/" + key}).EscapedPath()
	}
	r.SHA256 = api.Hash(data)
	return r, nil
}
