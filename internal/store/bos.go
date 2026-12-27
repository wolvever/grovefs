package store

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/baidubce/bce-sdk-go/bce"
	"github.com/baidubce/bce-sdk-go/services/bos"
	"github.com/baidubce/bce-sdk-go/services/bos/api"
	g "github.com/wolvever/packfs/sdk"
)

type BOS struct {
	Client *bos.Client
	Bucket string
}

func NewBOS(bucket, endpoint, key, secret string) (*BOS, error) {
	c, e := bos.NewClient(key, secret, endpoint)
	if e != nil {
		return nil, e
	}
	c.Config.SignOption.HeadersToSign = maps.Clone(c.Config.SignOption.HeadersToSign)
	c.Config.SignOption.HeadersToSign["if-none-match"] = struct{}{}
	return &BOS{c, bucket}, nil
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
		return nil, "", berror(e)
	}
	if n > 0 && v.ContentLength != n {
		v.Body.Close()
		return nil, "", io.ErrUnexpectedEOF
	}
	return v.Body, v.ETag, nil
}
func (b *BOS) Put(ctx context.Context, key string, r io.Reader, n int64, match string) error {
	q := &api.PutObjectArgs{IfMatch: match}
	if match == "" {
		q.IfNoneMatch = "*"
	}
	body, e := bce.NewBodyFromSizedReader(r, n)
	if e != nil {
		return e
	}
	_, e = b.Client.PutObjectWithContext(ctx, b.Bucket, key, body, q)
	return berror(e)
}
func (b *BOS) Sign(ctx context.Context, key string, part g.Part) (g.Target, error) {
	headers := map[string]string{"If-None-Match": "*", "Content-Length": strconv.FormatInt(part.Size, 10)}
	u := b.Client.GeneratePresignedUrl(b.Bucket, key, 3600, "PUT", headers, nil)
	if !strings.Contains(strings.ToLower(u), "if-none-match") {
		return g.Target{}, errors.New("BOS did not sign the create-only condition")
	}
	return g.Target{URL: "https://" + strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://"), Headers: headers}, nil
}
func (b *BOS) Delete(ctx context.Context, key string) error {
	return berror(b.Client.DeleteObject(b.Bucket, key))
}
func (b *BOS) Walk(ctx context.Context, p string, fn func(string, time.Time) error) error {
	q := &api.ListObjectsArgs{Prefix: p}
	for {
		r, e := b.Client.ListObjectsWithContext(ctx, b.Bucket, q)
		if e != nil {
			return e
		}
		for _, v := range r.Contents {
			t, e := time.Parse(time.RFC3339, v.LastModified)
			if e != nil {
				return e
			}
			if e = fn(v.Key, t); e != nil {
				return e
			}
		}
		if !r.IsTruncated {
			return nil
		}
		if r.NextMarker == "" || q.Marker == r.NextMarker {
			return errors.New("invalid BOS continuation")
		}
		q.Marker = r.NextMarker
	}
}
func (b *BOS) SignGet(ctx context.Context, key string) (g.Target, error) {
	u := b.Client.GeneratePresignedUrl(b.Bucket, key, 600, "GET", nil, nil)
	if u == "" {
		return g.Target{}, errors.New("cannot sign GET")
	}
	return g.Target{URL: "https://" + strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")}, nil
}
