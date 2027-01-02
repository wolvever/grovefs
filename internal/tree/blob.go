package tree

import (
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"errors"
	"hash"
	"hash/crc32"
	"io"
	"time"

	"github.com/wolvever/packfs/api"
	"github.com/wolvever/packfs/internal/store"
	"golang.org/x/sync/errgroup"
)

func fileEnd(parts []api.Part, first int) int {
	end := first + 1
	if file := parts[first].File; file != nil {
		for end < len(parts) && parts[end].File != nil && *parts[end].File == *file {
			end++
		}
	}
	return end
}

func toTarget(u store.SignedURL, multipart bool) api.Target {
	return api.Target{URL: u.URL, Headers: u.Headers, Multipart: multipart}
}

func toUploadParts(parts []api.Part) []store.UploadPart {
	out := make([]store.UploadPart, len(parts))
	for i, p := range parts {
		out[i] = store.UploadPart{Size: p.Size, ETag: p.ETag}
	}
	return out
}

func mapStoreErr(err error) error {
	if errors.Is(err, store.Invalid) {
		return Bad
	}
	return err
}

// The suffix separates the immutable object from disk staging keys. Only the
// server can complete this object. Upload URLs grant access to numbered parts.
func blobKey(id string, first int) string { return partKey(id, first) + ".blob" }

func (s *session) targets(ctx context.Context, t *Tree, ticket *api.Ticket) error {
	d, direct := t.DB.(store.Direct)
	m, native := t.DB.(store.Multipart)
	ticket.Targets = make([]api.Target, len(s.Parts))
	seen := map[string]bool{}
	copier, canCopy := t.DB.(store.PartCopier)
	var base *Tx
	for i := 0; i < len(s.Parts); {
		end := fileEnd(s.Parts, i)
		p := s.Parts[i]
		if p.File != nil {
			if seen[p.File.Path] || !validDigest(p.File.Digest) {
				return Bad
			}
			seen[p.File.Path] = true
			var size int64
			for j := i; j < end; j++ {
				if j < end-1 && s.Parts[j].Size < 5<<20 {
					return Bad
				}
				size += s.Parts[j].Size
			}
			if size != p.File.Size {
				return Bad
			}
		}
		if direct && end > i+1 {
			if !native {
				return errors.New("object store does not support multipart upload")
			}
			key := t.Key(blobKey(ticket.ID, i))
			start := m.Start
			if checked, ok := t.DB.(store.CheckedMultipart); ok && t.TrustClientSHA256 {
				start = checked.StartCRC32
				s.ProviderCRC32 = true
				ticket.ProviderCRC32 = true
			}
			id, e := start(ctx, key)
			if e != nil {
				return e
			}
			if s.Multipart == nil {
				s.Multipart = map[int]string{}
			}
			s.Multipart[i] = id
			var src Segment
			if s.Reuse && canCopy && s.Base != "" && s.Base != "0" {
				if base == nil {
					base, e = t.Open(ctx, s.Base)
					if e != nil {
						return e
					}
				}
				old, err := base.Lookup(p.File.Path)
				if err == nil && len(old.Data) == 1 && old.Data[0].Offset == 0 {
					src = old.Data[0]
				} else if err != nil && !errors.Is(err, Missing) {
					return err
				}
			}
			var jobs errgroup.Group
			jobs.SetLimit(4)
			tags := make([]string, end-i)
			stride := src.PartSize
			if stride == 0 {
				stride = api.PackLimit
			}
			var off int64
			for j := i; j < end; j++ {
				idx := j - i
				part := s.Parts[j]
				pos := off
				off += part.Size
				if idx < len(src.Parts) && src.Parts[idx] == part.Digest && pos == int64(idx)*stride && part.Size == min(stride, src.Length-pos) {
					jobs.Go(func() error {
						tag, err := copier.CopyPart(ctx, key, id, idx+1, store.Part{Key: t.Key(src.Key), Off: pos, Size: part.Size})
						if err == nil && tag == "" {
							return Bad
						}
						tags[idx] = tag
						return err
					})
				}
			}
			if e = jobs.Wait(); e != nil {
				return e
			}
			// Only immutable ranges copied by this server can reuse hash state.
			if state := src.Prefix; state != nil && state.Count > 0 && state.Count == len(src.Parts)-1 && state.Count < len(tags) {
				copied := true
				for _, tag := range tags[:state.Count] {
					if tag == "" {
						copied = false
						break
					}
				}
				if copied {
					if s.Prefixes == nil {
						s.Prefixes = map[int]*prefixState{}
					}
					s.Prefixes[i] = state
				}
			}
			for j := i; j < end; j++ {
				if tags[j-i] != "" {
					if s.Copied == nil {
						s.Copied = map[int]string{}
					}
					s.Copied[j] = tags[j-i]
					ticket.Targets[j] = api.Target{Copied: true, Multipart: true}
					continue
				}
				target, e := m.SignPart(ctx, key, id, j-i+1, s.Parts[j].Size)
				if e != nil {
					return mapStoreErr(e)
				}
				if target.URL == "" {
					return errors.New("empty multipart upload URL")
				}
				ticket.Targets[j] = toTarget(target, true)
			}
		} else if direct {
			target, e := d.Sign(ctx, t.Key(partKey(ticket.ID, i)), p.Size)
			if e != nil {
				return mapStoreErr(e)
			}
			ticket.Targets[i] = toTarget(target, false)
		}
		i = end
	}
	return nil
}

func (s *session) abort(ctx context.Context, t *Tree, ticket string) {
	if len(s.Multipart) == 0 {
		return
	}
	m, ok := t.DB.(store.Multipart)
	if !ok {
		return
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	for first, id := range s.Multipart {
		_ = m.Abort(cleanup, t.Key(blobKey(ticket, first)), id)
	}
}

// Save one server-only checkpoint before the last part. At most one pair
// of hash states is stored per file, independent of its size.
type prefixState struct {
	Count    int
	SHA, CRC []byte
}
type verifier struct {
	h          hash.Hash
	crc        hash.Hash32
	skip       int
	offset     int64
	checkpoint *prefixState
}

// Only regular multipart layouts support copy. A partial SHA-256 block
// would also put source bytes in the serialized hash state.
func prefixBytes(parts []api.Part, count int) int64 {
	if count < 1 || count >= len(parts) {
		return 0
	}
	stride := parts[0].Size
	if stride < 5<<20 || stride > api.PackLimit || stride%sha256.BlockSize != 0 {
		return 0
	}
	for _, part := range parts[1:count] {
		if part.Size != stride {
			return 0
		}
	}
	return int64(count) * stride
}

func newVerifier(p *prefixState, parts []api.Part) *verifier {
	v := &verifier{h: sha256.New(), crc: crc32.NewIEEE()}
	if p == nil {
		return v
	}
	offset := prefixBytes(parts, p.Count)
	if offset == 0 {
		return v
	}
	// If a future Go release changes its encoding, reread from byte zero.
	sh, ok := v.h.(encoding.BinaryUnmarshaler)
	cr, ok2 := v.crc.(encoding.BinaryUnmarshaler)
	if ok && ok2 && sh.UnmarshalBinary(p.SHA) == nil && cr.UnmarshalBinary(p.CRC) == nil {
		v.skip = p.Count
		v.offset = offset
	} else {
		v.h.Reset()
		v.crc.Reset()
	}
	return v
}
func (v *verifier) savePrefix(count int) {
	a, ok := v.h.(encoding.BinaryMarshaler)
	b, ok2 := v.crc.(encoding.BinaryMarshaler)
	if !ok || !ok2 {
		return
	}
	sh, e := a.MarshalBinary()
	cr, e2 := b.MarshalBinary()
	if e == nil && e2 == nil {
		v.checkpoint = &prefixState{count, sh, cr}
	}
}
func (v *verifier) verifyBlob(ctx context.Context, t *Tree, id string, first int, parts []api.Part, whole io.Reader, dst io.Writer) (uint32, error) {
	h, crc := v.h, v.crc
	out := io.MultiWriter(dst, h, crc)
	scratch := make([]byte, 128<<10)
	total := v.offset
	isDisk := false
	if t != nil {
		_, isDisk = t.DB.(store.Disk)
	}
	for i, p := range parts {
		if i < v.skip {
			continue
		}
		if whole != nil && i > 0 && i == len(parts)-1 && p.Size <= parts[0].Size && total == prefixBytes(parts, i) {
			v.savePrefix(i)
		}
		if e := ctx.Err(); e != nil {
			return 0, e
		}
		var src io.Reader
		var stage io.ReadCloser
		if whole == nil {
			var e error
			stage, _, e = t.DB.Get(ctx, t.Key(partKey(id, first+i)), 0, -1)
			if e != nil {
				return 0, e
			}
			src = io.LimitReader(stage, p.Size+1)
		} else {
			src = io.LimitReader(whole, p.Size)
		}
		// Disk.Put already verified each part's length and SHA-256 on upload.
		checkPart := len(parts) > 1 && !(whole == nil && isDisk)
		check, sink := h, out
		if checkPart {
			check = sha256.New()
			sink = io.MultiWriter(out, check)
		}
		n, e := io.CopyBuffer(sink, src, scratch)
		if stage != nil {
			e = finishRead(stage, e)
		}
		if e != nil {
			return 0, e
		}
		if n != p.Size || (len(parts) == 1 || checkPart) && hex.EncodeToString(check.Sum(nil)) != p.Digest {
			return 0, Bad
		}
		total += n
	}
	if whole != nil {
		n, e := io.CopyN(io.Discard, whole, 1)
		if n != 0 {
			return 0, Bad
		}
		if e != io.EOF {
			return 0, e
		}
	}
	file := parts[0].File
	if total != file.Size || hex.EncodeToString(h.Sum(nil)) != file.Digest {
		return 0, Bad
	}
	return crc.Sum32(), nil
}

// Pipe the staging files through verification into a single atomic disk write.
// A failed read or a mismatched checksum leaves the staging files available.
func (t *Tree) join(ctx context.Context, id, key string, first int, parts []api.Part) (uint32, error) {
	r, w := io.Pipe()
	var crc uint32
	done := make(chan error, 1)
	go func() {
		var e error
		crc, e = newVerifier(nil, parts).verifyBlob(ctx, t, id, first, parts, nil, w)
		w.CloseWithError(e)
		done <- e
	}()
	err := t.DB.Put(ctx, t.Key(key), r, parts[0].File.Size, "")
	r.CloseWithError(err)
	verifyErr := <-done
	if err != nil {
		return 0, err
	}
	if verifyErr != nil {
		return 0, verifyErr
	}
	for i := range parts {
		// GC can finish interrupted cleanup. Replays read the final object.
		_ = t.DB.Delete(ctx, t.Key(partKey(id, first+i)))
	}
	return crc, nil
}

func (t *Tree) blob(ctx context.Context, id string, first int, upload string, parts []api.Part, v *Entry, checksum *uint32, prefix *prefixState) error {
	key := partKey(id, first)
	checked := false
	if len(parts) > 1 {
		key = blobKey(id, first)
		if upload != "" {
			m, ok := t.DB.(store.Multipart)
			if !ok {
				return errors.New("multipart backend unavailable")
			}
			var err error
			upParts := toUploadParts(parts)
			provider, ok := t.DB.(store.CheckedMultipart)
			if checksum != nil && ok {
				checked, err = provider.CompleteCRC32(ctx, t.Key(key), upload, upParts, v.Size, *checksum)
			} else {
				err = m.Complete(ctx, t.Key(key), upload, upParts)
			}
			// A lost completion response or competing commit can consume the ID.
			// In both cases check the immutable object before publishing its key.
			if err != nil && !errors.Is(err, store.Missing) && !errors.Is(err, store.Conflict) {
				return mapStoreErr(err)
			}
			if checksum != nil && ok && (!checked || err != nil) {
				checked, err = provider.CheckCRC32(ctx, t.Key(key), v.Size, *checksum)
				if err != nil {
					return mapStoreErr(err)
				}
			}
		}
	}
	verify := newVerifier(prefix, parts)
	if checked {
		v.CRC = *checksum
		v.Verification = "crc32"
	} else {
		r, _, e := t.DB.Get(ctx, t.Key(key), verify.offset, -1)
		if len(parts) > 1 && upload == "" && errors.Is(e, store.Missing) {
			if _, direct := t.DB.(store.Direct); direct {
				return Bad
			}
			v.CRC, e = t.join(ctx, id, key, first, parts)
		} else if e == nil {
			v.CRC, e = verify.verifyBlob(ctx, t, id, first, parts, r, io.Discard)
			e = finishRead(r, e)
		}
		if e != nil {
			return e
		}
	}
	v.Data = []Segment{{Key: key, Length: v.Size, Prefix: verify.checkpoint}}
	if len(parts) > 1 {
		stride := parts[0].Size
		if stride != api.PackLimit {
			v.Data[0].PartSize = stride
		}
		for i, p := range parts {
			if i < len(parts)-1 && p.Size != stride || p.Size > stride {
				v.Data[0].Parts = nil
				break
			}
			v.Data[0].Parts = append(v.Data[0].Parts, p.Digest)
		}
	}
	return nil
}
