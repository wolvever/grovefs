package store

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/baidubce/bce-sdk-go/bce"
	"github.com/baidubce/bce-sdk-go/services/bos/api"
	"golang.org/x/sync/errgroup"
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

const composeWorkers = 4

func (s *S3) Compose(ctx context.Context, key string, r io.ReaderAt, parts []Part) error {
	q := &s3.CreateMultipartUploadInput{Bucket: &s.Bucket, Key: &key, ContentType: aws.String("application/zip")}
	s.applyMultipartSSE(q)
	a, e := s.Client.CreateMultipartUpload(ctx, q)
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
		_, _ = s.Client.AbortMultipartUpload(abort, &s3.AbortMultipartUploadInput{Bucket: &s.Bucket, Key: &key, UploadId: a.UploadId})
	}()
	completed := make([]types.CompletedPart, len(parts))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(composeWorkers)
	for i, p := range parts {
		g.Go(func() error {
			n := int32(i + 1)
			var tag *string
			if p.Key != "" {
				res, err := s.Client.UploadPartCopy(gctx, &s3.UploadPartCopyInput{
					Bucket:          &s.Bucket,
					Key:             &key,
					PartNumber:      &n,
					UploadId:        a.UploadId,
					CopySource:      aws.String(s.Bucket + "/" + p.Key),
					CopySourceRange: aws.String(p.span()),
				})
				if err != nil {
					return err
				}
				if res.CopyPartResult == nil || aws.ToString(res.CopyPartResult.ETag) == "" {
					return Invalid
				}
				tag = res.CopyPartResult.ETag
			} else {
				res, err := s.Client.UploadPart(gctx, &s3.UploadPartInput{
					Bucket:        &s.Bucket,
					Key:           &key,
					PartNumber:    &n,
					UploadId:      a.UploadId,
					Body:          io.NewSectionReader(r, p.Off, p.Size),
					ContentLength: &p.Size,
				})
				if err != nil {
					return err
				}
				if aws.ToString(res.ETag) == "" {
					return Invalid
				}
				tag = res.ETag
			}
			completed[i] = types.CompletedPart{ETag: tag, PartNumber: &n}
			return nil
		})
	}
	if e = g.Wait(); e != nil {
		return translate(e)
	}
	_, e = s.Client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          &s.Bucket,
		Key:             &key,
		UploadId:        a.UploadId,
		IfNoneMatch:     aws.String("*"),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: completed},
	})
	done = e == nil
	return translate(e)
}

func (b *BOS) Compose(ctx context.Context, key string, r io.ReaderAt, parts []Part) error {
	a, e := bosDo(ctx, func() (*api.InitiateMultipartUploadResult, error) {
		return b.Client.InitiateMultipartUpload(b.Bucket, key, "application/zip", nil)
	})
	if e != nil {
		return berror(e)
	}
	if a == nil || a.UploadId == "" {
		return Invalid
	}
	done := false
	defer func() {
		if done {
			return
		}
		abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, _ = bosDo(abortCtx, func() (struct{}, error) {
			return struct{}{}, b.Client.AbortMultipartUpload(b.Bucket, key, a.UploadId)
		})
	}()
	completed := make([]api.UploadInfoType, len(parts))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(composeWorkers)
	for i, p := range parts {
		g.Go(func() error {
			var tag string
			if p.Key != "" {
				res, err := b.Client.UploadPartCopyWithContext(gctx, b.Bucket, key, b.Bucket, p.Key, a.UploadId, i+1, &api.UploadPartCopyArgs{SourceRange: p.span()})
				if err != nil {
					return err
				}
				if res == nil || res.ETag == "" {
					return Invalid
				}
				tag = res.ETag
			} else {
				body, err := bce.NewBodyFromSizedReader(io.NewSectionReader(r, p.Off, p.Size), p.Size)
				if err != nil {
					return err
				}
				tag, err = b.Client.UploadPartWithContext(gctx, b.Bucket, key, a.UploadId, i+1, body, nil)
				if err != nil {
					return err
				}
				if tag == "" {
					return Invalid
				}
			}
			completed[i] = api.UploadInfoType{PartNumber: i + 1, ETag: tag}
			return nil
		})
	}
	if e = g.Wait(); e != nil {
		return berror(e)
	}
	q := &api.CompleteMultipartUploadArgs{IfNoneMatch: "*", Parts: completed}
	_, e = bosDo(ctx, func() (*api.CompleteMultipartUploadResult, error) {
		return b.Client.CompleteMultipartUploadFromStruct(b.Bucket, key, a.UploadId, q)
	})
	done = e == nil
	return berror(e)
}
