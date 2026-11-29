package awsx

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
)

func TestEnvelopeSealAndOpen(t *testing.T) {
	dir := t.TempDir()
	dirKeys, err := NewDirKeyService(filepath.Join(dir, "kms"))
	if err != nil {
		t.Fatal(err)
	}
	for name, keys := range map[string]KeyService{"mem": NewMemKeyService(), "dir": dirKeys} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			ec := map[string]string{"drop:credential": "smtp", "drop:domain": "drop.example.test"}
			plain := []byte(`{"password":"PLAIN-SENTINEL"}`)
			sealed, err := Seal(ctx, keys, FakeKeyID, ec, []byte("aad-1"), plain)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(sealed.Ciphertext, []byte("PLAIN-SENTINEL")) || bytes.Contains(sealed.WrappedKey, []byte("PLAIN-SENTINEL")) || sealed.KeyARN != FakeKeyARN {
				t.Fatalf("sealed value leaks or names the wrong key: %+v", sealed)
			}
			got, err := Open(ctx, keys, sealed, ec, []byte("aad-1"))
			if err != nil || !bytes.Equal(got, plain) {
				t.Fatalf("open: %q %v", got, err)
			}
			other := map[string]string{"drop:credential": "smtp", "drop:domain": "other.example.test"}
			if _, err := Open(ctx, keys, sealed, other, []byte("aad-1")); err == nil {
				t.Fatal("another encryption context opened the value")
			}
			if _, err := Open(ctx, keys, sealed, ec, []byte("aad-2")); err == nil {
				t.Fatal("other authenticated data opened the value")
			}
			tampered := sealed
			tampered.Ciphertext = append([]byte(nil), sealed.Ciphertext...)
			tampered.Ciphertext[len(tampered.Ciphertext)-1] ^= 1
			if _, err := Open(ctx, keys, tampered, ec, []byte("aad-1")); err == nil {
				t.Fatal("a tampered ciphertext opened")
			}
			again, _ := Seal(ctx, keys, FakeKeyID, ec, []byte("aad-1"), plain)
			if bytes.Equal(again.WrappedKey, sealed.WrappedKey) || bytes.Equal(again.Ciphertext, sealed.Ciphertext) {
				t.Fatal("two seals share a data key or nonce")
			}
			if _, err := Seal(ctx, keys, "bad key id", ec, nil, plain); err == nil {
				t.Fatal("a malformed key id was accepted")
			}
			if _, err := Seal(ctx, keys, FakeKeyID, ec, nil, nil); err == nil {
				t.Fatal("an empty value was sealed")
			}
		})
	}
	// The directory fake's key survives a reopen; another directory's does not open it.
	ec := map[string]string{"drop:credential": "dns"}
	sealed, err := Seal(context.Background(), dirKeys, FakeKeyID, ec, nil, []byte("v"))
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := NewDirKeyService(filepath.Join(dir, "kms"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Open(context.Background(), reopened, sealed, ec, nil); err != nil || string(got) != "v" {
		t.Fatalf("reopened fake: %q %v", got, err)
	}
	if info, err := os.Stat(filepath.Join(dir, "kms", "key")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", info, err)
	}
	stranger, _ := NewDirKeyService(filepath.Join(t.TempDir(), "kms"))
	if _, err := Open(context.Background(), stranger, sealed, ec, nil); err == nil {
		t.Fatal("another fake's key opened the value")
	}
	mem := NewMemKeyService()
	mem.SetFail(errors.New("KMS outage"))
	if _, err := Seal(context.Background(), mem, FakeKeyID, ec, nil, []byte("v")); err == nil || mem.Calls() != 1 {
		t.Fatal("a failing KMS sealed a value")
	}
}

type fakeKMSAPI struct {
	gen     *kms.GenerateDataKeyInput
	dec     *kms.DecryptInput
	decARN  string
	plain   []byte
	wrapped []byte
}

func (f *fakeKMSAPI) GenerateDataKey(_ context.Context, in *kms.GenerateDataKeyInput, _ ...func(*kms.Options)) (*kms.GenerateDataKeyOutput, error) {
	f.gen = in
	return &kms.GenerateDataKeyOutput{Plaintext: append([]byte(nil), f.plain...), CiphertextBlob: f.wrapped, KeyId: aws.String("arn:aws:kms:eu-north-1:111122223333:key/k")}, nil
}

func (f *fakeKMSAPI) Decrypt(_ context.Context, in *kms.DecryptInput, _ ...func(*kms.Options)) (*kms.DecryptOutput, error) {
	f.dec = in
	return &kms.DecryptOutput{Plaintext: append([]byte(nil), f.plain...), KeyId: aws.String(f.decARN)}, nil
}

func TestKMSKeyServiceRequests(t *testing.T) {
	api := &fakeKMSAPI{plain: bytes.Repeat([]byte{7}, 32), wrapped: []byte("wrapped"), decARN: "arn:aws:kms:eu-north-1:111122223333:key/k"}
	keys := NewKMSKeyService(api)
	ec := map[string]string{"drop:credential": "smtp", "drop:domain": "drop.example.test"}
	sealed, err := Seal(context.Background(), keys, "alias/drop-control", ec, []byte("a"), []byte("value"))
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToString(api.gen.KeyId) != "alias/drop-control" || api.gen.KeySpec != kmstypes.DataKeySpecAes256 || api.gen.EncryptionContext["drop:domain"] != "drop.example.test" {
		t.Fatalf("GenerateDataKey request: %+v", api.gen)
	}
	if sealed.KeyARN != "arn:aws:kms:eu-north-1:111122223333:key/k" || string(sealed.WrappedKey) != "wrapped" {
		t.Fatalf("sealed: %+v", sealed)
	}
	if got, err := Open(context.Background(), keys, sealed, ec, []byte("a")); err != nil || string(got) != "value" {
		t.Fatalf("open: %q %v", got, err)
	}
	if aws.ToString(api.dec.KeyId) != sealed.KeyARN || api.dec.EncryptionContext["drop:credential"] != "smtp" {
		t.Fatalf("Decrypt request: %+v", api.dec)
	}
	api.decARN = "arn:aws:kms:eu-north-1:111122223333:key/other"
	if _, err := Open(context.Background(), keys, sealed, ec, []byte("a")); err == nil {
		t.Fatal("a data key unwrapped by another key was used")
	}
}
