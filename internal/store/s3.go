package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

type S3Options struct {
	Bucket       string
	Region       string
	Endpoint     string
	AccessKey    string
	SecretKey    string
	SessionToken string
	SSE          string
	KMSKeyID     string
	Checksum     string
}

type S3 struct {
	Client   *s3.Client
	Bucket   string
	sse      types.ServerSideEncryption
	kmsKeyID string
	checksum types.ChecksumAlgorithm
}

func NewS3(bucket, region, endpoint, key, secret string) *S3 {
	o := s3.Options{
		Region:                     region,
		Credentials:                credentials.NewStaticCredentialsProvider(key, secret, ""),
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	}
	if endpoint != "" {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = true
	}
	return &S3{Client: s3.New(o), Bucket: bucket}
}

func NewS3WithOptions(ctx context.Context, opt S3Options) (*S3, error) {
	if opt.Bucket == "" {
		return nil, errors.New("S3 bucket is required")
	}
	var sse types.ServerSideEncryption
	switch strings.ToLower(strings.TrimSpace(opt.SSE)) {
	case "":
	case "aes256":
		sse = types.ServerSideEncryptionAes256
	case "aws:kms":
		sse = types.ServerSideEncryptionAwsKms
	case "aws:kms:dsse":
		sse = types.ServerSideEncryptionAwsKmsDsse
	default:
		return nil, fmt.Errorf("unsupported S3 SSE mode %q", opt.SSE)
	}
	var checksum types.ChecksumAlgorithm
	switch strings.ToLower(strings.TrimSpace(opt.Checksum)) {
	case "":
	case "crc32c":
		checksum = types.ChecksumAlgorithmCrc32c
	case "sha256":
		checksum = types.ChecksumAlgorithmSha256
	default:
		return nil, fmt.Errorf("unsupported S3 checksum %q", opt.Checksum)
	}
	reqCalc := aws.RequestChecksumCalculationWhenRequired
	respVal := aws.ResponseChecksumValidationWhenRequired
	if checksum != "" {
		reqCalc = aws.RequestChecksumCalculationWhenSupported
		respVal = aws.ResponseChecksumValidationWhenSupported
	}
	var loadOpts []func(*config.LoadOptions) error
	if opt.Region != "" {
		loadOpts = append(loadOpts, config.WithRegion(opt.Region))
	}
	if opt.AccessKey != "" || opt.SecretKey != "" {
		if opt.AccessKey == "" || opt.SecretKey == "" {
			return nil, errors.New("both S3 access key and secret key are required when using static credentials")
		}
		loadOpts = append(loadOpts, config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(opt.AccessKey, opt.SecretKey, opt.SessionToken)))
	}
	loadOpts = append(loadOpts,
		config.WithRequestChecksumCalculation(reqCalc),
		config.WithResponseChecksumValidation(respVal),
	)
	cfg, err := config.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, err
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		if opt.Endpoint != "" {
			o.BaseEndpoint = aws.String(opt.Endpoint)
			o.UsePathStyle = true
		}
		o.RequestChecksumCalculation = reqCalc
		o.ResponseChecksumValidation = respVal
	})
	return &S3{
		Client:   client,
		Bucket:   opt.Bucket,
		sse:      sse,
		kmsKeyID: opt.KMSKeyID,
		checksum: checksum,
	}, nil
}

func (s *S3) applyPutSSE(q *s3.PutObjectInput) {
	if s.sse != "" {
		q.ServerSideEncryption = s.sse
		if s.kmsKeyID != "" {
			q.SSEKMSKeyId = &s.kmsKeyID
		}
	}
}

func (s *S3) applyMultipartSSE(q *s3.CreateMultipartUploadInput) {
	if s.sse != "" {
		q.ServerSideEncryption = s.sse
		if s.kmsKeyID != "" {
			q.SSEKMSKeyId = &s.kmsKeyID
		}
	}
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

// A matching length alone cannot identify a member inside a pack.
// A request to EOF must reach the reported end of the object.
func validObjectRange(span string, length, off, n int64) bool {
	if n < 0 && off == 0 {
		return span == ""
	}
	unit, value, ok := strings.Cut(span, " ")
	if !ok || !strings.EqualFold(unit, "bytes") || length <= 0 || n > 0 && length != n {
		return false
	}
	interval, size, ok := strings.Cut(value, "/")
	if !ok {
		return false
	}
	first, last, ok := strings.Cut(interval, "-")
	start, e1 := strconv.ParseInt(first, 10, 64)
	end, e2 := strconv.ParseInt(last, 10, 64)
	total, e3 := strconv.ParseInt(size, 10, 64)
	return ok && e1 == nil && e2 == nil && e3 == nil &&
		start == off && end < total && end-start == length-1 && (n > 0 || end == total-1)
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
		var api smithy.APIError
		if q.Range != nil && errors.As(e, &api) && api.ErrorCode() == "InvalidRange" {
			return nil, "", io.ErrUnexpectedEOF
		}
		return nil, "", translate(e)
	}
	if !validObjectRange(aws.ToString(r.ContentRange), aws.ToInt64(r.ContentLength), off, n) {
		r.Body.Close()
		return nil, "", io.ErrUnexpectedEOF
	}
	return r.Body, aws.ToString(r.ETag), nil
}

func (s *S3) Put(ctx context.Context, key string, r io.Reader, n int64, match string) error {
	_, err := s.PutTagged(ctx, key, r, n, match)
	return err
}

func (s *S3) PutTagged(ctx context.Context, key string, r io.Reader, n int64, match string) (string, error) {
	q := &s3.PutObjectInput{Bucket: &s.Bucket, Key: &key, Body: r, ContentLength: &n}
	s.applyPutSSE(q)
	if s.checksum != "" {
		q.ChecksumAlgorithm = s.checksum
	}
	if match == "" {
		q.IfNoneMatch = aws.String("*")
	} else {
		q.IfMatch = &match
	}
	res, e := s.Client.PutObject(ctx, q)
	if e != nil {
		return "", translate(e)
	}
	return aws.ToString(res.ETag), nil
}

func (s *S3) Sign(ctx context.Context, key string, size int64) (SignedURL, error) {
	q := &s3.PutObjectInput{Bucket: &s.Bucket, Key: &key, ContentLength: &size, IfNoneMatch: aws.String("*")}
	s.applyPutSSE(q)
	r, e := s3.NewPresignClient(s.Client).PresignPutObject(ctx, q, func(o *s3.PresignOptions) { o.Expires = time.Hour })
	if e != nil {
		return SignedURL{}, e
	}
	h := map[string]string{}
	for k := range r.SignedHeader {
		if k != "Host" && k != "Content-Length" {
			h[k] = r.SignedHeader.Get(k)
		}
	}
	if h["If-None-Match"] != "*" {
		return SignedURL{}, errors.New("provider did not sign create-only PUT")
	}
	return SignedURL{URL: r.URL, Headers: h}, nil
}

func (s *S3) Delete(ctx context.Context, key string) error {
	_, e := s.Client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.Bucket, Key: &key})
	if e = translate(e); errors.Is(e, Missing) {
		return nil
	}
	return e
}

func (s *S3) DeleteBatch(ctx context.Context, keys []string) (int, error) {
	const batchSize = 1000
	deleted := 0
	for len(keys) > 0 {
		n := min(len(keys), batchSize)
		chunk := keys[:n]
		keys = keys[n:]
		objs := make([]types.ObjectIdentifier, n)
		for i, k := range chunk {
			key := k
			objs[i] = types.ObjectIdentifier{Key: &key}
		}
		res, err := s.Client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: &s.Bucket,
			Delete: &types.Delete{Objects: objs, Quiet: aws.Bool(true)},
		})
		if err != nil {
			return deleted, translate(err)
		}
		if len(res.Errors) > 0 {
			first := res.Errors[0]
			deleted += n - len(res.Errors)
			return deleted, fmt.Errorf("S3 batch delete failed for %s: %s", aws.ToString(first.Key), aws.ToString(first.Message))
		}
		deleted += n
	}
	return deleted, nil
}

func (s *S3) Walk(ctx context.Context, p string, fn func(string, time.Time) error) error {
	return s.WalkSizes(ctx, p, func(k string, t time.Time, _ int64) error { return fn(k, t) })
}

// Opaque continuation tokens need not sort by key. Remember one anchor
// for successively longer intervals to detect cycles in constant space.
type continuation struct {
	last, anchor string
	pages        int
}

func (c *continuation) advance(next string) bool {
	if next == "" || next == c.last || next == c.anchor {
		return false
	}
	c.last = next
	c.pages++
	if c.pages&(c.pages+1) == 0 { // pages 1, 3, 7, ...
		c.anchor = next
	}
	return true
}

func (s *S3) WalkSizes(ctx context.Context, p string, fn func(string, time.Time, int64) error) error {
	it := s3.NewListObjectsV2Paginator(s.Client, &s3.ListObjectsV2Input{Bucket: &s.Bucket, Prefix: &p})
	var cursor continuation
	for it.HasMorePages() {
		r, e := it.NextPage(ctx)
		if e != nil {
			return e
		}
		// This flat walk has no delimiter. An inconsistent empty page
		// must not authorize creation of a root with a missing head.
		if len(r.CommonPrefixes) != 0 || r.Prefix != nil && *r.Prefix != p ||
			r.KeyCount != nil && int(*r.KeyCount) != len(r.Contents) {
			return errors.New("inconsistent S3 listing")
		}
		next := aws.ToString(r.NextContinuationToken)
		if r.IsTruncated == nil || *r.IsTruncated != (next != "") || *r.IsTruncated && !cursor.advance(next) {
			return errors.New("invalid S3 continuation")
		}
		for _, v := range r.Contents {
			if v.Key == nil || *v.Key == "" || !strings.HasPrefix(*v.Key, p) {
				return errors.New("unexpected S3 object key")
			}
			size := int64(-1)
			if v.Size != nil {
				size = *v.Size
			}
			if e = fn(aws.ToString(v.Key), aws.ToTime(v.LastModified), size); e != nil {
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

func (s *S3) SignGet(ctx context.Context, key string) (SignedURL, error) {
	r, e := s3.NewPresignClient(s.Client).PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &s.Bucket, Key: &key}, func(o *s3.PresignOptions) { o.Expires = 10 * time.Minute })
	if e != nil {
		return SignedURL{}, e
	}
	return SignedURL{URL: r.URL}, nil
}
