package packfs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/url"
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
		_ = saveJSONFile(p.file, p)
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
		if readJSONFile(p.file, &prior) && validID(prior.ID) && time.Until(prior.Expires) > 0 && prior.Tags != nil && prior.Done != nil {
			var t Ticket
			e := c.syncCall(ctx, "POST", "uploads/"+prior.ID+"/resume", url.Values{"mode": {"sync"}}, fingerprint, &t)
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

// Both staged writes and sync key each CRC by the first part of the file,
// even when the server copied that part and the client received no ETag.
func (j *progress) completion(ticket Ticket, blobs []Part, src map[string]*item) Completion {
	r := Completion{ETags: j.Tags}
	if !ticket.ProviderCRC32 {
		return r
	}
	for i, p := range blobs {
		if !ticket.Targets[i].Multipart || i > 0 && blobs[i-1].File.Path == p.File.Path {
			continue
		}
		if sum := src[p.File.Path].checksum; sum != nil {
			if r.CRC32 == nil {
				r.CRC32 = make(map[int]uint32)
			}
			r.CRC32[i] = *sum
		}
	}
	return r
}

// Share one limit across standalone files, multipart sections and ZIPs.
// Stop scheduling on failure, but finish and journal in-flight create-only PUTs.
func (c *Client) sendFiles(ctx context.Context, t Ticket, u Upload, src map[string]*item, j *progress, workers int, groups [][]item, cached []packBuffer) (int64, error) {
	return c.sendFilesWithChunks(ctx, t, u, src, j, workers, groups, cached, nil, "uploads")
}

func (c *Client) sendFilesWithChunks(ctx context.Context, t Ticket, u Upload, src map[string]*item, j *progress, workers int, groups [][]item, cached []packBuffer, chunkPacks []chunkPack, route string) (int64, error) {
	if workers <= 0 {
		workers = 4
	}
	parts := u.Parts
	if len(t.Targets) != len(parts) {
		return 0, Invalid
	}
	// A single cached ZIP has no peers, progress journal or multipart
	// tags. Skip queue setup and keep the normal create-only PUT policy.
	if len(parts) == 1 && len(groups) == 1 && cached[0].chunks != nil && !t.Targets[0].Copied && !j.done(0) {
		if e := c.Put(ctx, t, 0, cached[0].reader(), parts[0].Size); e != nil {
			return 0, e
		}
		j.record(0, "", false)
		return parts[0].Size, nil
	}
	blobs := len(parts) - len(groups) - len(chunkPacks)
	if blobs < 0 {
		return 0, Invalid
	}
	offset := make([]int64, blobs)
	for i := 1; i < blobs; i++ {
		if parts[i].File == parts[i-1].File {
			offset[i] = offset[i-1] + parts[i-1].Size
		}
	}
	// An uncached ZIP can require up to PackLimit extra bytes.
	var rebuild sync.Mutex
	schedule, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	send := func(i int, tag *string) error {
		part := parts[i]
		if i < blobs {
			f, err := os.Open(src[part.File.Path].local)
			if err != nil {
				return err
			}
			defer f.Close()
			return retryPart(ctx, t.Targets[i].Multipart, func() error {
				return c.put(ctx, route, t, i, io.NewSectionReader(f, offset[i], part.Size), part.Size, tag)
			})
		}
		if i < blobs+len(chunkPacks) {
			cp := chunkPacks[i-blobs]
			if cp.path != "" {
				f, err := os.Open(cp.path)
				if err != nil {
					return err
				}
				defer f.Close()
				return c.Put(ctx, t, i, f, part.Size)
			}
			return c.Put(ctx, t, i, bytes.NewReader(cp.data), part.Size)
		}
		zipIdx := i - blobs - len(chunkPacks)
		b := &cached[zipIdx]
		if b.chunks != nil {
			return c.Put(ctx, t, i, b.reader(), part.Size)
		}
		rebuild.Lock()
		defer rebuild.Unlock()
		if schedule.Err() != nil {
			return context.Cause(schedule)
		}
		var buf bytes.Buffer
		buf.Grow(int(part.Size))
		p, err := pack(ctx, u.Path, groups[zipIdx], &buf)
		if err != nil {
			return err
		}
		if p.Digest != part.Digest || p.Size != part.Size {
			return errors.New("source changed during upload")
		}
		return c.Put(ctx, t, i, bytes.NewReader(buf.Bytes()), part.Size)
	}
	var next atomic.Int64
	var sent atomic.Int64
	var wg sync.WaitGroup
	for range min(workers, 8, len(parts)) {
		wg.Go(func() {
			for schedule.Err() == nil {
				i := int(next.Add(1) - 1)
				if i >= len(parts) {
					return
				}
				if t.Targets[i].Copied || j.done(i) {
					continue
				}
				var tag string
				if err := send(i, &tag); err != nil {
					stop(err)
					return
				}
				sent.Add(parts[i].Size)
				j.record(i, tag, t.Targets[i].Multipart)
			}
		})
	}
	wg.Wait()
	return sent.Load(), context.Cause(schedule)
}
