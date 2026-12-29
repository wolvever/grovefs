package packfs

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"sync"

	base "github.com/wolvever/base-go/sdk"
)

const (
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

// Only an indexed, single-file checkout asks for a combined response.
// Keep the stream scoped to this Sync. The local file can change while
// the request is in flight, so downloadDelta checks its digest again.
type changeDelta struct {
	path, digest string
	body         io.ReadCloser
}

func (d *changeDelta) close() {
	if d.body != nil {
		d.body.Close()
		d.body = nil
	}
}

func (c *Client) checkoutChanges(ctx context.Context, remote string, previous Listing, o *Options) (Listing, error) {
	plain := func() (Listing, error) { return c.Changes(ctx, remote, previous.Revision, o.Revision) }
	if !c.streamChanges || !o.Pull || o.DryRun || o.NoClobber || o.Overwrite || o.CASCache || o.Exclude != nil ||
		o.Base != "" || o.Prepared != nil || len(previous.Files) != 1 || !validID(o.Revision) || o.Revision == previous.Revision {
		return plain()
	}
	file := previous.Files[0]
	if !Valid(file.Path) || file.Path == remote || !Under(file.Path, remote) ||
		file.Size <= SmallFile || file.Size > MaxChunkFile || file.Symlink != "" || file.Directory ||
		len(file.Digest) != 64 || o.previous[file.Path].Digest != file.Digest {
		return plain()
	}
	if _, err := hex.DecodeString(file.Digest); err != nil {
		return plain()
	}
	q := query(remote, o.Revision)
	q.Set("since", previous.Revision)
	req := c.req("GET", "changes", q)
	req.Header.Set("version", "v1")
	req.Header.Set("Accept", ChangeDeltaMediaType)
	req.Header.Set("X-PackFS-Base-SHA256", file.Digest)
	res, err := c.transport.Open(ctx, req)
	if err != nil {
		return Listing{}, err
	}
	defer func() {
		if o.changeDelta == nil {
			res.Body.Close()
		}
	}()
	if res.StatusCode != http.StatusOK {
		return Listing{}, decodeHTTPError(res)
	}
	var d Listing
	if res.Header.Get("Content-Type") != ChangeDeltaMediaType {
		// Older servers and changes without reusable chunks return JSON.
		decoder := json.NewDecoder(res.Body)
		if err := decoder.Decode(&d); err != nil {
			return Listing{}, err
		}
		if decoder.Decode(new(any)) != io.EOF {
			return Listing{}, Invalid
		}
		return d, nil
	}
	var n uint32
	if err := binary.Read(res.Body, binary.LittleEndian, &n); err != nil || n == 0 || n > 64<<10 {
		return Listing{}, Invalid
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(res.Body, buf); err != nil {
		return Listing{}, err
	}
	if json.Unmarshal(buf, &d) != nil || d.Revision != o.Revision || len(d.Files) != 1 ||
		len(d.Removed) != 0 || d.Next != "" || d.Files[0].Path != file.Path ||
		d.Files[0].Directory || d.Files[0].Symlink != "" || d.Files[0].Size <= SmallFile || d.Files[0].Size > MaxChunkFile {
		return Listing{}, Invalid
	}
	o.changeDelta = &changeDelta{path: file.Path, digest: file.Digest, body: res.Body}
	return d, nil
}

// downloadDelta only writes to the checked temporary destination. The
// caller verifies the complete file before replacing the original.
func (c *Client) downloadDelta(ctx context.Context, root *os.Root, name string, src File, rev, prior, digest string, combined *changeDelta, dst io.Writer) (int64, bool, error) {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= SmallFile || info.Size() > MaxChunkFile {
		return 0, false, nil
	}
	f, err := root.Open(name)
	if err != nil {
		return 0, false, nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !os.SameFile(info, st) || st.Size() != info.Size() {
		return 0, false, nil
	}
	if combined != nil && combined.path == src.Path && combined.digest == digest {
		n, err := applyDelta(ctx, combined.body, f, st.Size(), src.Size, nil, dst)
		return n, true, err
	}
	q := DeltaRequest{Path: src.Path, Revision: rev}
	var clearHeaders []byte
	if validID(prior) && digest != "" {
		q.Base, q.Digest = prior, digest
	} else {
		scan := newChunkScanner(ctx, func(hash string, offset int64, _ []byte) error {
			q.Chunks = append(q.Chunks, DeltaChunk{Hash: hash, Offset: offset})
			return nil
		})
		if _, err := io.CopyN(scan, f, st.Size()); err != nil {
			return 0, false, err
		}
		if _, _, err := scan.Finish(); err != nil {
			return 0, false, err
		}
		clearHeaders = scan.headers
	}
	req := c.req("POST", "downloads/delta", nil)
	req.Body, err = base.JSONBody(q)
	if err != nil {
		return 0, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("version", "v1")
	res, err := c.transport.Open(ctx, req)
	if err != nil {
		return 0, false, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed:
		// Legacy dispatchers try to decode unknown POSTs as operations.
		// Only retry a full read when the server lacks this endpoint.
		if res.Header.Get("X-PackFS-Delta") != "" {
			return 0, false, decodeHTTPError(res)
		}
		return 0, false, nil
	case http.StatusNoContent:
		return 0, false, nil
	case http.StatusOK:
		if res.Header.Get("Content-Type") != DeltaMediaType {
			return 0, false, Invalid
		}
	default:
		return 0, false, decodeHTTPError(res)
	}
	n, err := applyDelta(ctx, res.Body, f, st.Size(), src.Size, clearHeaders, dst)
	return n, true, err
}

// Local copies dominate large deltas. Batch ReadAt and the verified file
// write together. An active checkout uses at most one chunk per worker.
var deltaBuffers = sync.Pool{New: func() any { return new([MaxChunk]byte) }}

func applyDelta(ctx context.Context, r io.Reader, src io.ReaderAt, oldSize, size int64, clearHeaders []byte, dst io.Writer) (int64, error) {
	var n uint32
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return 0, err
	}
	if n == 0 || n > MaxDeltaPlan {
		return 0, Invalid
	}
	meta := make([]byte, n)
	if _, err := io.ReadFull(r, meta); err != nil {
		return 0, err
	}
	var p DeltaPlan
	if json.Unmarshal(meta, &p) != nil || len(p.Headers)%24 != 0 || len(p.Headers) > maxChunkHeaders ||
		len(p.Clear) > maxChunkHeaders/24 || len(p.Spans) > int(MaxChunkFile/MinChunk)+1 {
		return 0, Invalid
	}
	var last uint32
	for i := 0; i < len(p.Headers); i += 24 {
		sector := binary.LittleEndian.Uint32(p.Headers[i:])
		if (i > 0 && sector <= last) || (int64(sector)+1)*512 > size {
			return 0, Invalid
		}
		last = sector
	}
	if len(p.Clear) > 0 {
		if len(clearHeaders) != 0 {
			return 0, Invalid
		}
		clearHeaders = make([]byte, len(p.Clear)*24)
		for i, s := range p.Clear {
			if (i > 0 && s <= p.Clear[i-1]) || (int64(s)+1)*512 > oldSize {
				return 0, Invalid
			}
			binary.LittleEndian.PutUint32(clearHeaders[i*24:], s)
		}
	}
	var pos int64
	sent := 4 + int64(n)
	buf := deltaBuffers.Get().(*[MaxChunk]byte)
	defer deltaBuffers.Put(buf)
	for _, s := range p.Spans {
		if s.Size < 1 || s.Size > size-pos || s.From < -1 || s.From >= 0 && s.Size > oldSize-s.From {
			return 0, Invalid
		}
		for left := s.Size; left > 0; {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			data := buf[:min(left, int64(len(buf)))]
			if s.From < 0 {
				if _, err := io.ReadFull(r, data); err != nil {
					return 0, err
				}
				sent += int64(len(data))
			} else {
				if n, err := src.ReadAt(data, s.From); err != nil {
					return 0, err
				} else if n != len(data) {
					return 0, io.ErrUnexpectedEOF
				}
				if len(clearHeaders) > 0 {
					zeroTarHeaders(data, s.From, clearHeaders)
				}
				s.From += int64(len(data))
			}
			for len(p.Headers) > 0 {
				start := int64(binary.LittleEndian.Uint32(p.Headers))*512 + 136 - pos
				if start >= int64(len(data)) {
					break
				}
				if start <= -20 {
					return 0, Invalid
				}
				copy(data[max(start, 0):], p.Headers[4+max(0, -start):24])
				if start+20 > int64(len(data)) {
					break
				}
				p.Headers = p.Headers[24:]
			}
			if n, err := dst.Write(data); err != nil {
				return 0, err
			} else if n != len(data) {
				return 0, io.ErrShortWrite
			}
			pos += int64(len(data))
			left -= int64(len(data))
		}
	}
	if pos != size || len(p.Headers) != 0 {
		return 0, Invalid
	}
	if _, err := io.ReadFull(r, buf[:1]); err != io.EOF {
		return 0, Invalid
	}
	return sent, nil
}
