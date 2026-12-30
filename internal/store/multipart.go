package store

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/baidubce/bce-sdk-go/bce"
	"github.com/baidubce/bce-sdk-go/services/bos/api"
)

// Multipart holds no node-local state. The shared ticket binds the upload ID
// and the immutable key to a contiguous set of file parts.
type Multipart interface {
	Start(context.Context, string) (string, error)
	SignPart(context.Context, string, string, int, int64) (SignedURL, error)
	Complete(context.Context, string, string, []UploadPart) error
	Abort(context.Context, string, string) error
}

// CheckedMultipart supports full-object IEEE CRC32. Implementations must
// read the stored checksum, never a user metadata value.
type CheckedMultipart interface {
	StartCRC32(context.Context, string) (string, error)
	// True means the provider confirmed both size and full CRC32 at completion.
	CompleteCRC32(context.Context, string, string, []UploadPart, int64, uint32) (bool, error)
	CheckCRC32(context.Context, string, int64, uint32) (bool, error)
}

func (s *S3) Start(ctx context.Context, key string) (string, error) { return s.start(ctx, key, false) }
func (s *S3) StartCRC32(ctx context.Context, key string) (string, error) {
	return s.start(ctx, key, true)
}
func (s *S3) start(ctx context.Context, key string, checked bool) (string, error) {
	q := &s3.CreateMultipartUploadInput{Bucket: &s.Bucket, Key: &key, ContentType: aws.String("application/octet-stream")}
	s.applyMultipartSSE(q)
	if checked {
		q.ChecksumAlgorithm = types.ChecksumAlgorithmCrc32
		q.ChecksumType = types.ChecksumTypeFullObject
	}
	r, err := s.Client.CreateMultipartUpload(ctx, q)
	if err != nil {
		return "", translate(err)
	}
	if aws.ToString(r.UploadId) == "" {
		return "", errors.New("missing S3 upload ID")
	}
	return *r.UploadId, nil
}

func (s *S3) SignPart(ctx context.Context, key, id string, number int, size int64) (SignedURL, error) {
	req := &s3.UploadPartInput{Bucket: &s.Bucket, Key: &key, UploadId: &id, PartNumber: aws.Int32(int32(number)), ContentLength: &size}
	p, err := s3.NewPresignClient(s.Client).PresignUploadPart(ctx, req, func(o *s3.PresignOptions) { o.Expires = time.Hour })
	if err != nil {
		return SignedURL{}, err
	}
	headers := map[string]string{}
	for k := range p.SignedHeader {
		if !strings.EqualFold(k, "Host") && !strings.EqualFold(k, "Content-Length") {
			headers[k] = p.SignedHeader.Get(k)
		}
	}
	return SignedURL{URL: p.URL, Headers: headers}, nil
}

// Part selects bytes from an immutable object for a multipart upload.
type Part struct {
	Key       string
	Off, Size int64
}

func (p Part) span() string { return fmt.Sprintf("bytes=%d-%d", p.Off, p.Off+p.Size-1) }

type PartCopier interface {
	CopyPart(context.Context, string, string, int, Part) (string, error)
}

func (s *S3) CopyPart(ctx context.Context, key, id string, num int, p Part) (string, error) {
	res, e := s.Client.UploadPartCopy(ctx, &s3.UploadPartCopyInput{Bucket: &s.Bucket, Key: &key, UploadId: &id, PartNumber: aws.Int32(int32(num)), CopySource: aws.String(s.Bucket + "/" + p.Key), CopySourceRange: aws.String(p.span())})
	if e != nil {
		return "", translate(e)
	}
	if res.CopyPartResult == nil || aws.ToString(res.CopyPartResult.ETag) == "" {
		return "", Invalid
	}
	return aws.ToString(res.CopyPartResult.ETag), nil
}
func (b *BOS) CopyPart(ctx context.Context, key, id string, num int, p Part) (string, error) {
	res, e := b.Client.UploadPartCopyWithContext(ctx, b.Bucket, key, b.Bucket, p.Key, id, num, &api.UploadPartCopyArgs{SourceRange: p.span()})
	if e != nil {
		return "", berror(e)
	}
	if res.ETag == "" {
		return "", Invalid
	}
	return res.ETag, nil
}
func hasReceipts(parts []UploadPart) bool {
	for _, p := range parts {
		if p.ETag == "" {
			return false
		}
	}
	return len(parts) > 0
}

// Older clients omit receipts. Check the provider inventory in that case.
func (s *S3) Complete(ctx context.Context, key, id string, parts []UploadPart) error {
	_, err := s.complete(ctx, key, id, parts, 0, nil)
	return err
}
func (s *S3) CompleteCRC32(ctx context.Context, key, id string, parts []UploadPart, totalSize int64, sum uint32) (bool, error) {
	return s.complete(ctx, key, id, parts, totalSize, &sum)
}
func (s *S3) complete(ctx context.Context, key, id string, parts []UploadPart, totalSize int64, sum *uint32) (bool, error) {
	var done []types.CompletedPart
	if hasReceipts(parts) {
		for i, p := range parts {
			done = append(done, types.CompletedPart{ETag: aws.String(p.ETag), PartNumber: aws.Int32(int32(i + 1))})
		}
	} else {
		pages := s3.NewListPartsPaginator(s.Client, &s3.ListPartsInput{Bucket: &s.Bucket, Key: &key, UploadId: &id})
		for pages.HasMorePages() {
			page, err := pages.NextPage(ctx)
			if err != nil {
				return false, translate(err)
			}
			if len(page.Parts) == 0 {
				return false, Invalid
			}
			for _, p := range page.Parts {
				i := len(done)
				if i >= len(parts) || aws.ToInt32(p.PartNumber) != int32(i+1) || aws.ToInt64(p.Size) != parts[i].Size ||
					!matchesListedETag(parts[i].ETag, aws.ToString(p.ETag)) {
					return false, Invalid
				}
				done = append(done, types.CompletedPart{ETag: p.ETag, PartNumber: p.PartNumber})
			}
		}
	}
	if len(done) != len(parts) {
		return false, Invalid
	}
	q := &s3.CompleteMultipartUploadInput{Bucket: &s.Bucket, Key: &key, UploadId: &id, IfNoneMatch: aws.String("*"), MultipartUpload: &types.CompletedMultipartUpload{Parts: done}}
	if sum != nil {
		q.ChecksumType = types.ChecksumTypeFullObject
		q.ChecksumCRC32 = aws.String(awsCRC(*sum))
		q.MpuObjectSize = &totalSize
	}
	result, err := s.Client.CompleteMultipartUpload(ctx, q)
	var service smithy.APIError
	if errors.As(err, &service) && (service.ErrorCode() == "BadDigest" || service.ErrorCode() == "InvalidPart" || service.ErrorCode() == "InvalidRequest") {
		return false, Invalid
	}
	if err != nil || sum == nil {
		return false, translate(err)
	}
	// AWS rejects a mismatched MpuObjectSize. A custom endpoint can ignore
	// that header, so verify its stored size with HEAD.
	if s.Client.Options().BaseEndpoint != nil || result.ChecksumType != types.ChecksumTypeFullObject || aws.ToString(result.ChecksumCRC32) == "" {
		return false, nil
	}
	if *result.ChecksumCRC32 != *q.ChecksumCRC32 {
		return false, Invalid
	}
	return true, nil
}
func awsCRC(value uint32) string {
	return base64.StdEncoding.EncodeToString(binary.BigEndian.AppendUint32(nil, value))
}
func (s *S3) CheckCRC32(ctx context.Context, key string, size int64, sum uint32) (bool, error) {
	h, e := s.Client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.Bucket, Key: &key, ChecksumMode: types.ChecksumModeEnabled})
	if e != nil {
		return false, translate(e)
	}
	if h.ContentLength == nil || *h.ContentLength != size {
		return false, Invalid
	}
	if h.ChecksumType != types.ChecksumTypeFullObject || aws.ToString(h.ChecksumCRC32) == "" {
		return false, nil
	}
	if *h.ChecksumCRC32 != awsCRC(sum) {
		return false, Invalid
	}
	return true, nil
}
func (s *S3) Abort(ctx context.Context, key, id string) error {
	_, err := s.Client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: &s.Bucket, Key: &key, UploadId: &id})
	return translate(err)
}

func (b *BOS) StartCRC32(ctx context.Context, key string) (string, error) { return b.Start(ctx, key) }
func (b *BOS) CheckCRC32(ctx context.Context, key string, size int64, sum uint32) (bool, error) {
	h, e := b.Client.GetObjectMetaWithContext(ctx, b.Bucket, key)
	if e != nil {
		return false, berror(e)
	}
	if h.ContentLength != size {
		return false, Invalid
	}
	if h.ContentCrc32 == "" {
		return false, nil
	}
	if h.ContentCrc32 != strconv.FormatUint(uint64(sum), 10) {
		return false, Invalid
	}
	return true, nil
}
func (b *BOS) Start(ctx context.Context, key string) (string, error) {
	a, e := bosDo(ctx, func() (*api.InitiateMultipartUploadResult, error) {
		return b.Client.InitiateMultipartUpload(b.Bucket, key, "application/octet-stream", nil)
	})
	if e != nil {
		return "", berror(e)
	}
	if a == nil || a.UploadId == "" {
		return "", errors.New("missing BOS upload ID")
	}
	return a.UploadId, nil
}
func (b *BOS) SignPart(ctx context.Context, key, id string, number int, size int64) (SignedURL, error) {
	if e := ctx.Err(); e != nil {
		return SignedURL{}, e
	}
	headers := map[string]string{"Content-Length": strconv.FormatInt(size, 10)}
	params := map[string]string{"uploadId": id, "partNumber": strconv.Itoa(number)}
	url := b.Client.GeneratePresignedUrl(b.Bucket, key, 3600, "PUT", headers, params)
	if url == "" {
		return SignedURL{}, errors.New("cannot sign BOS upload part")
	}
	return SignedURL{URL: b.presignedURL(url), Headers: headers}, nil
}
func (b *BOS) Complete(ctx context.Context, key, id string, parts []UploadPart) error {
	return b.complete(ctx, key, id, parts, nil)
}
func (b *BOS) CompleteCRC32(ctx context.Context, key, id string, parts []UploadPart, _ int64, sum uint32) (bool, error) {
	// Completion does not confirm the object length. Check it with HEAD.
	return false, b.complete(ctx, key, id, parts, &sum)
}
func (b *BOS) complete(ctx context.Context, key, id string, parts []UploadPart, sum *uint32) error {
	q := &api.CompleteMultipartUploadArgs{IfNoneMatch: "*"}
	if hasReceipts(parts) {
		for i, p := range parts {
			q.Parts = append(q.Parts, api.UploadInfoType{PartNumber: i + 1, ETag: strings.Trim(p.ETag, "\"")})
		}
	} else {
		args := &api.ListPartsArgs{MaxParts: 1000}
		for {
			page, e := b.Client.ListPartsWithContext(ctx, b.Bucket, key, id, args)
			if e != nil {
				return berror(e)
			}
			if len(page.Parts) == 0 {
				return Invalid
			}
			for _, p := range page.Parts {
				i := len(q.Parts)
				if i >= len(parts) || p.PartNumber != i+1 || int64(p.Size) != parts[i].Size ||
					!matchesListedETag(parts[i].ETag, p.ETag) {
					return Invalid
				}
				q.Parts = append(q.Parts, api.UploadInfoType{PartNumber: p.PartNumber, ETag: p.ETag})
			}
			if !page.IsTruncated {
				break
			}
			args.PartNumberMarker = strconv.Itoa(page.NextPartNumberMarker)
		}
	}
	if len(q.Parts) != len(parts) {
		return Invalid
	}
	if sum != nil {
		q.ContentCrc32 = strconv.FormatUint(uint64(*sum), 10)
	}
	_, e := bosDo(ctx, func() (*api.CompleteMultipartUploadResult, error) {
		return b.Client.CompleteMultipartUploadFromStruct(b.Bucket, key, id, q)
	})
	var service *bce.BceServiceError
	if errors.As(e, &service) && (service.Code == "BadDigestCRC32" || service.Code == "InvalidPart") {
		return Invalid
	}
	return berror(e)
}
func (b *BOS) Abort(ctx context.Context, key, id string) error {
	_, e := bosDo(ctx, func() (struct{}, error) {
		return struct{}{}, b.Client.AbortMultipartUpload(b.Bucket, key, id)
	})
	return berror(e)
}

// ListParts can fill a missing receipt, but must preserve known receipts
// such as the server's ETag for a copied prefix.
func matchesListedETag(expected, listed string) bool {
	unquote := func(s string) string {
		if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
			return s[1 : len(s)-1]
		}
		return s
	}
	tag := unquote(listed)
	return tag != "" && (expected == "" || tag == unquote(expected))
}
