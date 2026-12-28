// Package packfs implements the PackFS wire protocol and directory transfers.
package packfs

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
	PackLimit            = 64 << 20
	SmallFile            = 1 << 20
	MaxEntries           = 10000
	MaxCopies            = 1024
	MaxParts             = 10000
	MaxFiles             = 200000
	MaxDirectories       = 200000
	MaxFileSize    int64 = MaxParts * PackLimit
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

type File struct {
	// "crc32" means the provider verified size and CRC. The writer supplied SHA-256.
	Verification string `json:"verification,omitempty"`
	Path         string `json:"path"`
	Size         int64  `json:"size"`
	Directory    bool   `json:"directory,omitempty"`
	Executable   bool   `json:"executable,omitempty"`
	Digest       string `json:"sha256,omitempty"`
}
type Revision struct {
	ID      string    `json:"revision"`
	Parent  string    `json:"parent,omitempty"`
	Created time.Time `json:"createdAt"`
}
type Listing struct {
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

type Upload struct {
	Copies    []FileCopy `json:"copies,omitempty"`
	Paths     bool       `json:"allowDisjoint,omitempty"`
	Reuse     bool       `json:"reuse,omitempty"`
	FileCount int        `json:"fileCount,omitempty"`
	Single    bool       `json:"single,omitempty"`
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
type Plan struct {
	Reused   int    `json:"reused,omitempty"`
	Added    int    `json:"changed"`
	Removed  int    `json:"removed"`
	Bytes    int64  `json:"bytes"`
	Sent     int64  `json:"sent"`
	Packs    int    `json:"packs"`
	Blobs    int    `json:"blobs"`
	Revision string `json:"revision"`
}
