package tree

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"golang.org/x/sync/errgroup"
	"hash/crc32"
	"io"
	"time"

	"github.com/wolvever/packfs/internal/store"
	g "github.com/wolvever/packfs/sdk"
)

func fileEnd(parts []g.Part, first int) int {
	end := first + 1
	if file := parts[first].File; file != nil {
		for end < len(parts) && parts[end].File != nil && *parts[end].File == *file {
			end++
		}
	}
	return end
}

// The suffix separates the immutable object from disk staging keys. Only the
// server can complete this object. Upload URLs grant access to numbered parts.
func blobKey(id string, first int) string { return partKey(id, first) + ".blob" }

func (s *session) targets(ctx context.Context, t *Tree, ticket *g.Ticket) error {
	d, direct := t.DB.(store.Direct)
	m, native := t.DB.(store.Multipart)
	ticket.Targets = make([]g.Target, len(s.Parts))
	seen := map[string]bool{}
	copier, canCopy := t.DB.(store.PartCopier)
	var base *Tx
	for i := 0; i < len(s.Parts); {
		end := fileEnd(s.Parts, i)
		p := s.Parts[i]
		if p.File != nil {
			if seen[p.File.Path] || len(p.File.Digest) != 64 {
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
			id, e := m.Start(ctx, key)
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
			var off int64
			for j := i; j < end; j++ {
				idx := j - i
				part := s.Parts[j]
				pos := off
				off += part.Size
				if idx < len(src.Parts) && src.Parts[idx] == part.Digest && pos == int64(idx)*g.PackLimit && part.Size == min(int64(g.PackLimit), src.Length-pos) {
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
			for j := i; j < end; j++ {
				if tags[j-i] != "" {
					if s.Copied == nil {
						s.Copied = map[int]string{}
					}
					s.Copied[j] = tags[j-i]
					ticket.Targets[j] = g.Target{Copied: true, Multipart: true}
					continue
				}
				target, e := m.SignPart(ctx, key, id, j-i+1, s.Parts[j].Size)
				if e != nil {
					return e
				}
				if target.URL == "" {
					return errors.New("empty multipart upload URL")
				}
				target.Multipart = true
				ticket.Targets[j] = target
			}
		} else if direct {
			target, e := d.Sign(ctx, t.Key(partKey(ticket.ID, i)), p)
			if e != nil {
				return e
			}
			ticket.Targets[i] = target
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

// One pass computes the ZIP CRC and verifies the original SHA-256 contract.
// A provider multipart ETag does not prove the whole-file digest.
func (t *Tree) verifyBlob(ctx context.Context, id string, first int, parts []g.Part, whole io.Reader, dst io.Writer) (uint32, error) {
	h, crc := sha256.New(), crc32.NewIEEE()
	out := io.MultiWriter(dst, h, crc)
	scratch := make([]byte, 128<<10)
	var total int64
	for i, p := range parts {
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
		check, sink := h, out
		if len(parts) > 1 {
			check = sha256.New()
			sink = io.MultiWriter(out, check)
		}
		n, e := io.CopyBuffer(sink, src, scratch)
		if stage != nil {
			stage.Close()
		}
		if e != nil {
			return 0, e
		}
		if n != p.Size || hex.EncodeToString(check.Sum(nil)) != p.Digest {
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
func (t *Tree) join(ctx context.Context, id, key string, first int, parts []g.Part) (uint32, error) {
	r, w := io.Pipe()
	var crc uint32
	done := make(chan error, 1)
	go func() {
		var e error
		crc, e = t.verifyBlob(ctx, id, first, parts, nil, w)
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

func (t *Tree) blob(ctx context.Context, id string, first int, upload string, parts []g.Part, v *Entry) error {
	key := partKey(id, first)
	if len(parts) > 1 {
		key = blobKey(id, first)
		if upload != "" {
			m, ok := t.DB.(store.Multipart)
			if !ok {
				return errors.New("multipart backend unavailable")
			}
			err := m.Complete(ctx, t.Key(key), upload, parts)
			// A lost completion response or competing commit can consume the ID.
			// In both cases check the immutable object before publishing its key.
			if err != nil && !errors.Is(err, store.Missing) && !errors.Is(err, store.Conflict) {
				return err
			}
		}
	}
	r, _, e := t.DB.Get(ctx, t.Key(key), 0, -1)
	if len(parts) > 1 && upload == "" && errors.Is(e, store.Missing) {
		if _, direct := t.DB.(store.Direct); direct {
			return Bad
		}
		v.CRC, e = t.join(ctx, id, key, first, parts)
	} else if e == nil {
		defer r.Close()
		v.CRC, e = t.verifyBlob(ctx, id, first, parts, r, io.Discard)
	}
	if e != nil {
		return e
	}
	v.Data = []Segment{{Key: key, Length: v.Size}}
	if len(parts) > 1 {
		for i, p := range parts {
			if i < len(parts)-1 && p.Size != g.PackLimit {
				v.Data[0].Parts = nil
				break
			}
			v.Data[0].Parts = append(v.Data[0].Parts, p.Digest)
		}
	}
	return nil
}
