package packfs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

type transient struct{ error }
type progress struct {
	ID      string
	Expires time.Time
	Tags    map[int]string
	Done    map[int]bool
	file    string
	mu      sync.Mutex
}

func (p *progress) done(i int) bool { p.mu.Lock(); defer p.mu.Unlock(); return p.Done[i] }
func (p *progress) record(i int, tag string, native bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i >= 0 {
		p.Done[i] = true
		if native && tag != "" {
			p.Tags[i] = tag
		}
	}
	if p.file != "" {
		_ = saveLocal(p.file, p)
	}
}
func (c *Client) start(ctx context.Context, u Upload, o Options, local string) (Ticket, *progress, error) {
	p := &progress{Tags: map[int]string{}, Done: map[int]bool{}}
	// A retry must match the entire transfer plan, including the base revision.
	if o.CacheDir != "" && len(u.Parts) > 1 {
		fingerprint := u
		fingerprint.Token = o.Token
		b, _ := json.Marshal(fingerprint)
		p.file = c.localKey(o.CacheDir, local, u.Path) + "-" + Hash(b) + ".upload"
		var prior progress
		if readLocal(p.file, &prior) && validID(prior.ID) && time.Until(prior.Expires) > 0 && prior.Tags != nil && prior.Done != nil {
			var t Ticket
			e := c.call(ctx, "POST", "uploads/"+prior.ID+"/resume", nil, fingerprint, &t)
			if e == nil && len(t.Targets) == len(u.Parts) && t.ID == prior.ID {
				prior.file = p.file
				return t, &prior, nil
			}
			if e != nil && !missing(e) {
				return t, nil, e
			}
		}
	}
	t, e := c.Begin(ctx, u)
	if e != nil {
		return t, nil, e
	}
	p.ID = t.ID
	p.Expires = t.Expires
	if p.file != "" {
		p.record(-1, "", false)
	}
	return t, p, nil
}

// Retry only a replayable provider part. A create-only PUT cannot be
// repeated safely after a lost response.
func retryPart(ctx context.Context, replayable bool, send func() error) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := send()
		var retry transient
		if err == nil || !replayable || attempt >= 3 || !errors.As(err, &retry) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(100+rand.IntN(100)) * time.Millisecond << attempt):
		}
	}
}
func (c *Client) sendFiles(ctx context.Context, t Ticket, parts []Part, src map[string]*item, j *progress, workers int) (int64, error) {
	if workers <= 0 {
		workers = 4
	}
	workers = min(workers, 8)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var sent atomic.Int64
	for start := 0; start < len(parts); {
		end := start + 1
		for end < len(parts) && parts[end].File == parts[start].File {
			end++
		}
		f, err := os.Open(src[parts[start].File.Path].local)
		if err != nil {
			return sent.Load(), err
		}
		count := 1
		if t.Targets[start].Multipart {
			count = min(end-start, workers)
		}
		var wg sync.WaitGroup
		for worker := range count {
			wg.Go(func() {
				for i := start + worker; i < end; i += count {
					if ctx.Err() != nil {
						return
					}
					target := t.Targets[i]
					if target.Copied || j.done(i) {
						continue
					}
					n := parts[i].Size
					var tag string
					err := retryPart(ctx, target.Multipart, func() error {
						return c.put(ctx, t, i, io.NewSectionReader(f, int64(i-start)*parts[start].Size, n), n, &tag)
					})
					if err != nil {
						cancel(err)
						return
					}
					sent.Add(n)
					j.record(i, tag, target.Multipart)
				}
			})
		}
		wg.Wait()
		f.Close()
		if e := context.Cause(ctx); e != nil {
			return sent.Load(), e
		}
		start = end
	}
	return sent.Load(), nil
}
