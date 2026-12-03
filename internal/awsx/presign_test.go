package awsx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"testing"
	"time"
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
