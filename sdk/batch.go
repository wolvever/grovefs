package packfs

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"unicode/utf8"
)

// Batch describes a single conditional publication. Use "0" for an empty root.
type Batch struct {
	Base    string `json:"base"`
	Token   string `json:"clientToken,omitempty"`
	Changes []Edit `json:"changes"`
}

// Edit writes a regular text file, creates a directory, or removes a file.
// A write requires Content, including when the intended content is empty.
type Edit struct {
	Op      string  `json:"op"`
	Path    string  `json:"path"`
	Content *string `json:"content,omitempty"`
}

// ApplyBatch publishes up to 1,000 changes in one revision or leaves the head
// unchanged. Each write accepts up to 1 MiB of UTF-8, 4 MiB across the batch.
// Directories cannot be removed. Supply the same token and input for retries.
func (c *Client) ApplyBatch(ctx context.Context, batch Batch) (Revision, error) {
	var zero Revision
	if batch.Base != "0" && !validID(batch.Base) {
		return zero, fmt.Errorf("set base to a revision ID or 0 for an empty root: %w", Invalid)
	}
	if len(batch.Changes) == 0 || len(batch.Changes) > 1000 {
		return zero, fmt.Errorf("provide 1 to 1000 changes: %w", Invalid)
	}
	req := Upload{Operation: Operation{Path: "/", Base: batch.Base, Token: batch.Token}}
	if req.Token == "" {
		req.Token = Token()
	}
	paths := make(map[string]string, len(batch.Changes))
	size := 0
	for _, edit := range batch.Changes {
		if !Valid(edit.Path) || edit.Path == "/" || paths[edit.Path] != "" {
			return zero, fmt.Errorf("invalid or duplicate path %q: %w", edit.Path, Invalid)
		}
		if (edit.Op == "write" || edit.Op == "symlink") != (edit.Content != nil) {
			return zero, fmt.Errorf("only write and symlink require content at %q: %w", edit.Path, Invalid)
		}
		paths[edit.Path] = edit.Op
		switch edit.Op {
		case "mkdir":
			req.Dirs = append(req.Dirs, edit.Path)
		case "remove":
			req.Remove = append(req.Remove, edit.Path)
		case "symlink":
			if !SafeSymlink("/", edit.Path, *edit.Content) {
				return zero, fmt.Errorf("symlink %q requires a safe relative target: %w", edit.Path, Invalid)
			}
			req.FileCount++
			req.Symlinks = append(req.Symlinks, Symlink{Path: edit.Path, Target: *edit.Content})
		case "write":
			if len(*edit.Content) > SmallFile || size+len(*edit.Content) > 4<<20 {
				return zero, TooLarge
			}
			if !utf8.ValidString(*edit.Content) {
				return zero, fmt.Errorf("write %q requires UTF-8: %w", edit.Path, Invalid)
			}
			req.FileCount++
			size += len(*edit.Content)
		default:
			return zero, fmt.Errorf("unknown edit %q. Use write, symlink, mkdir or remove: %w", edit.Op, Invalid)
		}
	}
	for name := range paths {
		for p := path.Dir(name); p != "/"; p = path.Dir(p) {
			if op := paths[p]; op != "" && op != "mkdir" {
				return zero, fmt.Errorf("conflicting edits at %q and %q: %w", p, name, Invalid)
			}
		}
	}
	if len(req.Remove) > 0 {
		if req.Base == "0" {
			return zero, Invalid
		}
		// Native v2 validates removals after receipt lookup. A retry can
		// still succeed when its original base is outside retention.
		if !c.legacy() {
			req.RemoveFilesOnly = true
		} else {
			for _, name := range req.Remove {
				f, err := c.Stat(ctx, name, req.Base)
				if err != nil {
					return zero, err
				}
				if f.Directory || f.Path != name {
					return zero, fmt.Errorf("remove requires a regular file at %q: %w", name, Invalid)
				}
			}
		}
	}
	var buf bytes.Buffer
	if req.FileCount > 0 {
		z := zip.NewWriter(&buf)
		for _, edit := range batch.Changes {
			if edit.Op != "write" {
				continue
			}
			if err := ctx.Err(); err != nil {
				return zero, err
			}
			w, err := z.Create(edit.Path[1:])
			if err != nil {
				return zero, err
			}
			if _, err = io.WriteString(w, *edit.Content); err != nil {
				return zero, err
			}
		}
		if err := z.Close(); err != nil {
			return zero, err
		}
		req.Parts = []Part{{Kind: "zip", Size: int64(buf.Len()), Digest: Hash(buf.Bytes())}}
	}
	t, err := c.Begin(ctx, req)
	if err != nil {
		return zero, err
	}
	if req.FileCount > 0 {
		if err = c.Put(ctx, t, 0, bytes.NewReader(buf.Bytes()), int64(buf.Len())); err != nil {
			return zero, err
		}
	}
	return c.Commit(ctx, t.ID)
}
