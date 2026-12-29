package tree

import (
	"bytes"
	"context"
	"github.com/wolvever/packfs/internal/store"
	g "github.com/wolvever/packfs/sdk"
)

func (t *Tree) Resume(ctx context.Context, id string, u g.Upload) (g.Ticket, error) {
	return t.resume(ctx, id, u, 0)
}

func (t *Tree) resume(ctx context.Context, id string, u g.Upload, version int) (g.Ticket, error) {
	var out g.Ticket
	s, e := t.ticket(ctx, id, version)
	if e == Bad {
		return out, Missing
	}
	if e != nil {
		return out, e
	}
	if u.Token == "" {
		u.Token = s.Token
	}
	if s.Version != version || !bytes.Equal(JSON(u), JSON(s.Upload)) {
		return out, Missing
	}
	out = g.Ticket{ProviderCRC32: s.ProviderCRC32 && t.TrustClientSHA256, ID: id, Expires: s.Expires, Targets: make([]g.Target, len(s.Parts))}
	d, ok := t.DB.(store.Direct)
	if !ok {
		return out, nil
	}
	for i := 0; i < len(s.Parts); {
		end := fileEnd(s.Parts, i)
		if upload := s.Multipart[i]; upload != "" {
			m, ok := t.DB.(store.Multipart)
			if !ok {
				return out, Bad
			}
			for k := i; k < end; k++ {
				if s.Copied[k] != "" {
					out.Targets[k] = g.Target{Multipart: true, Copied: true}
					continue
				}
				a, e := m.SignPart(ctx, t.Key(blobKey(id, i)), upload, k-i+1, s.Parts[k].Size)
				if e != nil {
					return out, mapStoreErr(e)
				}
				out.Targets[k] = toTarget(a, true)
			}
		} else {
			a, e := d.Sign(ctx, t.Key(partKey(id, i)), s.Parts[i].Size)
			if e != nil {
				return out, mapStoreErr(e)
			}
			out.Targets[i] = toTarget(a, false)
		}
		i = end
	}
	return out, nil
}
