package awsx

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strconv"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// CompletedPart identifies one uploaded multipart segment.
type CompletedPart struct {
	PartNumber int32  `json:"part_number"`
	ETag       string `json:"etag"`
}

// MultipartBackupStore extends BackupStore with streaming multipart uploads
// and byte-range reads so multi-gigabyte backups stream straight to S3 without
// spooling on the control plane's disk.
type MultipartBackupStore interface {
	BackupStore
	StartMultipart(ctx context.Context, key, contentType string) (string, error)
	UploadPart(ctx context.Context, key, uploadID string, partNumber int32, body io.ReadSeeker, size int64) (string, error)
	CompleteMultipart(ctx context.Context, key, uploadID string, parts []CompletedPart) (bool, error)
	AbortMultipart(ctx context.Context, key, uploadID string) error
	GetRange(ctx context.Context, key string, offset, length int64) ([]byte, error)
}

// MultipartReleaseStore extends BlobStore with streaming multipart uploads so
// releases larger than Cloudflare's 100 MB request cap upload in 16 MiB chunks.
type MultipartReleaseStore interface {
	BlobStore
	StartMultipart(ctx context.Context, key, contentType string) (string, error)
	UploadPart(ctx context.Context, key, uploadID string, partNumber int32, body io.ReadSeeker, size int64) (string, error)
	CompleteMultipart(ctx context.Context, key, uploadID string, parts []CompletedPart) (bool, error)
	AbortMultipart(ctx context.Context, key, uploadID string) error
}

// S3MultipartAPI is the subset of *s3.Client used for multipart backup uploads.
type S3MultipartAPI interface {
	CreateMultipartUpload(ctx context.Context, in *s3.CreateMultipartUploadInput, opts ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error)
	UploadPart(ctx context.Context, in *s3.UploadPartInput, opts ...func(*s3.Options)) (*s3.UploadPartOutput, error)
	CompleteMultipartUpload(ctx context.Context, in *s3.CompleteMultipartUploadInput, opts ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error)
	AbortMultipartUpload(ctx context.Context, in *s3.AbortMultipartUploadInput, opts ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error)
}

func (s *S3BlobStore) StartMultipart(ctx context.Context, key, contentType string) (string, error) {
	if err := ValidateKey(key); err != nil {
		return "", err
	}
	mp, ok := s.api.(S3MultipartAPI)
	if !ok {
		return "", errors.New("awsx: S3 client does not support multipart uploads")
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	out, err := mp.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket:      aws.String(s.bucket),
		Key:         aws.String(key),
		ContentType: aws.String(contentType),
	})
	if err != nil {
		return "", fmt.Errorf("awsx: S3 create multipart %s: %w", key, err)
	}
	id := aws.ToString(out.UploadId)
	if id == "" {
		return "", fmt.Errorf("awsx: S3 create multipart %s: empty upload id", key)
	}
	return id, nil
}

func (s *S3BlobStore) UploadPart(ctx context.Context, key, uploadID string, partNumber int32, body io.ReadSeeker, size int64) (string, error) {
	if err := ValidateKey(key); err != nil {
		return "", err
	}
	if uploadID == "" || partNumber < 1 || partNumber > 10000 || body == nil || size <= 0 {
		return "", fmt.Errorf("%w: invalid multipart upload part arguments", ErrInvalid)
	}
	mp, ok := s.api.(S3MultipartAPI)
	if !ok {
		return "", errors.New("awsx: S3 client does not support multipart uploads")
	}
	if _, err := body.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("awsx: rewind part body: %w", err)
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(body, size+1))
	if err != nil {
		return "", fmt.Errorf("awsx: hash part body: %w", err)
	}
	if n != size {
		return "", ErrDigestMismatch
	}
	if _, err := body.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("awsx: rewind part body: %w", err)
	}
	out, err := mp.UploadPart(ctx, &s3.UploadPartInput{
		Bucket:            aws.String(s.bucket),
		Key:               aws.String(key),
		UploadId:          aws.String(uploadID),
		PartNumber:        aws.Int32(partNumber),
		Body:              body,
		ContentLength:     aws.Int64(size),
		ChecksumAlgorithm: types.ChecksumAlgorithmSha256,
		ChecksumSHA256:    aws.String(base64.StdEncoding.EncodeToString(h.Sum(nil))),
	})
	if err != nil {
		return "", fmt.Errorf("awsx: S3 upload part %d for %s: %w", partNumber, key, err)
	}
	etag := aws.ToString(out.ETag)
	if etag == "" {
		return "", fmt.Errorf("awsx: S3 upload part %d for %s: empty etag", partNumber, key)
	}
	return etag, nil
}

func (s *S3BlobStore) CompleteMultipart(ctx context.Context, key, uploadID string, parts []CompletedPart) (bool, error) {
	if err := ValidateKey(key); err != nil {
		return false, err
	}
	if uploadID == "" || len(parts) == 0 {
		return false, fmt.Errorf("%w: invalid complete multipart arguments", ErrInvalid)
	}
	mp, ok := s.api.(S3MultipartAPI)
	if !ok {
		return false, errors.New("awsx: S3 client does not support multipart uploads")
	}
	s3Parts := make([]types.CompletedPart, len(parts))
	for i, p := range parts {
		s3Parts[i] = types.CompletedPart{
			PartNumber: aws.Int32(p.PartNumber),
			ETag:       aws.String(p.ETag),
		}
	}
	_, err := mp.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          aws.String(s.bucket),
		Key:             aws.String(key),
		UploadId:        aws.String(uploadID),
		IfNoneMatch:     aws.String("*"),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: s3Parts},
	})
	if err == nil {
		return true, nil
	}
	switch s3ErrorCode(err) {
	case "PreconditionFailed":
		return false, nil
	case "ConditionalRequestConflict":
		if _, herr := s.Head(ctx, key); herr == nil {
			return false, nil
		}
	}
	return false, fmt.Errorf("awsx: S3 complete multipart %s: %w", key, err)
}

func (s *S3BlobStore) AbortMultipart(ctx context.Context, key, uploadID string) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	if uploadID == "" {
		return nil
	}
	mp, ok := s.api.(S3MultipartAPI)
	if !ok {
		return nil
	}
	_, err := mp.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket:   aws.String(s.bucket),
		Key:      aws.String(key),
		UploadId: aws.String(uploadID),
	})
	if err != nil {
		switch s3ErrorCode(err) {
		case "NoSuchUpload", "AccessDenied":
			// Best-effort abort: already gone or older IAM stack relies on bucket lifecycle rule.
			return nil
		}
		return fmt.Errorf("awsx: S3 abort multipart %s: %w", key, err)
	}
	return nil
}

const maxGetRangeBytes = 16 << 20

func (s *S3BlobStore) GetRange(ctx context.Context, key string, offset, length int64) ([]byte, error) {
	if err := ValidateKey(key); err != nil {
		return nil, err
	}
	if offset < 0 || length <= 0 || length > maxGetRangeBytes {
		return nil, fmt.Errorf("%w: invalid range %d+%d", ErrInvalid, offset, length)
	}
	rng := fmt.Sprintf("bytes=%d-%d", offset, offset+length-1)
	out, err := s.api.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
		Range:  aws.String(rng),
	})
	if err != nil {
		return nil, s3Err("get-range", key, err)
	}
	defer out.Body.Close()
	return io.ReadAll(io.LimitReader(out.Body, length))
}

// --- In-memory multipart support for MemBlobStore ---

type memMultipart struct {
	key   string
	parts map[int32][]byte
	etags map[int32]string
}

var (
	memMultiMu sync.Mutex
	memMultis  = map[*MemBlobStore]map[string]*memMultipart{}
)

func (s *MemBlobStore) multipartMapLocked() map[string]*memMultipart {
	m := memMultis[s]
	if m == nil {
		m = map[string]*memMultipart{}
		memMultis[s] = m
	}
	return m
}

func newUploadID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (s *MemBlobStore) StartMultipart(ctx context.Context, key, _ string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := ValidateKey(key); err != nil {
		return "", err
	}
	id := newUploadID()
	memMultiMu.Lock()
	defer memMultiMu.Unlock()
	s.multipartMapLocked()[id] = &memMultipart{
		key:   key,
		parts: map[int32][]byte{},
		etags: map[int32]string{},
	}
	return id, nil
}

func (s *MemBlobStore) UploadPart(ctx context.Context, key, uploadID string, partNumber int32, body io.ReadSeeker, size int64) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := ValidateKey(key); err != nil {
		return "", err
	}
	if uploadID == "" || partNumber < 1 || partNumber > 10000 || body == nil || size <= 0 {
		return "", fmt.Errorf("%w: invalid multipart part", ErrInvalid)
	}
	if _, err := body.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(body, size+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) != size {
		return "", ErrDigestMismatch
	}
	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`

	memMultiMu.Lock()
	defer memMultiMu.Unlock()
	up := s.multipartMapLocked()[uploadID]
	if up == nil || up.key != key {
		return "", fmt.Errorf("%w: unknown multipart upload", ErrNotFound)
	}
	up.parts[partNumber] = data
	up.etags[partNumber] = etag
	return etag, nil
}

func (s *MemBlobStore) CompleteMultipart(ctx context.Context, key, uploadID string, parts []CompletedPart) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := ValidateKey(key); err != nil {
		return false, err
	}
	memMultiMu.Lock()
	up := s.multipartMapLocked()[uploadID]
	if up == nil || up.key != key {
		memMultiMu.Unlock()
		return false, fmt.Errorf("%w: unknown multipart upload", ErrNotFound)
	}
	sorted := append([]CompletedPart(nil), parts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].PartNumber < sorted[j].PartNumber })
	var assembled bytes.Buffer
	for _, p := range sorted {
		chunk, ok := up.parts[p.PartNumber]
		if !ok || up.etags[p.PartNumber] != p.ETag {
			memMultiMu.Unlock()
			return false, fmt.Errorf("%w: part %d missing or etag mismatch", ErrInvalid, p.PartNumber)
		}
		assembled.Write(chunk)
	}
	delete(s.multipartMapLocked(), uploadID)
	memMultiMu.Unlock()

	data := assembled.Bytes()
	sum := sha256.Sum256(data)
	return s.PutIfAbsent(ctx, key, bytes.NewReader(data), int64(len(data)), hex.EncodeToString(sum[:]))
}

func (s *MemBlobStore) AbortMultipart(_ context.Context, _, uploadID string) error {
	memMultiMu.Lock()
	defer memMultiMu.Unlock()
	if m := memMultis[s]; m != nil {
		delete(m, uploadID)
	}
	return nil
}

func (s *MemBlobStore) GetRange(ctx context.Context, key string, offset, length int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateKey(key); err != nil {
		return nil, err
	}
	if offset < 0 || length <= 0 {
		return nil, fmt.Errorf("%w: invalid range", ErrInvalid)
	}
	s.mu.Lock()
	data, ok := s.blobs[key]
	s.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	if offset >= int64(len(data)) {
		return nil, io.EOF
	}
	end := min(offset+length, int64(len(data)))
	out := make([]byte, end-offset)
	copy(out, data[offset:end])
	return out, nil
}

// --- Directory-backed multipart support for DirBlobStore (--fake-aws DIR) ---

func validUploadID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if !((r >= 'a' && r <= 'f') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

func (s *DirBlobStore) StartMultipart(ctx context.Context, key, _ string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := ValidateKey(key); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	id := newUploadID()
	if err := root.MkdirAll(path.Join(".multipart", id), 0o700); err != nil {
		return "", err
	}
	return id, nil
}

func (s *DirBlobStore) UploadPart(ctx context.Context, key, uploadID string, partNumber int32, body io.ReadSeeker, size int64) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := ValidateKey(key); err != nil {
		return "", err
	}
	if !validUploadID(uploadID) || partNumber < 1 || partNumber > 10000 || body == nil || size <= 0 {
		return "", fmt.Errorf("%w: invalid multipart part", ErrInvalid)
	}
	if _, err := body.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	partPath := path.Join(".multipart", uploadID, "part-"+strconv.Itoa(int(partNumber)))
	f, err := root.OpenFile(partPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, size+1))
	cerr := f.Close()
	if err != nil {
		_ = root.Remove(partPath)
		return "", err
	}
	if cerr != nil {
		_ = root.Remove(partPath)
		return "", cerr
	}
	if n != size {
		_ = root.Remove(partPath)
		return "", ErrDigestMismatch
	}
	return `"` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`, nil
}

func (s *DirBlobStore) CompleteMultipart(ctx context.Context, key, uploadID string, parts []CompletedPart) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := ValidateKey(key); err != nil {
		return false, err
	}
	if !validUploadID(uploadID) || len(parts) == 0 {
		return false, fmt.Errorf("%w: invalid complete multipart", ErrInvalid)
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	if info, err := root.Lstat(key); err == nil {
		if !info.Mode().IsRegular() {
			return false, fmt.Errorf("%w: blob key %q is not a file", ErrInvalid, key)
		}
		_ = os.RemoveAll(path.Join(s.dir, ".multipart", uploadID))
		return false, nil
	}
	if parent := path.Dir(key); parent != "." {
		if err := root.MkdirAll(parent, 0o700); err != nil {
			return false, err
		}
	}
	sorted := append([]CompletedPart(nil), parts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].PartNumber < sorted[j].PartNumber })
	tmp := path.Join(path.Dir(key), tempName())
	defer root.Remove(tmp)
	dst, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false, err
	}
	for _, p := range sorted {
		partPath := path.Join(".multipart", uploadID, "part-"+strconv.Itoa(int(p.PartNumber)))
		pf, err := root.Open(partPath)
		if err != nil {
			dst.Close()
			return false, err
		}
		h := sha256.New()
		_, err = io.Copy(io.MultiWriter(dst, h), pf)
		pf.Close()
		if err != nil {
			dst.Close()
			return false, err
		}
		if `"`+hex.EncodeToString(h.Sum(nil)[:16])+`"` != p.ETag {
			dst.Close()
			return false, fmt.Errorf("%w: etag mismatch for part %d", ErrInvalid, p.PartNumber)
		}
	}
	if err := dst.Sync(); err != nil {
		dst.Close()
		return false, err
	}
	if err := dst.Close(); err != nil {
		return false, err
	}
	if err := root.Link(tmp, key); err != nil {
		if errors.Is(err, fs.ErrExist) {
			_ = os.RemoveAll(path.Join(s.dir, ".multipart", uploadID))
			return false, nil
		}
		return false, err
	}
	_ = os.RemoveAll(path.Join(s.dir, ".multipart", uploadID))
	return true, nil
}

func (s *DirBlobStore) AbortMultipart(_ context.Context, _, uploadID string) error {
	if !validUploadID(uploadID) {
		return nil
	}
	_ = os.RemoveAll(path.Join(s.dir, ".multipart", uploadID))
	return nil
}

func (s *DirBlobStore) GetRange(ctx context.Context, key string, offset, length int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateKey(key); err != nil {
		return nil, err
	}
	if offset < 0 || length <= 0 {
		return nil, fmt.Errorf("%w: invalid range", ErrInvalid)
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(key)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
		}
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, length)
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if n == 0 && errors.Is(err, io.EOF) {
		return nil, io.EOF
	}
	return buf[:n], nil
}
