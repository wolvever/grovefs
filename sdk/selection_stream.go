package packfs

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"path"
	"runtime"
	"slices"
	"strings"

	"github.com/wolvever/packfs/internal/codec"
	"golang.org/x/sync/errgroup"
)

type pullJob struct {
	k      string
	file   *zip.File
	method uint16
	raw    []byte
}

// GET frames use the complete, pinned inventory. A partial local hit
// or a member larger than one frame keeps the ZIP path.
func stageSelection(want map[string]bool, src map[string]File) bool {
	if len(want) < 256 || len(want) > MaxEntries {
		return false
	}
	for k, f := range src {
		if !f.Directory && (!want[k] || f.Size > 32<<10) {
			return false
		}
	}
	return true
}

// Interleave distant groups so that adjacent workers are less likely to
// rename into the same directory at once.
func spread(i, count, workers int) int {
	if count < workers*2 {
		return i
	}
	col := i % workers
	return col*(count/workers) + min(col, count%workers) + i/workers
}

// A batch owns a parent handle. Group jobs with the same parent
// so that nested directories do not split groups of siblings.
func siblingGroups(jobs []pullJob, workers int) [][]pullJob {
	parent := func(j pullJob) string { d, _ := path.Split(j.k); return d }
	slices.SortFunc(jobs, func(a, b pullJob) int { return strings.Compare(parent(a), parent(b)) })
	limit := min(32, (len(jobs)+workers-1)/workers)
	var ranges [][]pullJob
	for len(jobs) > 0 {
		dir := parent(jobs[0])
		end := 1
		for end < len(jobs) && end < limit && parent(jobs[end]) == dir {
			end++
		}
		ranges = append(ranges, jobs[:end:end])
		jobs = jobs[end:]
	}
	// Reorder only slice descriptors. File data stays in its original batch.
	out := make([][]pullJob, len(ranges))
	for i := range out {
		out[i] = ranges[spread(i, len(ranges), workers)]
	}
	return out
}

// The path comes only from the pinned request. Validate the exact frame
// boundary as well as the decoded size. The caller verifies the digest.
func (j pullJob) decode(dst []byte) ([]byte, error) {
	if j.method == zip.Store {
		if len(j.raw) != len(dst) {
			return nil, Invalid
		}
		return j.raw, nil
	}
	input := bytes.NewReader(j.raw)
	r := codec.OpenFlate(input)
	defer r.Close()
	if _, err := io.ReadFull(r, dst); err != nil {
		return nil, err
	}
	var extra [1]byte
	if _, err := io.ReadFull(r, extra[:]); err != io.EOF || input.Len() != 0 || r.Buffered() != 0 {
		return nil, Invalid
	}
	return dst, nil
}

// Start writing after a small batch. The request is in path order, but
// packs from different revisions can scatter siblings across the stream.
// In that case sort a larger window to reuse the checked parent handles.
func readSelection(ctx context.Context, r io.Reader, names []string, src map[string]File, send func([]pullJob) error) (int64, error) {
	batchSize, batchBytes := 128, 256<<10
	var previous uint32
	var jumps int
	seen := make([]bool, len(names))
	rd := bufio.NewReaderSize(r, 64<<10)
	var sent int64
	var batch []pullJob
	var data []byte
	var hdr [10]byte
	for i := range names {
		if err := ctx.Err(); err != nil {
			return sent, err
		}
		if _, err := io.ReadFull(rd, hdr[:]); err != nil {
			return sent, err
		}
		sent += 10
		index := binary.LittleEndian.Uint32(hdr[:4])
		size := binary.LittleEndian.Uint32(hdr[4:8])
		method := binary.LittleEndian.Uint16(hdr[8:])
		if index >= uint32(len(names)) || seen[index] || size > 32<<10 || (method != zip.Deflate && method != zip.Store) {
			return sent, Invalid
		}
		seen[index] = true
		if runtime.GOOS == "linux" && i < 128 {
			if i != 0 && index != previous+1 {
				jumps++
			}
			previous = index
		}
		name := names[index]
		v, ok := src[name]
		if !ok || v.Directory || v.Symlink != "" || v.Size < 0 || v.Size > 32<<10 {
			return sent, Invalid
		}
		// A zero-length first record must still own a non-nil slice.
		// The checkout writer uses nil to select its streaming copy path.
		if data == nil || len(batch) == batchSize || len(data) < int(size) {
			if len(batch) > 0 {
				if err := send(batch); err != nil {
					return sent, err
				}
				if jumps >= 96 && len(names)-i >= 512 {
					batchSize, batchBytes = 1024, 1<<20
				}
			}
			batch = make([]pullJob, 0, batchSize)
			data = make([]byte, batchBytes)
		}
		raw := data[:size:size]
		if _, err := io.ReadFull(rd, raw); err != nil {
			return sent, err
		}
		sent += int64(size)
		data = data[size:]
		batch = append(batch, pullJob{k: name, method: method, raw: raw})
	}
	if _, err := rd.ReadByte(); err != io.EOF {
		return sent, Invalid
	}
	if len(batch) > 0 {
		return sent, send(batch)
	}
	return sent, nil
}

// Older servers and ineligible selections return the same ZIP in this
// response. Never issue another request after receiving a partial stream.
func (c *Client) streamSelection(ctx context.Context, s Selection, full bool, src map[string]File, fallback io.Writer, workers int, apply func(context.Context, []pullJob) error) (int64, bool, error) {
	group, child := errgroup.WithContext(ctx)
	res, err := c.openSelection(child, s, true, full)
	if err != nil {
		group.Wait()
		return 0, false, err
	}
	defer res.Body.Close()
	if res.Header.Get("Content-Type") != SelectionMediaType {
		_, err = io.Copy(fallback, res.Body)
		group.Wait()
		return 0, false, err
	}
	batches := make(chan []pullJob, 16)
	var n int64
	group.Go(func() error {
		defer close(batches)
		var e error
		n, e = readSelection(child, res.Body, s.Paths, src, func(batch []pullJob) error {
			if full {
				// A new directory needs no parent handles. Schedule files
				// independently so a slow create cannot hold up its siblings.
				for i := range batch {
					j := spread(i, len(batch), workers)
					select {
					case batches <- batch[j : j+1 : j+1]:
					case <-child.Done():
						return child.Err()
					}
				}
				return nil
			}
			for _, siblings := range siblingGroups(batch, workers) {
				select {
				case batches <- siblings:
				case <-child.Done():
					return child.Err()
				}
			}
			return nil
		})
		return e
	})
	for range workers {
		group.Go(func() error {
			for jobs := range batches {
				if err := apply(child, jobs); err != nil {
					return err
				}
			}
			return nil
		})
	}
	err = group.Wait()
	return n, true, err
}
