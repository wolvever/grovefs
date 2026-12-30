// Package packfs implements the PackFS client and directory transfers.
package packfs

import "github.com/wolvever/packfs/api"

// Re-export the contract so applications only need the client package.
type File = api.File
type Symlink = api.Symlink
type Revision = api.Revision
type Listing = api.Listing
type Operation = api.Operation
type Completion = api.Completion
type Part = api.Part
type FileCopy = api.FileCopy
type ChunkQuery = api.ChunkQuery
type ChunkKnown = api.ChunkKnown
type ChunkBlock = api.ChunkBlock
type ChunkFile = api.ChunkFile
type Upload = api.Upload
type Target = api.Target
type Ticket = api.Ticket
type RevisionSource = api.RevisionSource
type RevisionOperation = api.RevisionOperation
type RevisionRequest = api.RevisionRequest
type DeltaRequest = api.DeltaRequest
type DeltaChunk = api.DeltaChunk
type DeltaPlan = api.DeltaPlan
type DeltaSpan = api.DeltaSpan
type Selection = api.Selection

const PackLimit = api.PackLimit
const SmallFile = api.SmallFile
const MaxEntries = api.MaxEntries
const MaxCopies = api.MaxCopies
const MaxParts = api.MaxParts
const MaxFiles = api.MaxFiles
const MaxDirectories = api.MaxDirectories
const MaxFileSize = api.MaxFileSize
const MinChunk = api.MinChunk
const MaxChunk = api.MaxChunk
const MaxBlockPack = api.MaxBlockPack
const ChunkMask = api.ChunkMask
const MaxChunkFile = api.MaxChunkFile
const DeltaMediaType = api.DeltaMediaType
const ChangeDeltaMediaType = api.ChangeDeltaMediaType
const MaxDeltaPlan = api.MaxDeltaPlan
const SelectionMediaType = api.SelectionMediaType

var TooManyFiles = api.TooManyFiles
var TooManyDirs = api.TooManyDirs
var TooLarge = api.TooLarge
var Invalid = api.Invalid

func Valid(p string) bool      { return api.Valid(p) }
func Under(p, dir string) bool { return api.Under(p, dir) }
func Hash(b []byte) string     { return api.Hash(b) }
func SafeSymlink(scope, linkPath, target string) bool {
	return api.SafeSymlink(scope, linkPath, target)
}

type Plan struct {
	Reused   int    `json:"reused,omitempty"`
	Skipped  int    `json:"skipped,omitempty"`
	Added    int    `json:"changed"`
	Removed  int    `json:"removed"`
	Bytes    int64  `json:"bytes"`
	Sent     int64  `json:"sent"`
	Packs    int    `json:"packs"`
	Blobs    int    `json:"blobs"`
	Revision string `json:"revision"`
}
