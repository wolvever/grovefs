package tree

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
)

// The revision ID commits to the entire pack, including its parent. A
// successful publish returns the trusted end of this chain. Listing uploads
// cannot distinguish that chain from a failed conditional write.
const replayMagic = "PFR1\n"

type replayRecord struct {
	Receipt
	Root string `json:"root"`
	// A rebuild without the original head must preserve automatic exports.
	SnapshotPolicy string                     `json:"snapshotPolicy,omitempty"`
	Source         string                     `json:"source,omitempty"`
	Dir            string                     `json:"merge,omitempty"`
	Ops            []json.RawMessage          `json:"ops,omitempty"`
	Recipes        map[string]json.RawMessage `json:"recipes,omitempty"`
	Raw            []byte                     `json:"-"`
}

type replayCopy struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Move      bool   `json:"move,omitempty"`
	Overwrite bool   `json:"overwrite,omitempty"`
}

type replayOp struct {
	Copy    *replayCopy `json:"copy,omitempty"`
	Set     *Entry      `json:"set,omitempty"`
	Erase   string      `json:"erase,omitempty"`
	Clear   string      `json:"clear,omitempty"`
	Restore string      `json:"restore,omitempty"`
}

type replayLog struct {
	copying bool
	inline  *replayRecord
	members int
	source  string
	ops     []json.RawMessage
	recipes map[string]json.RawMessage
	size    int
}

func (x *Tx) recording() bool {
	return x.Head.Replay && !x.linkZIP && x.rebuilding == nil && x.replay.inline == nil && !x.replay.copying
}

func (l *replayLog) add(op replayOp) error {
	b := JSON(op)
	l.size += len(b) + 1
	if l.size > api.PackLimit {
		return api.TooLarge
	}
	l.ops = append(l.ops, b)
	return nil
}

func (x *Tx) recordEntry(v Entry) error {
	for _, s := range v.Data {
		if blocked(s.Key) && x.replay.recipes[s.Key] == nil {
			r, err := x.recipe(s.Key)
			if err != nil {
				return err
			}
			if err = x.replay.recipe(s.Key, JSON(r)); err != nil {
				return err
			}
		}
	}
	return x.replay.add(replayOp{Set: &v})
}

func (l *replayLog) recipe(key string, data []byte) error {
	l.size += len(key) + len(data) + 4
	if l.size > api.PackLimit {
		return api.TooLarge
	}
	if l.recipes == nil {
		l.recipes = make(map[string]json.RawMessage)
	}
	l.recipes[key] = data
	return nil
}

func (x *Tx) newReplay(token, hash string) replayRecord {
	_, root := backupLocation(x.Root)
	return replayRecord{
		Receipt:        Receipt{api.Revision{Parent: x.ID, Created: time.Now().UTC()}, token, hash},
		Root:           root,
		SnapshotPolicy: x.snapshotPolicy(),
	}
}

// Use the standard ZIP comment for small merges. Offsets and member bytes
// stay intact. Archives with their own comments use a separate record.
func (x *Tx) inlineZIP(data []byte, dir, token, hash string) []byte {
	end := len(data) - 22
	if end < 0 || bytes.HasPrefix(data, []byte(replayMagic)) || string(data[end:end+4]) != "PK\x05\x06" || binary.LittleEndian.Uint16(data[end+20:]) != 0 {
		return nil
	}
	r := x.newReplay(token, hash)
	r.Dir = dir
	comment := append([]byte(replayMagic), JSON(r)...)
	if len(comment) > 65535 {
		return nil
	}
	binary.LittleEndian.PutUint16(data[end+20:], uint16(len(comment)))
	data = append(data, comment...)
	r.ID = api.Hash(data)[:32]
	x.replay.inline = &r
	return data
}

func (x *Tx) replayRevision(token, hash string) (api.Revision, []byte, error) {
	if len(token) > 128 || !utf8.ValidString(token) || !utf8.ValidString(hash) {
		return api.Revision{}, nil, Bad
	}
	if x.rebuilding != nil {
		return x.rebuilding.Revision, nil, nil
	}
	if x.replay.inline != nil {
		return x.replay.inline.Revision, nil, nil
	}
	r := x.newReplay(token, hash)
	r.Source, r.Ops, r.Recipes = x.replay.source, x.replay.ops, x.replay.recipes
	if r.Source != "" {
		// The source digest, parent and initial mode fix both receipt fields.
		r.Token, r.Hash = "", ""
	}
	pack := append([]byte(replayMagic), encodePage(JSON(r))...)
	if len(pack) > api.PackLimit {
		return api.Revision{}, nil, api.TooLarge
	}
	r.ID = api.Hash(pack)[:32]
	return r.Revision, pack, nil
}

func (t *Tree) readReplay(ctx context.Context, id string) (replayRecord, error) {
	if !revisionID(id) {
		return replayRecord{}, Bad
	}
	key := partKey(id, 0)
	body, _, err := t.DB.Get(ctx, t.Key(key), 0, -1)
	if err != nil {
		return replayRecord{}, metadataReadError(key, err)
	}
	data, err := io.ReadAll(io.LimitReader(body, api.PackLimit+1))
	err = finishRead(body, err)
	if err != nil {
		return replayRecord{}, err
	}
	if len(data) > api.PackLimit || api.Hash(data)[:32] != id {
		return replayRecord{}, errMetadata
	}
	var r replayRecord
	raw, plain := bytes.CutPrefix(data, []byte(replayMagic))
	if plain {
		raw, err = decodePage(raw)
		if err != nil {
			return replayRecord{}, err
		}
	} else {
		z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil || !strings.HasPrefix(z.Comment, replayMagic) {
			return replayRecord{}, errMetadata
		}
		raw = []byte(z.Comment[len(replayMagic):])
	}
	_, root := backupLocation(t.Root)
	if json.Unmarshal(raw, &r) != nil || !bytes.Equal(JSON(r), raw) || r.ID != "" || r.Root != root ||
		r.SnapshotPolicy != "" && r.SnapshotPolicy != t.snapshotPolicy() ||
		r.Parent != "0" && !revisionID(r.Parent) || r.Created.IsZero() || len(r.Token) > 128 ||
		plain != (r.Dir == "") || !plain && !api.Valid(r.Dir) ||
		r.Source != "" && (!plain || !validDigest(r.Source)) ||
		(r.Source != "" || !plain) && (len(r.Ops) != 0 || len(r.Recipes) != 0) {
		return replayRecord{}, errMetadata
	}
	if r.Source != "" {
		token, hash := sourceReceipt(r.Parent, r.Source, r.Parent == "0")
		if (r.Token != "" || r.Hash != "") && (r.Token != token || r.Hash != hash) {
			return replayRecord{}, errMetadata
		}
		r.Token, r.Hash = token, hash
	}
	r.ID, r.Raw = id, data
	return r, nil
}

func (x *Tx) applyReplay(r replayRecord) error {
	if r.Source != "" {
		data, err := x.readSource(x.ctx, r.Source)
		if err != nil {
			return err
		}
		x.linkZIP = true
		return x.unpackZIP(bytes.NewReader(data), int64(len(data)), sourcePrefix+r.Source, "/", true)
	}
	if r.Dir != "" {
		return x.unpackZIP(bytes.NewReader(r.Raw), int64(len(r.Raw)), partKey(r.ID, 0), r.Dir, false)
	}
	for key, raw := range r.Recipes {
		if !blocked(key) || !metadataKey(key) || len(raw) < 2 || raw[0] != '{' || raw[len(raw)-1] != '}' {
			return errMetadata
		}
		if err := store.Save(x.ctx, x.DB, x.Key(key), x.storedRecipe(key, raw), ""); err != nil && !errors.Is(err, Conflict) {
			return err
		}
		saved, err := x.recipe(key)
		if err != nil || !bytes.Equal(JSON(saved), raw) {
			return errMetadata
		}
	}
	for _, raw := range r.Ops {
		if err := x.ctx.Err(); err != nil {
			return err
		}
		var op replayOp
		if json.Unmarshal(raw, &op) != nil || !bytes.Equal(JSON(op), raw) {
			return errMetadata
		}
		var err error
		switch {
		case op.Copy != nil && op == (replayOp{Copy: op.Copy}):
			c := op.Copy
			err = x.copy(api.Operation{Path: c.From, To: c.To, Overwrite: c.Overwrite}, c.Move, true)
		case op.Set != nil && op == (replayOp{Set: op.Set}):
			if _, err = decodeEntries(JSON([]Entry{*op.Set})); err == nil {
				err = x.Set(*op.Set)
			}
		case api.Valid(op.Erase) && op.Erase != "/" && op == (replayOp{Erase: op.Erase}):
			err = x.Erase(op.Erase)
		case api.Valid(op.Clear) && op == (replayOp{Clear: op.Clear}):
			err = x.Remove(op.Clear, true, true)
		case revisionID(op.Restore) && op == (replayOp{Restore: op.Restore}):
			err = x.Copy(api.Operation{Path: "/", To: "/", Revision: op.Restore, Overwrite: true}, false)
		default:
			return errMetadata
		}
		if err != nil {
			return err
		}
	}
	return nil
}
