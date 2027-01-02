// Package objectstore has the adapters for object storage: S3 and services that are
// compatible with it, and one in memory for tests.
package objectstore

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/Work-Fort/Combine/internal/domain"
)

// DefaultPartSize is the PartSize of an S3Config that has none.
const DefaultPartSize = 8 << 20

// S3Config says where a bucket is and how to sign in.
type S3Config struct {
	// Endpoint is the URL of the service, or empty for AWS.
	Endpoint string
	// Region is "auto" if it is empty.
	Region                                     string
	Bucket                                     string
	AccessKeyID, SecretAccessKey, SessionToken string
	// PathStyle puts the bucket in the path instead of the host name.
	PathStyle bool
	// PartSize is how much of an upload is in memory at a time. Longer uploads are
	// sent in parts of this size, of which S3 allows 10000. Services want at least
	// 5 MiB.
	PartSize int
	// HTTPClient is the default of the SDK if it is nil.
	HTTPClient *http.Client
}

// S3 is a bucket of S3 or a compatible service.
type S3 struct {
	client   *s3.Client
	presign  *s3.PresignClient
	bucket   string
	partSize int
}

var _ domain.ObjectStore = (*S3)(nil)

// NewS3 doesn't connect yet.
func NewS3(cfg S3Config) (*S3, error) {
	if cfg.Bucket == "" {
		return nil, errors.New("object store: no bucket")
	}
	if cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" {
		return nil, errors.New("object store: no credentials")
	}
	if cfg.PartSize <= 0 {
		cfg.PartSize = DefaultPartSize
	}
	opts := s3.Options{
		Region:       cfg.Region,
		UsePathStyle: cfg.PathStyle,
		Credentials:  credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, cfg.SessionToken),
		// Compatible services don't all know the checksums that the SDK adds otherwise.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	}
	if opts.Region == "" {
		opts.Region = "auto"
	}
	if cfg.Endpoint != "" {
		opts.BaseEndpoint = aws.String(cfg.Endpoint)
	}
	if cfg.HTTPClient != nil {
		opts.HTTPClient = cfg.HTTPClient
	}
	client := s3.New(opts)
	return &S3{client: client, presign: s3.NewPresignClient(client), bucket: cfg.Bucket, partSize: cfg.PartSize}, nil
}

// s3Error translates the errors of the SDK.
func s3Error(what, key string, err error) error {
	if err == nil {
		return nil
	}
	kind := domain.ErrObjectStoreUnavailable
	var api smithy.APIError
	if errors.As(err, &api) {
		var status interface{ HTTPStatusCode() int }
		code := 0
		if errors.As(err, &status) {
			code = status.HTTPStatusCode()
		}
		switch {
		case api.ErrorCode() == "NoSuchKey", api.ErrorCode() == "NotFound":
			kind = domain.ErrObjectNotFound
		case code == http.StatusPreconditionFailed:
			kind = domain.ErrObjectPrecondition
		case code == http.StatusRequestedRangeNotSatisfiable:
			kind = domain.ErrObjectRange
		case code >= 500, code == http.StatusTooManyRequests, code == http.StatusRequestTimeout, code == http.StatusConflict:
		default:
			return fmt.Errorf("%s %s: %w", what, key, err)
		}
	} else if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s %s: %w", what, key, err)
	}
	return fmt.Errorf("%s %s: %w: %w", what, key, kind, err)
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func createOnly(only bool) *string {
	if only {
		return aws.String("*")
	}
	return nil
}

// PutObject implements domain.ObjectStore. It keeps one part in memory, so that the SDK
// can send it again after an error.
func (s *S3) PutObject(ctx context.Context, key string, body io.Reader, size int64, opts domain.PutObjectOptions) (domain.ObjectInfo, error) {
	first := int64(s.partSize)
	if size >= 0 && size < first {
		first = size + 1 // notice a body that is longer
	}
	part := make([]byte, first)
	n, err := io.ReadFull(body, part)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return domain.ObjectInfo{}, err
	}
	if err == nil && (size < 0 || size >= int64(n)) {
		return s.putParts(ctx, key, body, part, size, opts)
	}
	if size >= 0 && int64(n) != size {
		return domain.ObjectInfo{}, domain.ErrObjectSize
	}
	out, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &s.bucket, Key: &key, Body: bytes.NewReader(part[:n]), ContentLength: aws.Int64(int64(n)),
		ContentType: optional(opts.ContentType), IfNoneMatch: createOnly(opts.CreateOnly),
	})
	if err != nil {
		return domain.ObjectInfo{}, s3Error("put", key, err)
	}
	return domain.ObjectInfo{Key: key, Size: int64(n), ETag: aws.ToString(out.ETag)}, nil
}

// putParts uploads a full first part and the rest of body.
func (s *S3) putParts(ctx context.Context, key string, body io.Reader, part []byte, size int64, opts domain.PutObjectOptions) (_ domain.ObjectInfo, err error) {
	up, err := s.client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: &s.bucket, Key: &key, ContentType: optional(opts.ContentType)})
	if err != nil {
		return domain.ObjectInfo{}, s3Error("put", key, err)
	}
	defer func() {
		if err == nil {
			return
		}
		// The caller may have given up, but the parts cost storage until they're gone.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, _ = s.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: &s.bucket, Key: &key, UploadId: up.UploadId})
	}()
	var parts []types.CompletedPart
	var total int64
	for n := len(part); n > 0; {
		number := aws.Int32(int32(len(parts) + 1)) //nolint:gosec // the service allows 10000
		out, err := s.client.UploadPart(ctx, &s3.UploadPartInput{
			Bucket: &s.bucket, Key: &key, UploadId: up.UploadId, PartNumber: number,
			Body: bytes.NewReader(part[:n]), ContentLength: aws.Int64(int64(n)),
		})
		if err != nil {
			return domain.ObjectInfo{}, s3Error("put", key, err)
		}
		parts = append(parts, types.CompletedPart{ETag: out.ETag, PartNumber: number})
		total += int64(n)
		if size >= 0 && total > size {
			return domain.ObjectInfo{}, domain.ErrObjectSize
		}
		if n, err = io.ReadFull(body, part); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return domain.ObjectInfo{}, err
		}
	}
	if size >= 0 && total != size {
		return domain.ObjectInfo{}, domain.ErrObjectSize
	}
	out, err := s.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: &s.bucket, Key: &key, UploadId: up.UploadId, IfNoneMatch: createOnly(opts.CreateOnly),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts},
	})
	if err != nil {
		return domain.ObjectInfo{}, s3Error("put", key, err)
	}
	return domain.ObjectInfo{Key: key, Size: total, ETag: aws.ToString(out.ETag)}, nil
}

// GetObject implements domain.ObjectStore.
func (s *S3) GetObject(ctx context.Context, key string) (*domain.StoredObject, error) {
	return s.get(ctx, key, nil)
}

// GetObjectRange implements domain.ObjectStore.
func (s *S3) GetObjectRange(ctx context.Context, key string, offset, length int64) (*domain.StoredObject, error) {
	if offset < 0 || length <= 0 {
		return nil, domain.ErrObjectRange
	}
	return s.get(ctx, key, aws.String(fmt.Sprintf("bytes=%d-%d", offset, offset+length-1)))
}

func (s *S3) get(ctx context.Context, key string, byteRange *string) (*domain.StoredObject, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key, Range: byteRange})
	if err != nil {
		return nil, s3Error("get", key, err)
	}
	info := domain.ObjectInfo{Key: key, Size: aws.ToInt64(out.ContentLength), ETag: aws.ToString(out.ETag), ModifiedAt: aws.ToTime(out.LastModified)}
	if byteRange != nil {
		// A service that ignores the range would pass off the start as another part.
		_, total, ok := strings.Cut(aws.ToString(out.ContentRange), "/")
		if _, err := fmt.Sscan(total, &info.Size); !ok || err != nil {
			out.Body.Close()
			return nil, fmt.Errorf("get %s: no range in the answer", key)
		}
	}
	return &domain.StoredObject{ObjectInfo: info, Body: out.Body}, nil
}

// HeadObject implements domain.ObjectStore.
func (s *S3) HeadObject(ctx context.Context, key string) (domain.ObjectInfo, error) {
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		return domain.ObjectInfo{}, s3Error("head", key, err)
	}
	return domain.ObjectInfo{Key: key, Size: aws.ToInt64(out.ContentLength), ETag: aws.ToString(out.ETag), ModifiedAt: aws.ToTime(out.LastModified)}, nil
}

// CopyObject implements domain.ObjectStore. Services refuse objects over 5 GiB here.
// The size of the result is not set.
func (s *S3) CopyObject(ctx context.Context, from, to string, opts domain.CopyObjectOptions) (domain.ObjectInfo, error) {
	source := (&url.URL{Path: s.bucket + "/" + from}).EscapedPath()
	out, err := s.client.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket: &s.bucket, Key: &to, CopySource: aws.String(strings.ReplaceAll(source, "+", "%2B")), CopySourceIfMatch: optional(opts.SourceIfMatch),
	})
	if err != nil {
		return domain.ObjectInfo{}, s3Error("copy", from, err)
	}
	info := domain.ObjectInfo{Key: to}
	if out.CopyObjectResult != nil {
		info.ETag, info.ModifiedAt = aws.ToString(out.CopyObjectResult.ETag), aws.ToTime(out.CopyObjectResult.LastModified)
	}
	return info, nil
}

// DeleteObject implements domain.ObjectStore.
func (s *S3) DeleteObject(ctx context.Context, key string) error {
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.bucket, Key: &key})
	if err = s3Error("delete", key, err); errors.Is(err, domain.ErrObjectNotFound) {
		return nil
	}
	return err
}

// ListPrefix implements domain.ObjectStore.
func (s *S3) ListPrefix(ctx context.Context, prefix string, fn func(domain.ObjectInfo) error) error {
	pages := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: &prefix})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return s3Error("list", prefix, err)
		}
		for _, o := range page.Contents {
			if err := fn(domain.ObjectInfo{Key: aws.ToString(o.Key), Size: aws.ToInt64(o.Size), ETag: aws.ToString(o.ETag), ModifiedAt: aws.ToTime(o.LastModified)}); err != nil {
				return err
			}
		}
	}
	return nil
}

// PresignPut implements domain.ObjectStore.
func (s *S3) PresignPut(ctx context.Context, key string, opts domain.PresignPutOptions) (*domain.PresignedRequest, error) {
	in := &s3.PutObjectInput{
		Bucket: &s.bucket, Key: &key, ContentLength: &opts.Size, ContentType: optional(opts.ContentType), IfNoneMatch: createOnly(opts.CreateOnly),
	}
	if opts.SHA256 != "" {
		sum, err := hex.DecodeString(opts.SHA256)
		if err != nil || len(sum) != 32 {
			return nil, errors.New("object store: invalid SHA-256")
		}
		in.ChecksumSHA256 = aws.String(base64.StdEncoding.EncodeToString(sum))
	}
	expires := time.Now().Add(opts.Expires)
	req, err := s.presign.PresignPutObject(ctx, in, s3.WithPresignExpires(opts.Expires))
	if err != nil {
		return nil, fmt.Errorf("presign put: %w", err)
	}
	return presigned(req.Method, req.URL, req.SignedHeader, expires), nil
}

// PresignGet implements domain.ObjectStore.
func (s *S3) PresignGet(ctx context.Context, key string, opts domain.PresignGetOptions) (*domain.PresignedRequest, error) {
	expires := time.Now().Add(opts.Expires)
	req, err := s.presign.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: &s.bucket, Key: &key, ResponseContentType: optional(opts.ContentType), ResponseContentDisposition: optional(opts.ContentDisposition),
	}, s3.WithPresignExpires(opts.Expires))
	if err != nil {
		return nil, fmt.Errorf("presign get: %w", err)
	}
	return presigned(req.Method, req.URL, req.SignedHeader, expires), nil
}

func presigned(method, address string, signed http.Header, expires time.Time) *domain.PresignedRequest {
	headers := make(map[string]string, len(signed))
	for _, name := range slices.Sorted(maps.Keys(signed)) {
		if !strings.EqualFold(name, "Host") { // every client sends it by itself
			headers[http.CanonicalHeaderKey(name)] = strings.Join(signed[name], ",")
		}
	}
	return &domain.PresignedRequest{Method: method, URL: address, Headers: headers, ExpiresAt: expires}
}
