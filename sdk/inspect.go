package packfs

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"path"
	"strings"
	"unicode/utf8"
)

const inspectPages = 16

// SearchResult reports the revision used by every request. Truncated means
// a limit stopped the search. Skipped counts binary and oversized files.
type SearchResult struct {
	Revision  string  `json:"revision"`
	Matches   []Match `json:"matches"`
	Skipped   int     `json:"skipped,omitempty"`
	Truncated bool    `json:"truncated"`
}

type Match struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
	Text string `json:"text,omitempty"`
}

// Use listing pages as the search boundary. A cold root can contain
// hundreds of thousands of paths. Do not materialize it in memory.
func (c *Client) search(ctx context.Context, dir, rev string, limit int, fileOK bool, visit func(*SearchResult, File) error) (SearchResult, error) {
	out := SearchResult{Revision: rev, Matches: []Match{}}
	if !Valid(dir) || limit < 1 || limit > 1000 {
		return out, Invalid
	}
	cursor := ""
	for range inspectPages {
		const n = 1024
		// A search can start at a regular file. Native pages also support that case.
		page, err := c.syncList(ctx, dir, out.Revision, cursor, n)
		if err != nil {
			return out, err
		}
		if page.Revision == "" || out.Revision != "" && page.Revision != out.Revision || len(page.Files) > n || page.Next != "" && (page.Next <= cursor || len(page.Files) == 0) {
			return out, Invalid
		}
		out.Revision = page.Revision
		if fileOK && cursor == "" && len(page.Files) == 0 && dir != "/" {
			if page.Revision == "0" {
				return out, fs.ErrNotExist
			}
			f, e := c.Stat(ctx, dir, out.Revision)
			if e != nil {
				return out, e
			}
			if f.Path != dir {
				return out, Invalid
			}
			page.Files = []File{f}
		}
		for _, f := range page.Files {
			if !Valid(f.Path) || !Under(f.Path, dir) {
				return out, Invalid
			}
			if f.Directory {
				continue
			}
			if len(out.Matches) == limit {
				out.Truncated = true
				return out, nil
			}
			if err := visit(&out, f); err != nil {
				return out, err
			}
			if out.Truncated {
				return out, nil
			}
		}
		if page.Next == "" {
			return out, nil
		}
		cursor = page.Next
	}
	out.Truncated = true
	return out, nil
}

// Glob matches absolute file paths. Each component uses path.Match.
// A complete ** component matches zero or more directories.
func (c *Client) Glob(ctx context.Context, pattern, rev string, limit int) (SearchResult, error) {
	if !Valid(pattern) || pattern == "/" {
		return SearchResult{}, Invalid
	}
	dir := path.Dir(pattern)
	if i := strings.IndexAny(pattern, "*?["); i >= 0 {
		dir = path.Dir(pattern[:i])
	}
	parts := strings.Split(pattern[1:], "/")
	for _, p := range parts {
		if _, e := path.Match(p, ""); e != nil {
			return SearchResult{}, e
		}
	}
	return c.search(ctx, dir, rev, limit, false, func(out *SearchResult, f File) error {
		if globMatches(parts, strings.Split(f.Path[1:], "/")) {
			out.Matches = append(out.Matches, Match{Path: f.Path})
		}
		return nil
	})
}

func globMatches(pattern, names []string) bool {
	// Backtrack only to the most recent **. Avoid recursive expansion.
	i, j, star, retry := 0, 0, -1, 0
	for j < len(names) {
		if i < len(pattern) {
			if pattern[i] == "**" {
				i++
				star, retry = i, j
				continue
			}
			if ok, _ := path.Match(pattern[i], names[j]); ok {
				i++
				j++
				continue
			}
		}
		if star < 0 {
			return false
		}
		retry++
		i, j = star, retry
	}
	for i < len(pattern) && pattern[i] == "**" {
		i++
	}
	return i == len(pattern)
}

type textBuffer []byte

func (b *textBuffer) Write(p []byte) (int, error) {
	if len(p) > cap(*b)-len(*b) {
		return 0, TooLarge
	}
	*b = append(*b, p...)
	return len(p), nil
}

var ErrBinary = errors.New("expected UTF-8 text without NUL bytes")

func (c *Client) readText(ctx context.Context, f File, rev string) ([]byte, error) {
	if f.Directory || f.Size < 0 {
		return nil, Invalid
	}
	if f.Size > SmallFile {
		return nil, errors.New("text exceeds 1 MiB. Use download")
	}
	b := make(textBuffer, 0, f.Size)
	if err := c.Download(ctx, f.Path, rev, false, &b); err != nil {
		return nil, err
	}
	if int64(len(b)) != f.Size || Hash(b) != f.Digest {
		return nil, errors.New("file content does not match its revision")
	}
	if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return nil, ErrBinary
	}
	return b, nil
}

// Grep matches literal text in UTF-8 files. It examines up to 16,384 entries
// and downloads up to 64 files of at most 1 MiB each and 8 MiB in total.
func (c *Client) Grep(ctx context.Context, text, dir, rev string, limit int) (SearchResult, error) {
	if text == "" || !utf8.ValidString(text) || strings.ContainsAny(text, "\n\x00") {
		return SearchResult{}, Invalid
	}
	reads, left := 64, int64(8<<20)
	return c.search(ctx, dir, rev, limit, true, func(out *SearchResult, f File) error {
		if f.Size > SmallFile {
			out.Skipped++
			return nil
		}
		if reads == 0 || f.Size > left {
			out.Truncated = true
			return nil
		}
		reads--
		left -= f.Size
		b, e := c.readText(ctx, f, out.Revision)
		if errors.Is(e, ErrBinary) {
			out.Skipped++
			return nil
		}
		if e != nil {
			return e
		}
		for n := 1; len(b) > 0; n++ {
			line, next, _ := bytes.Cut(b, []byte{'\n'})
			line = bytes.TrimSuffix(line, []byte{'\r'})
			if bytes.Contains(line, []byte(text)) {
				if len(out.Matches) == limit {
					out.Truncated = true
					break
				}
				out.Matches = append(out.Matches, Match{f.Path, n, string(line)})
			}
			b = next
		}
		return nil
	})
}

// ReadLines returns one-based inclusive lines, preserving line endings.
// The file must be UTF-8 text no larger than 1 MiB. Request at most 1000 lines.
func (c *Client) ReadLines(ctx context.Context, p, rev string, first, last int) ([]byte, error) {
	if !Valid(p) || first < 1 || last < first || last-first >= 1000 {
		return nil, Invalid
	}
	var f File
	var e error
	if rev == "" {
		f, rev, e = c.StatWithRevision(ctx, p)
	} else {
		f, e = c.Stat(ctx, p, rev)
	}
	if e != nil {
		return nil, e
	}
	if f.Path != p {
		return nil, Invalid
	}
	b, e := c.readText(ctx, f, rev)
	if e != nil {
		return nil, e
	}
	for i := 1; i < first && len(b) > 0; i++ {
		_, b, _ = bytes.Cut(b, []byte{'\n'})
	}
	end := 0
	for i := 0; i <= last-first; i++ {
		n := bytes.IndexByte(b[end:], '\n')
		if n < 0 {
			return b, nil
		}
		end += n + 1
	}
	return b[:end], nil
}

type FileChange struct {
	Revision
	Action string `json:"action"`
}

type FileChanges struct {
	Revision  string       `json:"revision"`
	Changes   []FileChange `json:"changes"`
	Truncated bool         `json:"truncated"`
}

// FileHistory checks one file path in up to limit retained revisions, newest
// first. A removed parent stops the comparison, so an edit is never reported
// as a creation just because an older revision expired.
func (c *Client) FileHistory(ctx context.Context, p, rev string, limit int) (FileChanges, error) {
	out := FileChanges{Changes: []FileChange{}}
	if !Valid(p) || p == "/" || limit < 1 || limit > 100 {
		return out, Invalid
	}
	if rev == "" {
		head, e := c.List(ctx, "/", "", "", 1)
		if e != nil {
			return out, e
		}
		rev = head.Revision
	}
	if rev == "0" {
		return out, nil
	}
	if !validID(rev) {
		return out, Invalid
	}
	out.Revision = rev
	at := func(id string) (File, error) {
		if id == "0" {
			return File{}, nil
		}
		f, e := c.Stat(ctx, p, id)
		if missing(e) {
			// Stat returns 404 for both an expired revision and a missing file.
			_, e = c.Revision(ctx, id)
			return File{}, e
		}
		if e == nil && (f.Directory || f.Path != p) {
			return File{}, Invalid
		}
		return f, e
	}
	now, e := at(out.Revision)
	if e != nil {
		return out, e
	}
	for i := 0; rev != "0"; i++ {
		if i == limit {
			out.Truncated = true
			break
		}
		r, e := c.Revision(ctx, rev)
		if e != nil {
			return out, e
		}
		if r.ID != rev || r.Parent != "0" && !validID(r.Parent) {
			return out, Invalid
		}
		before, e := at(r.Parent)
		if missing(e) {
			out.Truncated = true
			break
		}
		if e != nil {
			return out, e
		}
		rev = r.Parent
		if now != before {
			action := "modified"
			if now.Path == "" {
				action = "deleted"
			} else if before.Path == "" {
				action = "created"
			}
			out.Changes = append(out.Changes, FileChange{r, action})
		}
		now = before
	}
	return out, nil
}
