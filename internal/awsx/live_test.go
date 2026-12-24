package awsx

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"testing"
	"time"
)

// TestLiveAWS runs the conformance suites against real S3 and SSM. It is
// skipped unless DROP_LIVE_AWS=1, and then needs DROP_AWS_REGION and
// DROP_S3_BUCKET (DROP_SSM_PREFIX defaults to /drop) and credentials from the
// default chain (on walter-aws, the instance profile). It leaves a few small
// random blobs under releases/ (the policy grants no delete) and removes its
// secrets.
func TestLiveAWS(t *testing.T) {
	if os.Getenv("DROP_LIVE_AWS") != "1" {
		t.Skip("live AWS test; set DROP_LIVE_AWS=1 to run it")
	}
	cfg, err := ConfigFromEnv(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	stores, err := OpenAWS(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	var b [15]byte
	_, _ = rand.Read(b[:])
	id := make([]byte, 15)
	for i := range b {
		id[i] = alphabet[int(b[i])%len(alphabet)]
	}
	param, err := SecretParameter(cfg.SSMPrefix, "d-"+string(id), "X")
	if err != nil {
		t.Fatal(err)
	}
	base := param[:len(param)-2]
	t.Run("blobs", func(t *testing.T) { runBlobConformance(t, stores.Blobs, blobSuiteOptions{}) })
	t.Run("secrets", func(t *testing.T) { runSecretConformance(t, stores.Secrets, base, secretSuiteOptions{}) })
}

// TestLiveS3LargeReleaseAndBackupPresign exercises real AWS S3 presigned PUT (> 100 MiB),
// 16 MiB S3 multipart upload (> 100 MiB), PurgeStaging cleanup, and backup presigned
// PUT/GET/PurgeBackup. Skipped unless DROP_LIVE_S3_LARGE=1.
func TestLiveS3LargeReleaseAndBackupPresign(t *testing.T) {
	if os.Getenv("DROP_LIVE_S3_LARGE") != "1" {
		t.Skip("live S3 large upload test; set DROP_LIVE_S3_LARGE=1 to run it")
	}
	ctx := context.Background()
	region := os.Getenv("DROP_AWS_REGION")
	relBucket := os.Getenv("DROP_S3_BUCKET")
	bakBucket := os.Getenv("DROP_BACKUP_BUCKET")
	if region == "" || relBucket == "" || bakBucket == "" {
		t.Fatal("set DROP_AWS_REGION, DROP_S3_BUCKET, and DROP_BACKUP_BUCKET")
	}
	relStores, err := OpenAWS(ctx, Config{Region: region, Bucket: relBucket, SSMPrefix: DefaultSSMPrefix})
	if err != nil {
		t.Fatal(err)
	}
	relS3 := relStores.Blobs.(*S3BlobStore)

	bakStores, err := OpenAWS(ctx, Config{Region: region, Bucket: bakBucket, SSMPrefix: DefaultSSMPrefix})
	if err != nil {
		t.Fatal(err)
	}
	bakS3 := bakStores.Blobs.(*S3BlobStore)

	// 1. Direct S3 Presigned PUT > 100 MiB (105 MiB) -> Head -> Get SHA-256 -> PurgeStaging.
	t.Run("presigned_release_105mib", func(t *testing.T) {
		const totalSize = 105 << 20
		key, err := ReleaseStagingKey("livetestpresign01")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = relS3.PurgeStaging(ctx, key) }()

		tmp, err := os.CreateTemp("", "live-presign-*")
		if err != nil {
			t.Fatal(err)
		}
		defer os.Remove(tmp.Name())
		defer tmp.Close()
		chunk := make([]byte, 1<<20)
		for i := range chunk {
			chunk[i] = byte((i * 31) ^ 0x5a)
		}
		h := sha256.New()
		for i := 0; i < 105; i++ {
			chunk[0] = byte(i)
			if _, err := tmp.Write(chunk); err != nil {
				t.Fatal(err)
			}
			_, _ = h.Write(chunk)
		}
		wantSHA := hex.EncodeToString(h.Sum(nil))
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}

		// Sign WITHOUT size/sha256 (matching the browser CLI flow where file is on a remote host).
		signed, err := relS3.PresignReleasePut(ctx, key, 0, "", 15*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(ctx, signed.Method, signed.URL, tmp)
		if err != nil {
			t.Fatal(err)
		}
		req.ContentLength = totalSize
		for k, v := range signed.Headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("presigned S3 PUT 105 MiB failed: %d %s", resp.StatusCode, body)
		}

		info, err := relS3.Head(ctx, key)
		if err != nil || info.Size != totalSize {
			t.Fatalf("Head = (%+v, %v), want size %d", info, err, totalSize)
		}
		rc, _, err := relS3.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		gh := sha256.New()
		n, err := io.Copy(gh, rc)
		rc.Close()
		if err != nil || n != totalSize || hex.EncodeToString(gh.Sum(nil)) != wantSHA {
			t.Fatalf("Get verify failed: n=%d err=%v sha=%s want=%s", n, err, hex.EncodeToString(gh.Sum(nil)), wantSHA)
		}
		if err := relS3.PurgeStaging(ctx, key); err != nil {
			t.Fatalf("PurgeStaging: %v", err)
		}
		if _, err := relS3.Head(ctx, key); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound after PurgeStaging, got %v", err)
		}
	})

	// 2. S3 Multipart Upload > 100 MiB (7 x 16 MiB = 112 MiB) -> Head -> PurgeStaging.
	t.Run("multipart_release_112mib", func(t *testing.T) {
		const partSize = 16 << 20
		const numParts = 7
		key, err := ReleaseStagingKey("livetestmulti0002")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = relS3.PurgeStaging(ctx, key) }()

		uploadID, err := relS3.StartMultipart(ctx, key, "application/octet-stream")
		if err != nil {
			t.Fatal(err)
		}
		partBuf := make([]byte, partSize)
		var parts []CompletedPart
		for i := 1; i <= numParts; i++ {
			partBuf[0] = byte(i)
			etag, err := relS3.UploadPart(ctx, key, uploadID, int32(i), bytes.NewReader(partBuf), partSize)
			if err != nil {
				_ = relS3.AbortMultipart(ctx, key, uploadID)
				t.Fatalf("UploadPart %d: %v", i, err)
			}
			parts = append(parts, CompletedPart{PartNumber: int32(i), ETag: etag})
		}
		if _, err := relS3.CompleteMultipart(ctx, key, uploadID, parts); err != nil {
			_ = relS3.AbortMultipart(ctx, key, uploadID)
			t.Fatalf("CompleteMultipart: %v", err)
		}
		info, err := relS3.Head(ctx, key)
		if err != nil || info.Size != partSize*numParts {
			t.Fatalf("Head multipart = (%+v, %v), want %d", info, err, partSize*numParts)
		}
		if err := relS3.PurgeStaging(ctx, key); err != nil {
			t.Fatalf("PurgeStaging multipart: %v", err)
		}
	})

	// 3. S3 Backup Presigned PUT + Presigned GET + PurgeBackup.
	t.Run("presigned_backup_roundtrip", func(t *testing.T) {
		key := "backups/livetest0000001/livetest0000002"
		payload := []byte("synthetic-drop-acme-backup-zip-payload-v1")
		sum := sha256.Sum256(payload)
		digest := hex.EncodeToString(sum[:])
		defer func() { _ = bakS3.PurgeBackup(ctx, key) }()

		putReq, err := bakS3.PresignBackupPut(ctx, key, int64(len(payload)), digest, 10*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequestWithContext(ctx, putReq.Method, putReq.URL, bytes.NewReader(payload))
		req.ContentLength = int64(len(payload))
		for k, v := range putReq.Headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("PresignBackupPut failed: %d %s", resp.StatusCode, body)
		}

		getReq, err := bakS3.PresignBackupGet(ctx, key, "acme-test.zip", 10*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		gresp, err := http.Get(getReq.URL)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(gresp.Body)
		gresp.Body.Close()
		if gresp.StatusCode != http.StatusOK || !bytes.Equal(got, payload) {
			t.Fatalf("PresignBackupGet failed: %d %q", gresp.StatusCode, got)
		}
		if err := bakS3.PurgeBackup(ctx, key); err != nil {
			t.Fatalf("PurgeBackup: %v", err)
		}
		// Without s3:ListBucket on the backup bucket, S3 returns 403 Forbidden
		// (instead of 404) for a deleted object; either proves the object is gone.
		if _, err := bakS3.Head(ctx, key); err == nil {
			t.Fatalf("expected Head error after PurgeBackup, got nil")
		}
	})
}
