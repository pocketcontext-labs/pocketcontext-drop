package awsx

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// ErrPresignUnsupported reports a BackupStore without presigned URL support.
var ErrPresignUnsupported = errors.New("awsx: presigned URLs are not supported by this store")

// PresignedRequest describes one short-lived direct HTTP request to object storage.
type PresignedRequest struct {
	URL     string            `json:"url"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers,omitempty"`
}

// BackupPresigner signs direct object-storage PUT and GET URLs for backups.
type BackupPresigner interface {
	PresignBackupPut(ctx context.Context, key string, size int64, sha256hex string, ttl time.Duration) (PresignedRequest, error)
	PresignBackupGet(ctx context.Context, key string, filename string, ttl time.Duration) (PresignedRequest, error)
}

// ReleasePresigner signs direct object-storage PUT URLs for staged release uploads
// under releases/staging/<id>. Size and sha256hex are optional (0 / "" when unknown
// before upload, e.g. from a browser generating a CLI upload command).
type ReleasePresigner interface {
	PresignReleasePut(ctx context.Context, key string, size int64, sha256hex string, ttl time.Duration) (PresignedRequest, error)
}

var safeDownloadName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

func sanitizeFilename(name string) string {
	if safeDownloadName.MatchString(name) {
		return name
	}
	return "backup.zip"
}

func flattenSignedHeaders(h http.Header) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, vals := range h {
		if len(vals) == 0 || strings.EqualFold(k, "Host") || strings.EqualFold(k, "Content-Length") {
			continue
		}
		setHeaderCaseInsensitive(out, k, strings.Join(vals, ","))
	}
	return out
}

func setHeaderCaseInsensitive(headers map[string]string, name, value string) {
	for k := range headers {
		if strings.EqualFold(k, name) {
			delete(headers, k)
		}
	}
	headers[name] = value
}

// PresignBackupPut signs an immutable SHA-256-verified PutObject request.
func (s *S3BlobStore) PresignBackupPut(ctx context.Context, key string, size int64, sha256hex string, ttl time.Duration) (PresignedRequest, error) {
	if !backupKeyPattern.MatchString(key) || size < 1 || !ValidSHA256(sha256hex) || ttl <= 0 || ttl > time.Hour {
		return PresignedRequest{}, ErrInvalid
	}
	client, ok := s.api.(*s3.Client)
	if !ok {
		return PresignedRequest{}, ErrPresignUnsupported
	}
	raw, err := hex.DecodeString(sha256hex)
	if err != nil {
		return PresignedRequest{}, ErrInvalid
	}
	b64 := base64.StdEncoding.EncodeToString(raw)
	pc := s3.NewPresignClient(client)
	req, err := pc.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket:            aws.String(s.bucket),
		Key:               aws.String(key),
		ContentLength:     aws.Int64(size),
		ContentType:       aws.String("application/zip"),
		ChecksumAlgorithm: types.ChecksumAlgorithmSha256,
		ChecksumSHA256:    aws.String(b64),
		IfNoneMatch:       aws.String("*"),
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return PresignedRequest{}, fmt.Errorf("awsx: presign put %s: %w", key, err)
	}
	headers := flattenSignedHeaders(req.SignedHeader)
	if headers == nil {
		headers = map[string]string{}
	}
	setHeaderCaseInsensitive(headers, "Content-Type", "application/zip")
	setHeaderCaseInsensitive(headers, "If-None-Match", "*")
	setHeaderCaseInsensitive(headers, "X-Amz-Checksum-Sha256", b64)
	return PresignedRequest{URL: req.URL, Method: req.Method, Headers: headers}, nil
}

// PresignBackupGet signs a short-lived GetObject request for restore or owner download.
func (s *S3BlobStore) PresignBackupGet(ctx context.Context, key string, filename string, ttl time.Duration) (PresignedRequest, error) {
	if !backupKeyPattern.MatchString(key) || ttl <= 0 || ttl > time.Hour {
		return PresignedRequest{}, ErrInvalid
	}
	client, ok := s.api.(*s3.Client)
	if !ok {
		return PresignedRequest{}, ErrPresignUnsupported
	}
	in := &s3.GetObjectInput{
		Bucket:              aws.String(s.bucket),
		Key:                 aws.String(key),
		ResponseContentType: aws.String("application/zip"),
	}
	if filename != "" {
		in.ResponseContentDisposition = aws.String(fmt.Sprintf(`attachment; filename="%s"`, sanitizeFilename(filename)))
	}
	pc := s3.NewPresignClient(client)
	req, err := pc.PresignGetObject(ctx, in, s3.WithPresignExpires(ttl))
	if err != nil {
		return PresignedRequest{}, fmt.Errorf("awsx: presign get %s: %w", key, err)
	}
	return PresignedRequest{URL: req.URL, Method: req.Method, Headers: flattenSignedHeaders(req.SignedHeader)}, nil
}

// PresignReleasePut signs a short-lived PutObject request into releases/staging/<id>.
// When size > 0 and sha256hex is provided, S3 enforces exact length and SHA-256 checksum;
// otherwise S3 enforces Content-Type and If-None-Match: * and the server verifies size,
// ELF headers, SHA-256, and --drop-manifest upon completion.
func (s *S3BlobStore) PresignReleasePut(ctx context.Context, key string, size int64, sha256hex string, ttl time.Duration) (PresignedRequest, error) {
	if !releaseStagingKeyPattern.MatchString(key) || size < 0 || ttl <= 0 || ttl > time.Hour {
		return PresignedRequest{}, ErrInvalid
	}
	if sha256hex != "" && !ValidSHA256(sha256hex) {
		return PresignedRequest{}, ErrInvalid
	}
	client, ok := s.api.(*s3.Client)
	if !ok {
		return PresignedRequest{}, ErrPresignUnsupported
	}
	in := &s3.PutObjectInput{
		Bucket:      aws.String(s.bucket),
		Key:         aws.String(key),
		ContentType: aws.String("application/octet-stream"),
		IfNoneMatch: aws.String("*"),
	}
	if size > 0 {
		in.ContentLength = aws.Int64(size)
	}
	var b64 string
	if sha256hex != "" {
		raw, err := hex.DecodeString(sha256hex)
		if err != nil {
			return PresignedRequest{}, ErrInvalid
		}
		b64 = base64.StdEncoding.EncodeToString(raw)
		in.ChecksumAlgorithm = types.ChecksumAlgorithmSha256
		in.ChecksumSHA256 = aws.String(b64)
	}
	pc := s3.NewPresignClient(client)
	req, err := pc.PresignPutObject(ctx, in, s3.WithPresignExpires(ttl))
	if err != nil {
		return PresignedRequest{}, fmt.Errorf("awsx: presign release put %s: %w", key, err)
	}
	headers := flattenSignedHeaders(req.SignedHeader)
	if headers == nil {
		headers = map[string]string{}
	}
	setHeaderCaseInsensitive(headers, "Content-Type", "application/octet-stream")
	setHeaderCaseInsensitive(headers, "If-None-Match", "*")
	if b64 != "" {
		setHeaderCaseInsensitive(headers, "X-Amz-Checksum-Sha256", b64)
	}
	return PresignedRequest{URL: req.URL, Method: req.Method, Headers: headers}, nil
}
