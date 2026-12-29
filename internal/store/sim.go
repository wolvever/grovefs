package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrSimLostReply simulates a network drop after the server committed the write.
var ErrSimLostReply = errors.New("simulated lost reply after write")

// ErrSimInjected simulates a transient fault before the storage operation executes.
var ErrSimInjected = errors.New("simulated storage fault")

type simObj struct {
	data    []byte
	etag    string
	modTime time.Time
}

type simMultipart struct {
	key     string
	parts   map[int][]byte
	crc32   bool
	aborted bool
}

// SimStore is an in-memory object store with strict conditional PUT semantics,
// virtual time, batch delete tracking, and deterministic seeded fault injection.
type SimStore struct {
	mu      sync.Mutex
	rng     *rand.Rand
	now     time.Time
	objects map[string]simObj
	uploads map[string]*simMultipart
	seq     int64

	FailGetRate      float64
	FailPutRate      float64
	DropAfterPutRate float64
	FailDeleteRate   float64

	Gets          int64
	Puts          int64
	Deletes       int64
	DeleteBatches int64
	LostReplies   int64
	Aborts        int64
}

func NewSimStore(seed uint64) *SimStore {
	return &SimStore{
		rng:     rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
		now:     time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		objects: make(map[string]simObj),
		uploads: make(map[string]*simMultipart),
	}
}

func (s *SimStore) Now() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now
}

func (s *SimStore) Advance(d time.Duration) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = s.now.Add(d)
	return s.now
}

func (s *SimStore) roll(rate float64) bool {
	return rate > 0 && s.rng.Float64() < rate
}

func (s *SimStore) nextTag() string {
	s.seq++
	return fmt.Sprintf(`"sim-%d"`, s.seq)
}

func (s *SimStore) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Gets++
	if s.roll(s.FailGetRate) {
		return nil, "", ErrSimInjected
	}
	obj, ok := s.objects[key]
	if !ok {
		return nil, "", Missing
	}
	if n == 0 {
		return io.NopCloser(bytes.NewReader(nil)), obj.etag, nil
	}
	if off < 0 || off > int64(len(obj.data)) {
		return nil, "", io.ErrUnexpectedEOF
	}
	end := int64(len(obj.data))
	if n > 0 {
		if off+n > end {
			return nil, "", io.ErrUnexpectedEOF
		}
		end = off + n
	}
	cp := bytes.Clone(obj.data[off:end])
	return io.NopCloser(bytes.NewReader(cp)), obj.etag, nil
}

func (s *SimStore) Put(ctx context.Context, key string, r io.Reader, n int64, match string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(r, n+1))
	if err != nil {
		return err
	}
	if int64(len(data)) != n {
		return io.ErrUnexpectedEOF
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Puts++
	if s.roll(s.FailPutRate) {
		return ErrSimInjected
	}
	old, exists := s.objects[key]
	if match == "" {
		if exists {
			return Conflict
		}
	} else if !exists || old.etag != match {
		return Conflict
	}
	s.objects[key] = simObj{data: data, etag: s.nextTag(), modTime: s.now}
	if s.roll(s.DropAfterPutRate) {
		s.LostReplies++
		return ErrSimLostReply
	}
	return nil
}

func (s *SimStore) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Deletes++
	if s.roll(s.FailDeleteRate) {
		return ErrSimInjected
	}
	delete(s.objects, key)
	return nil
}

func (s *SimStore) DeleteBatch(ctx context.Context, keys []string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	const batchSize = 1000
	deleted := 0
	for len(keys) > 0 {
		n := min(len(keys), batchSize)
		chunk := keys[:n]
		keys = keys[n:]
		s.mu.Lock()
		s.DeleteBatches++
		if s.roll(s.FailDeleteRate) {
			s.mu.Unlock()
			return deleted, ErrSimInjected
		}
		for _, k := range chunk {
			s.Deletes++
			delete(s.objects, k)
			deleted++
		}
		s.mu.Unlock()
	}
	return deleted, nil
}

func (s *SimStore) Walk(ctx context.Context, prefix string, fn func(string, time.Time) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	type item struct {
		key string
		mod time.Time
	}
	var items []item
	for k, v := range s.objects {
		if strings.HasPrefix(k, prefix) {
			items = append(items, item{k, v.modTime})
		}
	}
	s.mu.Unlock()
	sort.Slice(items, func(i, j int) bool { return items[i].key < items[j].key })
	for _, it := range items {
		if err := fn(it.key, it.mod); err != nil {
			return err
		}
	}
	return nil
}

func (s *SimStore) Minimum() int64 { return 128 << 10 }

func (s *SimStore) Compose(ctx context.Context, key string, r io.ReaderAt, parts []Part) error {
	var buf bytes.Buffer
	for i, p := range parts {
		if p.Size < s.Minimum() && i < len(parts)-1 {
			return Invalid
		}
		if p.Key != "" {
			rc, _, err := s.Get(ctx, p.Key, p.Off, p.Size)
			if err != nil {
				return err
			}
			_, err = io.CopyN(&buf, rc, p.Size)
			rc.Close()
			if err != nil {
				return err
			}
		} else if _, err := io.CopyN(&buf, io.NewSectionReader(r, p.Off, p.Size), p.Size); err != nil {
			return err
		}
	}
	return Save(ctx, s, key, buf.Bytes(), "")
}

func (s *SimStore) Start(ctx context.Context, key string) (string, error) {
	return s.startMP(key, false)
}

func (s *SimStore) StartCRC32(ctx context.Context, key string) (string, error) {
	return s.startMP(key, true)
}

func (s *SimStore) startMP(key string, crc bool) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	id := "mp-" + strconv.FormatInt(s.seq, 10)
	s.uploads[id] = &simMultipart{key: key, parts: make(map[int][]byte), crc32: crc}
	return id, nil
}

func (s *SimStore) PutPart(id string, num int, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.uploads[id]
	if !ok || u.aborted {
		return Missing
	}
	u.parts[num] = bytes.Clone(data)
	return nil
}

func (s *SimStore) SignPart(ctx context.Context, key, id string, num int, size int64) (SignedURL, error) {
	return SignedURL{URL: "https://sim.invalid/" + id + "/" + strconv.Itoa(num)}, nil
}

func (s *SimStore) Complete(ctx context.Context, key, id string, parts []UploadPart) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.uploads[id]
	if !ok || u.aborted || u.key != key {
		return Missing
	}
	if _, exists := s.objects[key]; exists {
		return Conflict
	}
	var buf bytes.Buffer
	for i := range parts {
		b, ok := u.parts[i+1]
		if !ok || int64(len(b)) != parts[i].Size {
			return Invalid
		}
		buf.Write(b)
	}
	s.objects[key] = simObj{data: buf.Bytes(), etag: s.nextTag(), modTime: s.now}
	delete(s.uploads, id)
	return nil
}

func (s *SimStore) Abort(ctx context.Context, key, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Aborts++
	if u, ok := s.uploads[id]; ok {
		u.aborted = true
		delete(s.uploads, id)
	}
	return nil
}

func (s *SimStore) CopyPart(ctx context.Context, key, id string, num int, p Part) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	src, ok := s.objects[p.Key]
	if !ok || p.Off < 0 || p.Off+p.Size > int64(len(src.data)) {
		return "", Missing
	}
	u, ok := s.uploads[id]
	if !ok || u.aborted {
		return "", Missing
	}
	u.parts[num] = bytes.Clone(src.data[p.Off : p.Off+p.Size])
	return s.nextTag(), nil
}

func (s *SimStore) SaveHeadBytes(key string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	obj, ok := s.objects[key]
	if !ok {
		return nil, false
	}
	return bytes.Clone(obj.data), true
}

func (s *SimStore) DeleteKeyRaw(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.objects, key)
}

func (s *SimStore) ObjectCount(prefix string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k := range s.objects {
		if strings.HasPrefix(k, prefix) {
			n++
		}
	}
	return n
}

func (s *SimStore) ActiveMultiparts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.uploads)
}
