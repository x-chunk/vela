package r2

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"go.xchunk.org/vela/internal/content"
)

// Resumable uploads map one to one onto S3 multipart uploads, so nothing is
// staged on the server's disk. The caller sends parts of one fixed size of at
// least 5 MiB, as R2 requires, and only the last one may be shorter.

// BeginParts starts a multipart upload and returns its ID.
func (s *Store) BeginParts(ctx context.Context, id string) (string, error) {
	key, err := s.key(id)
	if err != nil {
		return "", err
	}
	out, err := s.client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String(s.cfg.Bucket), Key: aws.String(key)})
	if err != nil {
		return "", safeError("start multipart upload", err)
	}
	return aws.ToString(out.UploadId), nil
}

// PutPart uploads one part; S3 replaces an earlier one with the same number.
func (s *Store) PutPart(ctx context.Context, id, upload string, number int, _ int64, data []byte) (string, error) {
	key, err := s.key(id)
	if err != nil {
		return "", err
	}
	out, err := s.client.UploadPart(ctx, &s3.UploadPartInput{
		Bucket: aws.String(s.cfg.Bucket), Key: aws.String(key), UploadId: aws.String(upload),
		PartNumber: aws.Int32(int32(number)), // #nosec G115 -- at most R2MaxUploadParts
		Body:       bytes.NewReader(data), ContentLength: aws.Int64(int64(len(data))),
	})
	if err != nil {
		return "", partsError("upload part", err)
	}
	return aws.ToString(out.ETag), nil
}

// CompleteParts assembles the object. Completion is not idempotent in S3: if
// an earlier attempt succeeded but its response was lost, the upload no
// longer exists, and the object itself is the evidence. The blob ID belongs
// to this upload alone, so its presence with the right size settles it.
func (s *Store) CompleteParts(ctx context.Context, id, upload string, parts []content.Part, size int64) error {
	key, err := s.key(id)
	if err != nil {
		return err
	}
	bucket := aws.String(s.cfg.Bucket)
	if len(parts) == 0 {
		// S3 has no multipart upload without parts.
		if err := s.AbortParts(ctx, id, upload); err != nil {
			return err
		}
		_, err = s.client.PutObject(ctx, &s3.PutObjectInput{Bucket: bucket, Key: aws.String(key), Body: bytes.NewReader(nil), IfNoneMatch: aws.String("*")})
	} else {
		done := make([]types.CompletedPart, len(parts))
		for i, p := range parts {
			done[i] = types.CompletedPart{PartNumber: aws.Int32(int32(p.Number)), ETag: aws.String(p.Token)} // #nosec G115 -- at most R2MaxUploadParts
		}
		_, err = s.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
			Bucket: bucket, Key: aws.String(key), UploadId: aws.String(upload), IfNoneMatch: aws.String("*"),
			MultipartUpload: &types.CompletedMultipartUpload{Parts: done},
		})
	}
	if err == nil {
		return nil
	}
	head, headErr := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: bucket, Key: aws.String(key)})
	if headErr == nil && aws.ToInt64(head.ContentLength) == size {
		return nil
	}
	return partsError("complete multipart upload", err)
}

// AbortParts aborts the multipart upload.
func (s *Store) AbortParts(ctx context.Context, id, upload string) error {
	key, err := s.key(id)
	if err != nil {
		return err
	}
	_, err = s.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: aws.String(s.cfg.Bucket), Key: aws.String(key), UploadId: aws.String(upload)})
	if err = partsError("abort multipart upload", err); errors.Is(err, content.ErrPartsLost) {
		return nil
	}
	return err
}

// CleanParts aborts abandoned multipart uploads, of ordinary and resumable
// uploads alike, with pagination under the managed prefix.
func (s *Store) CleanParts(ctx context.Context, cutoff time.Time, keep func(id string) bool) (int, error) {
	in := &s3.ListMultipartUploadsInput{Bucket: aws.String(s.cfg.Bucket), Prefix: aws.String(s.cfg.Prefix)}
	total := 0
	for {
		page, err := s.client.ListMultipartUploads(ctx, in)
		if err != nil {
			return total, safeError("list multipart uploads", err)
		}
		for _, upload := range page.Uploads {
			key := aws.ToString(upload.Key)
			id := key[strings.LastIndex(key, "/")+1:]
			canonical, keyErr := s.key(id)
			if keyErr != nil || canonical != key || upload.Initiated == nil || !upload.Initiated.Before(cutoff) || keep(id) {
				continue
			}
			_, err := s.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: in.Bucket, Key: upload.Key, UploadId: upload.UploadId})
			if err != nil {
				return total, safeError("abort multipart upload", err)
			}
			total++
		}
		if !aws.ToBool(page.IsTruncated) {
			return total, nil
		}
		in.KeyMarker = page.NextKeyMarker
		in.UploadIdMarker = page.NextUploadIdMarker
	}
}

// partsError recognizes the answers that mean the parts cannot be used any
// more: an upload aborted by a bucket lifecycle rule, by CleanParts, or never
// known to this bucket.
func partsError(operation string, err error) error {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NoSuchUpload", "InvalidPart", "InvalidPartOrder":
			return &backendError{operation: operation, cause: content.ErrPartsLost}
		}
	}
	return safeError(operation, err)
}

var _ content.PartStore = (*Store)(nil)
