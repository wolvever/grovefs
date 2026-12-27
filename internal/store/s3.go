package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	g "github.com/wolvever/packfs/sdk"
	"io"
	"time"
)

type S3 struct {
	Client *s3.Client
	Bucket string
}

func NewS3(bucket, region, endpoint, key, secret string) *S3 {
	o := s3.Options{Region: region, Credentials: credentials.NewStaticCredentialsProvider(key, secret, ""), RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired}
	if endpoint != "" {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = true
	}
	return &S3{s3.New(o), bucket}
}
func translate(err error) error {
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "NoSuchKey", "NotFound", "NoSuchUpload":
			return Missing
		case "PreconditionFailed", "ConditionalRequestConflict":
			return Conflict
		}
	}
	return err
}
func (s *S3) Get(ctx context.Context, key string, off, n int64) (io.ReadCloser, string, error) {
	if n == 0 {
		return io.NopCloser(bytes.NewReader(nil)), "", nil
	}
	q := &s3.GetObjectInput{Bucket: &s.Bucket, Key: &key}
	if n > 0 {
		q.Range = aws.String(fmt.Sprintf("bytes=%d-%d", off, off+n-1))
	} else if off > 0 {
		q.Range = aws.String(fmt.Sprintf("bytes=%d-", off))
	}
	r, e := s.Client.GetObject(ctx, q)
	if e != nil {
		return nil, "", translate(e)
	}
	if n > 0 && (r.ContentRange == nil || aws.ToInt64(r.ContentLength) != n) {
		r.Body.Close()
		return nil, "", io.ErrUnexpectedEOF
	}
	return r.Body, aws.ToString(r.ETag), nil
}
func (s *S3) Put(ctx context.Context, key string, r io.Reader, n int64, match string) error {
	q := &s3.PutObjectInput{Bucket: &s.Bucket, Key: &key, Body: r, ContentLength: &n}
	if match == "" {
		q.IfNoneMatch = aws.String("*")
	} else {
		q.IfMatch = &match
	}
	_, e := s.Client.PutObject(ctx, q)
	return translate(e)
}
func (s *S3) Sign(ctx context.Context, key string, part g.Part) (g.Target, error) {
	r, e := s3.NewPresignClient(s.Client).PresignPutObject(ctx, &s3.PutObjectInput{Bucket: &s.Bucket, Key: &key, ContentLength: &part.Size, IfNoneMatch: aws.String("*")}, func(o *s3.PresignOptions) { o.Expires = time.Hour })
	if e != nil {
		return g.Target{}, e
	}
	h := map[string]string{}
	for k := range r.SignedHeader {
		if k != "Host" && k != "Content-Length" {
			h[k] = r.SignedHeader.Get(k)
		}
	}
	if h["If-None-Match"] != "*" {
		return g.Target{}, errors.New("provider did not sign create-only PUT")
	}
	return g.Target{URL: r.URL, Headers: h}, nil
}
func (s *S3) Delete(ctx context.Context, key string) error {
	_, e := s.Client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.Bucket, Key: &key})
	return e
}
func (s *S3) Walk(ctx context.Context, p string, fn func(string, time.Time) error) error {
	it := s3.NewListObjectsV2Paginator(s.Client, &s3.ListObjectsV2Input{Bucket: &s.Bucket, Prefix: &p})
	for it.HasMorePages() {
		r, e := it.NextPage(ctx)
		if e != nil {
			return e
		}
		for _, v := range r.Contents {
			if e = fn(aws.ToString(v.Key), aws.ToTime(v.LastModified)); e != nil {
				return e
			}
		}
	}
	return nil
}

// Probe rejects endpoints that silently ignore the publication conditions.
func Probe(ctx context.Context, s Store, key string) error {
	if e := Save(ctx, s, key, []byte("first"), ""); e != nil {
		return e
	}
	defer s.Delete(context.WithoutCancel(ctx), key)
	_, tag, e := Read(ctx, s, key)
	if e != nil {
		return e
	}
	if tag == "" || !errors.Is(Save(ctx, s, key, []byte("second"), ""), Conflict) {
		return errors.New("create-only PUT unavailable")
	}
	if e = Save(ctx, s, key, []byte("third"), tag); e != nil {
		return e
	}
	if !errors.Is(Save(ctx, s, key, []byte("fourth"), tag), Conflict) {
		return errors.New("conditional update unavailable")
	}
	return nil
}
func (s *S3) SignGet(ctx context.Context, key string) (g.Target, error) {
	r, e := s3.NewPresignClient(s.Client).PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &s.Bucket, Key: &key}, func(o *s3.PresignOptions) { o.Expires = 10 * time.Minute })
	if e != nil {
		return g.Target{}, e
	}
	return g.Target{URL: r.URL}, nil
}
