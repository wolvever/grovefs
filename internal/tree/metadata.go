package tree

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"

	"github.com/wolvever/packfs/sdk"
)

const (
	metadataVersion = 1
	viewVersion     = 2
)

var errMetadata = errors.New("invalid or unsupported PackFS metadata")

// IsMetadataError distinguishes a broken retained reference from a path
// or revision the caller is allowed to create or treat as absent.
func IsMetadataError(err error) bool {
	return errors.Is(err, errMetadata) || errors.Is(err, errMissingHead)
}

func metadataReadError(key string, err error) error {
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w at %s: %w", errMetadata, key, err)
	}
	if errors.Is(err, Missing) || errors.Is(err, Bad) {
		return fmt.Errorf("%w at %s: %v", errMetadata, key, err)
	}
	return err
}

// v0 stored History as a JSON array. The object shape prevents an old
// maintenance binary from silently dropping snapshots during collection.
type headRecord struct {
	FormatVersion int               `json:"formatVersion"`
	History       *historyRecord    `json:"history"`
	Snapshots     map[string]string `json:"snapshots,omitempty"`
	Epoch         string            `json:"epoch,omitempty"`
	Candidates    string            `json:"candidates,omitempty"`
}
type historyRecord struct {
	Recent []Receipt      `json:"recent"`
	Blocks []historyBlock `json:"blocks,omitempty"`
}

func encodeHead(h Head) []byte {
	if h.History == nil {
		h.History = []Receipt{}
	}
	return JSON(headRecord{metadataVersion, &historyRecord{h.History, h.Blocks}, h.Snapshots, h.Epoch, h.Candidates})
}

func decodeHead(b []byte) (Head, error) {
	var record headRecord
	var h Head
	err := json.Unmarshal(b, &record)
	switch record.FormatVersion {
	case metadataVersion:
		if err != nil || record.History == nil || record.History.Recent == nil {
			return h, errMetadata
		}
		h = Head{History: record.History.Recent, Blocks: record.History.Blocks, Snapshots: record.Snapshots, Epoch: record.Epoch, Candidates: record.Candidates}
	case 0:
		// Legacy heads must contain a History array (or null after empty GC).
		var legacy struct {
			History json.RawMessage
			Format  json.RawMessage `json:"formatVersion"`
		}
		if json.Unmarshal(b, &legacy) != nil || len(legacy.History) == 0 || legacy.Format != nil || json.Unmarshal(b, &h) != nil || len(h.Snapshots) > 0 {
			return Head{}, errMetadata
		}
	default:
		return h, errMetadata
	}
	if len(h.History) == 0 && (len(h.Blocks) > 0 || len(h.Snapshots) > 0) {
		return Head{}, errMetadata
	}
	// GC deletes the old candidates object after publication. Never
	// let a damaged head turn that deletion into a live object removal.
	if h.Candidates != "" && !objectID(h.Candidates, "gc/") {
		return Head{}, errMetadata
	}
	for _, r := range h.History {
		if !revisionID(r.ID) {
			return Head{}, errMetadata
		}
	}
	for name, id := range h.Snapshots {
		if !packfs.ValidSnapshotName(name) || !revisionID(id) {
			return Head{}, errMetadata
		}
	}
	for _, blk := range h.Blocks {
		if !blk.valid() {
			return Head{}, errMetadata
		}
	}
	return h, nil
}

func objectID(key, prefix string) bool {
	id, ok := strings.CutPrefix(key, prefix)
	return ok && revisionID(id)
}

func revisionID(id string) bool {
	if len(id) != 32 {
		return false
	}
	var buf [16]byte
	_, err := hex.Decode(buf[:], []byte(id))
	return err == nil
}

func encodeView(v View) []byte {
	v.FormatVersion = viewVersion
	if v.Pages == nil {
		v.Pages = []*Page{}
	}
	return JSON(v)
}

func encodeViewBytes(v View, compress bool) []byte {
	raw := encodeView(v)
	if compress {
		return encodePage(raw)
	}
	return raw
}

func validPageRef(p *Page) bool {
	if p == nil || p.Start < 0 || p.Length < 0 || p.Length > math.MaxInt64-p.Start || (p.Start != 0 && p.Length == 0) {
		return false
	}
	if objectID(p.Key, "pages/") {
		return true
	}
	// Restored revisions can keep ranges in a frozen archive index.
	rest, ok := strings.CutPrefix(p.Key, "archives/")
	id, okSuffix := strings.CutSuffix(rest, "/source.zip.idx")
	return ok && okSuffix && isArchive(id) && p.Length > 0
}

func decodeView(raw []byte, id string, v *View) error {
	*v = View{}
	compressed := bytes.HasPrefix(raw, []byte(pageMagic))
	plain, err := decodePage(raw)
	if err != nil {
		return errMetadata
	}
	raw = plain
	if json.Unmarshal(raw, v) != nil || v.ID != id || v.FormatVersion < 0 || v.FormatVersion > viewVersion {
		return errMetadata
	}
	if (compressed || len(v.RecentEdits) > 0) && v.FormatVersion < 2 {
		return errMetadata
	}
	if v.FormatVersion == 0 {
		// Legacy empty roots wrote Pages:null. A missing field is corrupt.
		var legacy struct {
			Pages  json.RawMessage
			Format json.RawMessage `json:"formatVersion"`
		}
		if json.Unmarshal(raw, &legacy) != nil || len(legacy.Pages) == 0 || legacy.Format != nil {
			return errMetadata
		}
	} else if v.Pages == nil {
		return errMetadata
	}
	if c := v.Counts; c != nil && (c.Files < 0 || c.Directories < 0 || len(v.Pages) == 0 && (c.Files != 0 || c.Directories != 0)) {
		return errMetadata
	}
	last := ""
	for _, p := range v.Pages {
		if !validPageRef(p) || !packfs.Valid(p.Max) || p.Max <= last || (p.Min != "" && (!packfs.Valid(p.Min) || p.Min <= last || p.Min > p.Max)) {
			return errMetadata
		}
		last = p.Max
	}
	return nil
}

func (h *Head) pinned(id string) bool {
	for _, ref := range h.Snapshots {
		if ref == id {
			return true
		}
	}
	return false
}

// Pins extend data retention only. They do not extend the retry window
// for client tokens or change the chronological history endpoint.
func (x *Tx) retained() ([]Receipt, error) {
	records, err := x.History()
	if err != nil || len(x.Head.Snapshots) == 0 {
		return records, err
	}
	records = slices.Clip(records)
	seen := make(map[string]bool, len(records))
	for _, r := range records {
		seen[r.ID] = true
	}
	for _, id := range x.Head.Snapshots {
		if !seen[id] {
			records = append(records, Receipt{Revision: packfs.Revision{ID: id}})
			seen[id] = true
		}
	}
	return records, nil
}
