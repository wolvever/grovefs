// Package api defines the PackFS file and transfer contracts.
package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"path"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	PackLimit             = 64 << 20
	SmallFile             = 1 << 20
	MaxEntries            = 10000
	MaxCopies             = 1024
	MaxParts              = 10000
	MaxFiles              = 200000
	MaxDirectories        = 200000
	MaxFileSize    int64  = MaxParts * PackLimit
	MinChunk              = 64 << 10
	MaxChunk              = 1 << 20
	MaxBlockPack          = 8 << 20
	MaxChunkFile   int64  = 8 << 30
	ChunkMask      uint64 = 0x3ffff
)

var TooManyFiles = errors.New("limit of 200000 files exceeded. Exclude dependencies or use a separate root")
var TooManyDirs = errors.New("limit of 200000 directories exceeded")
var TooLarge = errors.New("upload exceeds the part or byte limit")
var Invalid = errors.New("invalid path or transfer")

func Valid(p string) bool {
	return len(p) <= 2048 && utf8.ValidString(p) && (p == "/" || strings.HasPrefix(p, "/") && fs.ValidPath(p[1:]) && path.Clean(p) == p) && !strings.ContainsAny(p, "\\:") && strings.IndexFunc(p, func(r rune) bool { return r < 32 || r == 127 }) < 0
}
func Under(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}
func Hash(b []byte) string { d := sha256.Sum256(b); return hex.EncodeToString(d[:]) }

// SafeSymlink reports whether target is a relative UTF-8 symlink target at linkPath
// that never traverses outside scope (even at intermediate ".." components).
func SafeSymlink(scope, linkPath, target string) bool {
	if !Valid(scope) || !Valid(linkPath) || linkPath == "/" || !Under(linkPath, scope) || linkPath == scope {
		return false
	}
	if target == "" || len(target) > 2048 || !utf8.ValidString(target) || strings.HasPrefix(target, "/") || strings.ContainsAny(target, "\\:") {
		return false
	}
	if strings.IndexFunc(target, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return false
	}
	trimmed := strings.TrimSuffix(target, "/")
	if trimmed == "" {
		return false
	}
	relLink := strings.TrimPrefix(strings.TrimPrefix(linkPath, scope), "/")
	var stack []string
	if dir := path.Dir(relLink); dir != "." && dir != "/" && dir != "" {
		stack = strings.Split(dir, "/")
	}
	for part := range strings.SplitSeq(trimmed, "/") {
		switch part {
		case "":
			return false
		case ".":
		case "..":
			if len(stack) == 0 {
				return false
			}
			stack = stack[:len(stack)-1]
		default:
			stack = append(stack, part)
		}
	}
	resolved := path.Join(scope, strings.Join(stack, "/"))
	return Valid(resolved) && Under(resolved, scope)
}

type File struct {
	// "crc32" means the provider verified size and CRC. The writer supplied SHA-256.
	Verification string `json:"verification,omitempty"`
	Symlink      string `json:"symlink,omitempty"`
	Path         string `json:"path"`
	Size         int64  `json:"size"`
	Directory    bool   `json:"directory,omitempty"`
	Executable   bool   `json:"executable,omitempty"`
	Digest       string `json:"sha256,omitempty"`
}

// Symlink describes a validated relative symbolic link in an Upload.
type Symlink struct {
	Path   string `json:"path"`
	Target string `json:"target"`
}

type Revision struct {
	ID      string    `json:"revision"`
	Parent  string    `json:"parent,omitempty"`
	Created time.Time `json:"createdAt"`
}
type Listing struct {
	// Entry identifies an existing path when its first sync page has no children.
	Entry    *File    `json:"entry,omitempty"`
	Missing  bool     `json:"missing,omitempty"`
	Revision string   `json:"revision"`
	Files    []File   `json:"files"`
	Next     string   `json:"cursor,omitempty"`
	Removed  []string `json:"removed,omitempty"`
}
type Operation struct {
	Path         string `json:"path"`
	To           string `json:"to,omitempty"`
	Revision     string `json:"revision,omitempty"`
	Base         string `json:"base,omitempty"`
	Token        string `json:"clientToken,omitempty"`
	Recursive    bool   `json:"recursive,omitempty"`
	ContentsOnly bool   `json:"contentsOnly,omitempty"`
	Directory    bool   `json:"directory,omitempty"`
	Overwrite    bool   `json:"overwrite,omitempty"`
}
type Completion struct {
	// Whole-file IEEE CRC32 by the first ticket index of each multipart file.
	CRC32 map[int]uint32 `json:"crc32,omitempty"`
	ETags map[int]string `json:"etags,omitempty"`
}
type Part struct {
	ETag   string `json:"-"`
	Kind   string `json:"kind"`
	Size   int64  `json:"size"`
	Digest string `json:"sha256"`
	File   *File  `json:"file,omitempty"`
}

// FileCopy reuses immutable bytes within the same root. Source refers to the
// base revision unless Uploaded selects another file in this ticket.
type FileCopy struct {
	From       string `json:"from"`
	Path       string `json:"path"`
	Digest     string `json:"sha256"`
	Executable bool   `json:"executable,omitempty"`
	Uploaded   bool   `json:"uploaded,omitempty"`
}

// ChunkQuery asks which normalized chunk SHA-256 digests already exist in Base.
type ChunkQuery struct {
	Base   string   `json:"base"`
	Path   string   `json:"path"`
	Hashes []string `json:"hashes"`
}

// ChunkKnown returns the subset of queried hashes verified in the root's base revision.
type ChunkKnown struct {
	Known []string `json:"known"`
}

// ChunkBlock references either a chunk inside an uploaded chunkpack part (PackPart >= 0)
// or a chunk reused from the base revision (PackPart == -1).
type ChunkBlock struct {
	Hash     string `json:"hash"`
	Size     int    `json:"size"`
	PackPart int    `json:"packPart"`
	Offset   int    `json:"offset,omitempty"`
	Length   int    `json:"length,omitempty"`
	Codec    string `json:"codec,omitempty"`
}

// ChunkFile describes one file reconstructed from content-defined chunks.
type ChunkFile struct {
	File       File         `json:"file"`
	CRC        uint32       `json:"crc,omitempty"`
	Headers    []byte       `json:"headers,omitempty"`
	HeaderHash string       `json:"headerSHA256,omitempty"`
	Blocks     []ChunkBlock `json:"blocks"`
}

type Upload struct {
	RemoveFilesOnly bool        `json:"removeFilesOnly,omitempty"`
	Copies          []FileCopy  `json:"copies,omitempty"`
	Chunked         []ChunkFile `json:"chunked,omitempty"`
	Symlinks        []Symlink   `json:"symlinks,omitempty"`
	Paths           bool        `json:"allowDisjoint,omitempty"`
	Reuse           bool        `json:"reuse,omitempty"`
	FileCount       int         `json:"fileCount,omitempty"`
	Single          bool        `json:"single,omitempty"`
	Operation
	Parts  []Part   `json:"parts"`
	Dirs   []string `json:"directories,omitempty"`
	Remove []string `json:"remove,omitempty"`
}
type Target struct {
	Copied    bool              `json:"copied,omitempty"`
	Multipart bool              `json:"multipart,omitempty"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers,omitempty"`
}
type Ticket struct {
	ProviderCRC32 bool      `json:"providerCRC32,omitempty"`
	ID            string    `json:"uploadId"`
	Targets       []Target  `json:"targets"`
	Expires       time.Time `json:"expiresAt"`
}

// RevisionSource identifies the source for a copy or move. An empty
// revision selects the working tree. A copy can also read a retained
// revision or an archive ID.
type RevisionSource struct {
	Path     string `json:"path"`
	Revision string `json:"revision,omitempty"`
}

// RevisionOperation applies one edit within an atomic publication.
// Write and import consume an upload scoped to Path.
type RevisionOperation struct {
	Op           string          `json:"op"`
	Path         string          `json:"path"`
	Mode         string          `json:"mode,omitempty"`
	From         *RevisionSource `json:"from,omitempty"`
	Overwrite    bool            `json:"overwrite,omitempty"`
	UploadID     string          `json:"uploadId,omitempty"`
	Completion   Completion      `json:"completion,omitempty"`
	Recursive    bool            `json:"recursive,omitempty"`
	ContentsOnly bool            `json:"contentsOnly,omitempty"`
}

// RevisionRequest applies operations in order and publishes them together.
type RevisionRequest struct {
	Operations []RevisionOperation `json:"operations"`
}

const (
	VerifiedZIPMediaType = "application/vnd.packfs.verified-zip.v1"
	DeltaMediaType       = "application/vnd.packfs.delta.v1"
	ChangeDeltaMediaType = "application/vnd.packfs.change-delta.v1"
	MaxDeltaPlan         = 12 << 20
)

// DeltaRequest identifies an immutable target. Supply either the cached
// source revision and file digest, or the local normalized chunk positions.
type DeltaRequest struct {
	Path     string       `json:"path"`
	Revision string       `json:"revision"`
	Base     string       `json:"base,omitempty"`
	Digest   string       `json:"sha256,omitempty"`
	Chunks   []DeltaChunk `json:"chunks,omitempty"`
}
type DeltaChunk struct {
	Hash   string `json:"hash"`
	Offset int64  `json:"offset"`
}

// DeltaPlan precedes the literal bytes. From is a local offset, or -1
// to consume the next Size bytes of the response. No store keys cross the API.
type DeltaPlan struct {
	Spans   []DeltaSpan `json:"spans"`
	Clear   []uint32    `json:"clear,omitempty"`
	Headers []byte      `json:"headers,omitempty"`
}
type DeltaSpan struct {
	From int64 `json:"from"`
	Size int64 `json:"size"`
}

// SelectionMediaType indexes records by POST path order or, for a pinned
// directory GET, by regular file path in ascending UTF-8 byte order.
const SelectionMediaType = "application/vnd.packfs.selection-v1"

type Selection struct {
	Path     string   `json:"path"`
	Revision string   `json:"revision"`
	Paths    []string `json:"paths"`
}

// ValidID checks the canonical spelling of revision and upload IDs.
func ValidID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
