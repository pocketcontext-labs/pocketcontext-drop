package awsx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"testing"
)

func TestMultipartBackupRoundTrip(t *testing.T) {
	stores := []struct {
		name  string
		store MultipartBackupStore
	}{
		{"mem", NewMemBlobStore()},
		{"dir", func() MultipartBackupStore {
			s, err := NewDirBlobStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			return s
		}()},
	}

	payload := bytes.Repeat([]byte("generic-backup-archive-data-0123456789"), 200)
	wantSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(wantSum[:])
	key := "backups/aaaaaaaaaaaaaaa/bbbbbbbbbbbbbbb"

	for _, tc := range stores {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			uid, err := tc.store.StartMultipart(ctx, key, "application/zip")
			if err != nil {
				t.Fatalf("StartMultipart: %v", err)
			}
			c1 := len(payload) / 3
			c2 := (2 * len(payload)) / 3
			var parts []CompletedPart
			for idx, chunk := range [][]byte{payload[:c1], payload[c1:c2], payload[c2:]} {
				etag, err := tc.store.UploadPart(ctx, key, uid, int32(idx+1), bytes.NewReader(chunk), int64(len(chunk)))
				if err != nil {
					t.Fatalf("UploadPart %d: %v", idx+1, err)
				}
				parts = append(parts, CompletedPart{PartNumber: int32(idx + 1), ETag: etag})
			}
			created, err := tc.store.CompleteMultipart(ctx, key, uid, parts)
			if err != nil || !created {
				t.Fatalf("CompleteMultipart: created=%v err=%v", created, err)
			}
			rc, info, err := tc.store.Get(ctx, key)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			got, _ := io.ReadAll(rc)
			rc.Close()
			if info.Size != int64(len(payload)) || !bytes.Equal(got, payload) {
				t.Fatalf("assembled payload mismatch: size=%d want=%d", len(got), len(payload))
			}
			sum := sha256.Sum256(got)
			if hex.EncodeToString(sum[:]) != wantHex {
				t.Fatalf("digest mismatch")
			}
			// Range read returns exact byte slice.
			rng, err := tc.store.GetRange(ctx, key, 100, 50)
			if err != nil || !bytes.Equal(rng, payload[100:150]) {
				t.Fatalf("GetRange mismatch: err=%v len=%d", err, len(rng))
			}
			// Abort is idempotent.
			uid2, err := tc.store.StartMultipart(ctx, "backups/aaaaaaaaaaaaaaa/ccccccccccccccc", "application/zip")
			if err != nil {
				t.Fatalf("StartMultipart 2: %v", err)
			}
			if err := tc.store.AbortMultipart(ctx, "backups/aaaaaaaaaaaaaaa/ccccccccccccccc", uid2); err != nil {
				t.Fatalf("AbortMultipart: %v", err)
			}
		})
	}
}
