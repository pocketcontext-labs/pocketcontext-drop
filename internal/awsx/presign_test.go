package awsx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestPresignedFakeBackupRoundTrip(t *testing.T) {
	mem := NewMemBlobStore()
	srv, err := StartPresignedFakeBackupStore(mem)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	ctx := context.Background()
	key := "backups/aaaaaaaaaaaaaaa/bbbbbbbbbbbbbbb"
	payload := []byte("zip backup archive payload bytes")
	sum := sha256.Sum256(payload)
	digest := hex.EncodeToString(sum[:])

	putReq, err := srv.PresignBackupPut(ctx, key, int64(len(payload)), digest, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, putReq.Method, putReq.URL, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range putReq.Headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("presigned PUT status = %d", resp.StatusCode)
	}

	// Immutable: second PUT to same key returns 412.
	req2, _ := http.NewRequestWithContext(ctx, putReq.Method, putReq.URL, bytes.NewReader(payload))
	for k, v := range putReq.Headers {
		req2.Header.Set(k, v)
	}
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("repeat PUT status = %d, want 412", resp2.StatusCode)
	}

	// Authoritative Head reports matching size and SHA-256.
	info, err := srv.Head(ctx, key)
	if err != nil || info.Size != int64(len(payload)) || info.SHA256 != digest {
		t.Fatalf("Head = (%+v, %v)", info, err)
	}

	// Presigned GET returns the exact bytes with download filename.
	getReq, err := srv.PresignBackupGet(ctx, key, "my-app-backup.zip", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	gresp, err := http.Get(getReq.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer gresp.Body.Close()
	got, _ := io.ReadAll(gresp.Body)
	if gresp.StatusCode != http.StatusOK || !bytes.Equal(got, payload) {
		t.Fatalf("presigned GET status=%d body=%q", gresp.StatusCode, got)
	}
	if cd := gresp.Header.Get("Content-Disposition"); cd != `attachment; filename="my-app-backup.zip"` {
		t.Fatalf("Content-Disposition = %q", cd)
	}
}

func TestS3PresignBackupPutHasUniqueHeaders(t *testing.T) {
	cfg := aws.Config{
		Region:      "eu-north-1",
		Credentials: credentials.NewStaticCredentialsProvider("AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", ""),
	}
	store := &S3BlobStore{
		api:    s3.NewFromConfig(cfg),
		bucket: "example-backups",
	}
	sum := sha256.Sum256([]byte("payload"))
	req, err := store.PresignBackupPut(context.Background(), "backups/aaaaaaaaaaaaaaa/bbbbbbbbbbbbbbb", 7, hex.EncodeToString(sum[:]), 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for k, v := range req.Headers {
		lower := strings.ToLower(k)
		if lower == "host" || lower == "content-length" {
			t.Fatalf("unexpected header %q in presigned PUT headers: %v", k, req.Headers)
		}
		if prev, dup := seen[lower]; dup {
			t.Fatalf("duplicate case-variant header %q and %q in %v", prev, k, req.Headers)
		}
		seen[lower] = k
		if v == "" {
			t.Fatalf("empty value for header %q", k)
		}
	}
	for _, want := range []string{"content-type", "if-none-match", "x-amz-checksum-sha256"} {
		if _, ok := seen[want]; !ok {
			t.Fatalf("missing required header %q in %v", want, req.Headers)
		}
	}
}

func TestS3PresignReleasePutAndStagingPurgeGuard(t *testing.T) {
	cfg := aws.Config{
		Region:      "eu-north-1",
		Credentials: credentials.NewStaticCredentialsProvider("AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", ""),
	}
	store := &S3BlobStore{
		api:    s3.NewFromConfig(cfg),
		bucket: "example-releases",
	}
	stagingKey, err := ReleaseStagingKey("abc123456789012")
	if err != nil {
		t.Fatal(err)
	}
	// Rejects non-staging keys (never signs direct puts into releases/<sha256>).
	if _, err := store.PresignReleasePut(context.Background(), "releases/"+strings.Repeat("a", 64), 0, "", 5*time.Minute); err == nil {
		t.Fatal("PresignReleasePut accepted non-staging key")
	}
	// Works without size or sha256 (browser CLI flow).
	reqOpen, err := store.PresignReleasePut(context.Background(), stagingKey, 0, "", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if reqOpen.Method != http.MethodPut || reqOpen.Headers["If-None-Match"] != "*" || reqOpen.Headers["Content-Type"] != "application/octet-stream" {
		t.Fatalf("unexpected open presigned release request: %+v", reqOpen)
	}
	// Works with explicit size and sha256.
	sum := sha256.Sum256([]byte("elf-bytes"))
	reqChecked, err := store.PresignReleasePut(context.Background(), stagingKey, 9, hex.EncodeToString(sum[:]), 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if reqChecked.Headers["X-Amz-Checksum-Sha256"] == "" {
		t.Fatalf("missing checksum header in %+v", reqChecked.Headers)
	}
	// PurgeStaging refuses content-addressed release keys.
	mem := NewMemBlobStore()
	if err := mem.PurgeStaging(context.Background(), "releases/"+strings.Repeat("a", 64)); err == nil {
		t.Fatal("PurgeStaging accepted non-staging key")
	}
}
