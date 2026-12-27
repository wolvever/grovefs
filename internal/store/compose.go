package store

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/baidubce/bce-sdk-go/services/bos/api"
)

// Part describes a range in an immutable object or in the local literal stream.
type Part struct {
	Key       string
	Off, Size int64
}
type Composer interface {
	Minimum() int64
	Compose(context.Context, string, io.ReaderAt, []Part) error
}

func (s *S3) Minimum() int64  { return 5 << 20 }
func (b *BOS) Minimum() int64 { return 128 << 10 }
func (p Part) span() string   { return fmt.Sprintf("bytes=%d-%d", p.Off, p.Off+p.Size-1) }
func (s *S3) Compose(ctx context.Context, key string, r io.ReaderAt, parts []Part) error {
	a, e := s.Client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: &s.Bucket, Key: &key, ContentType: aws.String("application/zip")})
	if e != nil {
		return e
	}
	done := false
	defer func() {
		if done {
			return
		}
		abort, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		s.Client.AbortMultipartUpload(abort, &s3.AbortMultipartUploadInput{Bucket: &s.Bucket, Key: &key, UploadId: a.UploadId})
	}()
	var completed []types.CompletedPart
	for i, p := range parts {
		n := int32(i + 1)
		var tag *string
		if p.Key != "" {
			res, e := s.Client.UploadPartCopy(ctx, &s3.UploadPartCopyInput{Bucket: &s.Bucket, Key: &key, PartNumber: &n, UploadId: a.UploadId, CopySource: aws.String(s.Bucket + "/" + p.Key), CopySourceRange: aws.String(p.span())})
			if e != nil {
				return e
			}
			tag = res.CopyPartResult.ETag
		} else {
			res, e := s.Client.UploadPart(ctx, &s3.UploadPartInput{Bucket: &s.Bucket, Key: &key, PartNumber: &n, UploadId: a.UploadId, Body: io.NewSectionReader(r, p.Off, p.Size), ContentLength: &p.Size})
			if e != nil {
				return e
			}
			tag = res.ETag
		}
		completed = append(completed, types.CompletedPart{ETag: tag, PartNumber: &n})
	}
	_, e = s.Client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: &s.Bucket, Key: &key, UploadId: a.UploadId, IfNoneMatch: aws.String("*"), MultipartUpload: &types.CompletedMultipartUpload{Parts: completed}})
	done = e == nil
	return translate(e)
}
func (b *BOS) Compose(ctx context.Context, key string, r io.ReaderAt, parts []Part) error {
	a, e := b.Client.InitiateMultipartUpload(b.Bucket, key, "application/zip", nil)
	if e != nil {
		return e
	}
	done := false
	defer func() {
		if !done {
			b.Client.AbortMultipartUpload(b.Bucket, key, a.UploadId)
		}
	}()
	q := &api.CompleteMultipartUploadArgs{IfNoneMatch: "*"}
	for i, p := range parts {
		var tag string
		if p.Key != "" {
			res, e := b.Client.UploadPartCopyWithContext(ctx, b.Bucket, key, b.Bucket, p.Key, a.UploadId, i+1, &api.UploadPartCopyArgs{SourceRange: p.span()})
			if e != nil {
				return e
			}
			tag = res.ETag
		} else {
			buf := make([]byte, p.Size)
			if _, e = r.ReadAt(buf, p.Off); e != nil {
				return e
			}
			tag, e = b.Client.UploadPartFromBytesWithContext(ctx, b.Bucket, key, a.UploadId, i+1, buf, nil)
			if e != nil {
				return e
			}
		}
		q.Parts = append(q.Parts, api.UploadInfoType{PartNumber: i + 1, ETag: tag})
	}
	_, e = b.Client.CompleteMultipartUploadFromStruct(b.Bucket, key, a.UploadId, q)
	done = e == nil
	return berror(e)
}
