package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/baidubce/bce-sdk-go/bce"
	"github.com/baidubce/bce-sdk-go/services/bos"
	"github.com/baidubce/bce-sdk-go/services/bos/api"
	"github.com/baidubce/bce-sdk-go/util"
)

func bosDo[T any](ctx context.Context, fn func() (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if ctx.Done() == nil {
		return fn()
	}
	type res struct {
		val T
		err error
	}
	ch := make(chan res, 1)
	go func() {
		v, e := fn()
		ch <- res{v, e}
	}()
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case r := <-ch:
		return r.val, r.err
	}
}

type BOS struct {
	Client *bos.Client
	Bucket string
	scheme string
}

func NewBOS(bucket, endpoint, key, secret string) (*BOS, error) {
	c, e := bos.NewClient(key, secret, endpoint)
	if e != nil {
		return nil, e
	}
	c.Config.SignOption.HeadersToSign = maps.Clone(c.Config.SignOption.HeadersToSign)
	c.Config.SignOption.HeadersToSign["if-none-match"] = struct{}{}
	scheme := "https://"
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(endpoint)), "http://") {
		scheme = "http://"
	}
	return &BOS{Client: c, Bucket: bucket, scheme: scheme}, nil
}

func (b *BOS) presignedURL(u string) string {
	scheme := b.scheme
	if scheme == "" {
		scheme = "https://"
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	return scheme + rest
}

func bosSignedHeader(rawURL, header string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	var authVal string
	for pair := range strings.SplitSeq(u.RawQuery, "&") {
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(k, "authorization") {
			authVal, err = url.QueryUnescape(v)
			if err != nil {
				return false
			}
			break
		}
	}
	parts := strings.Split(authVal, "/")
	if len(parts) < 5 {
		return false
	}
	signed := strings.Split(strings.ToLower(parts[4]), ";")
	return slices.Contains(signed, strings.ToLower(header))
}

func berror(e error) error {
	var service *bce.BceServiceError
	if errors.As(e, &service) {
		switch service.StatusCode {
		case 404:
			return Missing
		case 409, 412:
			return Conflict
		}
	}
	return e
}

func (b *BOS) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if n == 0 {
		return io.NopCloser(bytes.NewReader(nil)), "", nil
	}
	var ranges []int64
	if n > 0 {
		ranges = []int64{off, off + n - 1}
	} else if off > 0 {
		ranges = []int64{off}
	}
	v, e := b.Client.GetObjectWithContext(ctx, b.Bucket, key, nil, ranges...)
	if e != nil {
		var service *bce.BceServiceError
		if len(ranges) > 0 && errors.As(e, &service) && service.StatusCode == 416 {
			return nil, "", io.ErrUnexpectedEOF
		}
		return nil, "", berror(e)
	}
	return objectBody(v.Body, v.ETag, v.StatusCode, v.ContentRange, v.ContentLength, off, n)
}

func (b *BOS) Put(ctx context.Context, key string, r io.Reader, n int64, match string) error {
	_, err := b.PutTagged(ctx, key, r, n, match)
	return err
}

func (b *BOS) PutTagged(ctx context.Context, key string, r io.Reader, n int64, match string) (string, error) {
	q := &api.PutObjectArgs{IfMatch: match}
	if match == "" {
		q.IfNoneMatch = "*"
	}
	// The default SDK buffers the entire input twice for MD5 and retries.
	// Use its rewindable request path for the bounded snapshot reader.
	if src, ok := r.(snapshotBody); ok {
		digest, err := util.CalculateContentMD5(io.NewSectionReader(src, 0, n), n)
		if err != nil {
			return "", err
		}
		body, err := bce.NewBodyFromReaderV2(src, n)
		if err != nil {
			return "", err
		}
		body.SetContentMD5(digest)
		tag, err := b.Client.PutObjectWithContext(ctx, b.Bucket, key, body, q, api.ApiVersion(api.API_VERSION_V2))
		return tag, berror(err)
	}
	body, e := bce.NewBodyFromSizedReader(r, n)
	if e != nil {
		return "", e
	}
	tag, e := b.Client.PutObjectWithContext(ctx, b.Bucket, key, body, q)
	return tag, berror(e)
}

func (b *BOS) Sign(ctx context.Context, key string, size int64) (SignedURL, error) {
	if err := ctx.Err(); err != nil {
		return SignedURL{}, err
	}
	headers := map[string]string{"If-None-Match": "*", "Content-Length": strconv.FormatInt(size, 10)}
	u := b.Client.GeneratePresignedUrl(b.Bucket, key, 3600, "PUT", headers, nil)
	if !bosSignedHeader(u, "if-none-match") {
		return SignedURL{}, errors.New("BOS did not sign the create-only condition")
	}
	return SignedURL{URL: b.presignedURL(u), Headers: headers}, nil
}

func (b *BOS) Delete(ctx context.Context, key string) error {
	_, err := bosDo(ctx, func() (struct{}, error) {
		return struct{}{}, b.Client.DeleteObject(b.Bucket, key)
	})
	if err = berror(err); errors.Is(err, Missing) {
		return nil
	}
	return err
}

func (b *BOS) DeleteBatch(ctx context.Context, keys []string) (int, error) {
	const batchSize = 1000
	deleted := 0
	for len(keys) > 0 {
		n := min(len(keys), batchSize)
		chunk := keys[:n]
		keys = keys[n:]
		res, err := bosDo(ctx, func() (*api.DeleteMultipleObjectsResult, error) {
			return b.Client.DeleteMultipleObjectsFromKeyList(b.Bucket, chunk)
		})
		if err != nil {
			return deleted, berror(err)
		}
		if res != nil && len(res.Errors) > 0 {
			first := res.Errors[0]
			deleted += n - len(res.Errors)
			return deleted, fmt.Errorf("BOS batch delete failed for %s: %s", first.Key, first.Message)
		}
		deleted += n
	}
	return deleted, nil
}

func (b *BOS) Walk(ctx context.Context, p string, fn func(string, time.Time) error) error {
	return b.WalkSizes(ctx, p, func(k string, t time.Time, _ int64) error { return fn(k, t) })
}

func (b *BOS) WalkSizes(ctx context.Context, p string, fn func(string, time.Time, int64) error) error {
	q := &api.ListObjectsArgs{Prefix: p}
	var cursor continuation
	for {
		r, e := b.Client.ListObjectsWithContext(ctx, b.Bucket, q)
		if e != nil {
			return e
		}
		if len(r.CommonPrefixes) != 0 || r.Prefix != "" && r.Prefix != p {
			return errors.New("inconsistent BOS listing")
		}
		for _, v := range r.Contents {
			if v.Key == "" || !strings.HasPrefix(v.Key, p) {
				return errors.New("unexpected BOS object key")
			}
			t, e := time.Parse(time.RFC3339, v.LastModified)
			if e != nil {
				return e
			}
			if e = fn(v.Key, t, int64(v.Size)); e != nil {
				return e
			}
		}
		if !r.IsTruncated {
			return nil
		}
		if !cursor.advance(r.NextMarker) {
			return errors.New("invalid BOS continuation")
		}
		q.Marker = r.NextMarker
	}
}

func (b *BOS) SignGet(ctx context.Context, key string) (SignedURL, error) {
	if err := ctx.Err(); err != nil {
		return SignedURL{}, err
	}
	u := b.Client.GeneratePresignedUrl(b.Bucket, key, 600, "GET", nil, nil)
	if u == "" {
		return SignedURL{}, errors.New("cannot sign GET")
	}
	return SignedURL{URL: b.presignedURL(u)}, nil
}
