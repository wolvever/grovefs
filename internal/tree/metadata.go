package tree

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/wolvever/packfs/api"
)

const (
	metadataVersion = 1
	linkedVersion   = 2
	replayVersion   = 3
	snapshotVersion = 4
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

// Reject retained names from old roots. Ignoring one could let GC delete its revision.
type headRecord struct {
	CheckVersion   int               `json:"checkVersion,omitempty"`
	SnapshotPolicy string            `json:"snapshotPolicy,omitempty"`
	Linked         bool              `json:"linked,omitempty"`
	Replay         bool              `json:"replay,omitempty"`
	FormatVersion  int               `json:"formatVersion"`
	History        *historyRecord    `json:"history"`
	Snapshots      map[string]string `json:"snapshots,omitempty"`
	Epoch          string            `json:"epoch,omitempty"`
	Candidates     string            `json:"candidates,omitempty"`
}
type historyRecord struct {
	Recent []Receipt      `json:"recent"`
	Blocks []historyBlock `json:"blocks,omitempty"`
}

func encodeHead(h Head) []byte {
	if h.History == nil {
		h.History = []Receipt{}
	}
	version := metadataVersion
	if h.Linked {
		version = linkedVersion
	}
	if h.Replay {
		version = replayVersion
	}
	if h.SnapshotPolicy != "" {
		version = snapshotVersion
	}
	return JSON(headRecord{SnapshotPolicy: h.SnapshotPolicy, Linked: version == snapshotVersion && h.Linked, Replay: h.Replay, FormatVersion: version, History: &historyRecord{h.History, h.Blocks}, Epoch: h.Epoch, Candidates: h.Candidates})
}

func decodeHead(b []byte) (Head, error) {
	if !validRecord("head", b) {
		return Head{}, errMetadata
	}
	var record headRecord
	err := json.Unmarshal(b, &record)
	if err != nil || record.History == nil || record.History.Recent == nil ||
		record.FormatVersion < metadataVersion || record.FormatVersion > snapshotVersion {
		return Head{}, errMetadata
	}
	if record.FormatVersion == snapshotVersion {
		if record.CheckVersion != 1 || !validDigest(record.SnapshotPolicy) {
			return Head{}, errMetadata
		}
	} else {
		if record.SnapshotPolicy != "" || record.Linked || record.Replay != (record.FormatVersion == replayVersion) {
			return Head{}, errMetadata
		}
		record.Linked = record.FormatVersion >= linkedVersion
	}
	if len(record.Snapshots) != 0 {
		return Head{}, fmt.Errorf("%w: export retained revisions and remove named snapshots with the previous server before upgrading", errMetadata)
	}
	return validateHead(Head{SnapshotPolicy: record.SnapshotPolicy, Replay: record.Replay, Linked: record.Linked, History: record.History.Recent, Blocks: record.History.Blocks, Epoch: record.Epoch, Candidates: record.Candidates})
}

func validateHead(h Head) (Head, error) {
	if h.Replay && !h.Linked || len(h.History) == 0 && (h.Linked || len(h.Blocks) > 0) {
		return Head{}, errMetadata
	}
	// GC may delete this key after publication. Reject references to live data.
	if h.Candidates != "" && !objectID(h.Candidates, "gc/") {
		return Head{}, errMetadata
	}
	for i, r := range h.History {
		if !revisionID(r.ID) || i > 0 && h.History[i-1].Parent != r.ID {
			return Head{}, errMetadata
		}
	}
	for _, blk := range h.Blocks {
		if !blk.valid() {
			return Head{}, errMetadata
		}
	}
	// Check the first block's hint without reading it. History verifies
	// full parent IDs when it reads all retained blocks.
	if len(h.Blocks) != 0 {
		parent := h.History[len(h.History)-1].Parent
		if !revisionID(parent) || historyPrefix(parent) != h.Blocks[0].IDs[:prefixHex] {
			return Head{}, errMetadata
		}
	}
	return h, nil
}

func objectID(key, prefix string) bool {
	id, ok := strings.CutPrefix(key, prefix)
	return ok && revisionID(id)
}

func revisionID(id string) bool { return api.ValidID(id) }

func encodeView(v View) []byte {
	v.FormatVersion = viewVersion
	if v.Pages == nil {
		v.Pages = []*Page{}
	}
	return JSON(v)
}

func encodeViewBytes(v View, compress bool) []byte {
	raw := checkedRecord("view", encodeView(v))
	if compress {
		return encodePage(raw)
	}
	return raw
}

func validPageRef(p *Page) bool {
	if p == nil || p.Start < 0 || p.Length < 0 || p.Length > math.MaxInt64-p.Start || (p.Start != 0 && p.Length == 0) {
		return false
	}
	return objectID(p.Key, "pages/") && (p.SHA256 == "" || validDigest(p.SHA256))
}

func decodeView(raw []byte, id string, v *View) error {
	*v = View{}
	compressed := bytes.HasPrefix(raw, []byte(pageMagic))
	var buf *bytes.Buffer
	if compressed {
		buf = scanBuffers.Get().(*bytes.Buffer)
		defer releaseScanBuffer(buf)
	}
	plain, err := decodePageInto(raw, buf)
	if err != nil {
		return errMetadata
	}
	raw = plain
	if !validRecord("view", raw) || json.Unmarshal(raw, v) != nil || v.ID != id || v.FormatVersion < 0 || v.FormatVersion > viewVersion {
		return errMetadata
	}
	if (compressed || len(v.RecentEdits) > 0) && v.FormatVersion < 2 {
		return errMetadata
	}
	if v.FormatVersion == 0 || v.Pages == nil {
		return errMetadata
	}
	if c := v.Counts; c != nil && (c.Files < 0 || c.Directories < 0 || len(v.Pages) == 0 && (c.Files != 0 || c.Directories != 0)) {
		return errMetadata
	}
	last := ""
	for _, p := range v.Pages {
		if !validPageRef(p) || !api.Valid(p.Max) || p.Max <= last || (p.Min != "" && (!api.Valid(p.Min) || p.Min <= last || p.Min > p.Max)) {
			return errMetadata
		}
		last = p.Max
	}
	return nil
}
