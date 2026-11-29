package awsx

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
)

// Envelope encryption of the control plane's platform credentials (SMTP, the
// Cloudflare DNS token) with AWS KMS. Each value gets its own 256-bit data
// key from KMS GenerateDataKey; the value is sealed in process with
// AES-256-GCM and only the ciphertext, the KMS-wrapped data key and the key
// ARN are kept. Opening calls KMS Decrypt with the same encryption context,
// so a copy of the database (a backup or the Litestream replica) is useless
// without kms:Decrypt on that key for that context. Plaintext data keys live
// only in memory and are cleared after use.

// EnvKMSKeyID names the KMS key (key ARN, alias ARN or alias/NAME) that new
// platform credentials are encrypted under.
const EnvKMSKeyID = "DROP_KMS_KEY_ID"

// FakeKeyID is the key id of the fakes when DROP_KMS_KEY_ID is unset, and
// FakeKeyARN the ARN they report for every data key.
const (
	FakeKeyID  = "alias/drop-local"
	FakeKeyARN = "arn:aws:kms:local:000000000000:key/00000000-0000-4000-8000-000000000000"
)

var keyIDPattern = regexp.MustCompile(`^[A-Za-z0-9:/_+=.@-]+$`)

// ValidateKeyID accepts a KMS key id, key ARN, alias name or alias ARN.
func ValidateKeyID(id string) error {
	if len(id) > 2048 || !keyIDPattern.MatchString(id) {
		return fmt.Errorf("%w: %s must be a KMS key ARN, key id or alias", ErrInvalid, EnvKMSKeyID)
	}
	return nil
}

// DataKey is a fresh data key: its plaintext (32 bytes, clear it after use),
// the same key wrapped by KMS, and the ARN of the key that wrapped it.
type DataKey struct {
	Plaintext []byte
	Wrapped   []byte
	KeyARN    string
}

// KeyService is the part of KMS that envelope encryption uses. Errors never
// carry key material.
type KeyService interface {
	// GenerateDataKey returns a new AES-256 data key wrapped under keyID,
	// bound to the encryption context.
	GenerateDataKey(ctx context.Context, keyID string, encryptionContext map[string]string) (DataKey, error)
	// Decrypt unwraps a data key. It fails unless keyARN wrapped it with the
	// same encryption context.
	Decrypt(ctx context.Context, keyARN string, wrapped []byte, encryptionContext map[string]string) ([]byte, error)
}

// Sealed is an envelope-encrypted value as stored: Ciphertext is the
// AES-256-GCM nonce followed by the sealed value and its tag.
type Sealed struct {
	Ciphertext []byte
	WrappedKey []byte
	KeyARN     string
}

const gcmNonceBytes = 12

// MaxSealedPlaintext bounds one sealed value.
const MaxSealedPlaintext = 32 << 10

// Seal encrypts plaintext under a new data key from keys. aad is extra
// authenticated data (not secret, not stored) that Open must repeat.
func Seal(ctx context.Context, keys KeyService, keyID string, encryptionContext map[string]string, aad, plaintext []byte) (Sealed, error) {
	if len(plaintext) == 0 || len(plaintext) > MaxSealedPlaintext {
		return Sealed{}, fmt.Errorf("%w: a sealed value is 1-%d bytes", ErrInvalid, MaxSealedPlaintext)
	}
	if err := ValidateKeyID(keyID); err != nil {
		return Sealed{}, err
	}
	dk, err := keys.GenerateDataKey(ctx, keyID, encryptionContext)
	if err != nil {
		return Sealed{}, err
	}
	defer clear(dk.Plaintext)
	if len(dk.Plaintext) != 32 || len(dk.Wrapped) == 0 || dk.KeyARN == "" {
		return Sealed{}, errors.New("awsx: KMS returned an unusable data key")
	}
	aead, err := newGCM(dk.Plaintext)
	if err != nil {
		return Sealed{}, err
	}
	nonce := make([]byte, gcmNonceBytes, gcmNonceBytes+len(plaintext)+aead.Overhead())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return Sealed{}, err
	}
	return Sealed{Ciphertext: aead.Seal(nonce, nonce, plaintext, aad), WrappedKey: dk.Wrapped, KeyARN: dk.KeyARN}, nil
}

// Open decrypts a Sealed value with the same encryption context and aad.
func Open(ctx context.Context, keys KeyService, s Sealed, encryptionContext map[string]string, aad []byte) ([]byte, error) {
	if len(s.Ciphertext) < gcmNonceBytes+16 || len(s.WrappedKey) == 0 || s.KeyARN == "" {
		return nil, fmt.Errorf("%w: incomplete sealed value", ErrInvalid)
	}
	key, err := keys.Decrypt(ctx, s.KeyARN, s.WrappedKey, encryptionContext)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	if len(key) != 32 {
		return nil, errors.New("awsx: KMS returned an unusable data key")
	}
	aead, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, s.Ciphertext[:gcmNonceBytes], s.Ciphertext[gcmNonceBytes:], aad)
	if err != nil {
		return nil, errors.New("awsx: a sealed value failed authentication")
	}
	return plain, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// KMSAPI is the subset of the KMS client the key service calls.
type KMSAPI interface {
	GenerateDataKey(ctx context.Context, in *kms.GenerateDataKeyInput, opts ...func(*kms.Options)) (*kms.GenerateDataKeyOutput, error)
	Decrypt(ctx context.Context, in *kms.DecryptInput, opts ...func(*kms.Options)) (*kms.DecryptOutput, error)
}

// KMSKeyService is KeyService on AWS KMS, through the default credential
// chain (the instance role on EC2).
type KMSKeyService struct{ api KMSAPI }

// NewKMSKeyService wraps a KMS client.
func NewKMSKeyService(api KMSAPI) *KMSKeyService { return &KMSKeyService{api: api} }

func (k *KMSKeyService) GenerateDataKey(ctx context.Context, keyID string, encryptionContext map[string]string) (DataKey, error) {
	out, err := k.api.GenerateDataKey(ctx, &kms.GenerateDataKeyInput{
		KeyId: aws.String(keyID), KeySpec: kmstypes.DataKeySpecAes256, EncryptionContext: encryptionContext,
	})
	if err != nil {
		return DataKey{}, fmt.Errorf("awsx: KMS GenerateDataKey: %w", err)
	}
	return DataKey{Plaintext: out.Plaintext, Wrapped: out.CiphertextBlob, KeyARN: aws.ToString(out.KeyId)}, nil
}

func (k *KMSKeyService) Decrypt(ctx context.Context, keyARN string, wrapped []byte, encryptionContext map[string]string) ([]byte, error) {
	out, err := k.api.Decrypt(ctx, &kms.DecryptInput{
		KeyId: aws.String(keyARN), CiphertextBlob: wrapped, EncryptionContext: encryptionContext,
	})
	if err != nil {
		return nil, fmt.Errorf("awsx: KMS Decrypt: %w", err)
	}
	if aws.ToString(out.KeyId) != keyARN {
		clear(out.Plaintext)
		return nil, errors.New("awsx: KMS Decrypt answered for another key")
	}
	return out.Plaintext, nil
}

// fakeKeys wraps data keys with a local master key: AES-256-GCM with the
// key ARN and the canonical encryption context as authenticated data, so the
// fake refuses another context exactly like KMS does.
type fakeKeys struct {
	master []byte
}

func canonicalContext(encryptionContext map[string]string) []byte {
	names := make([]string, 0, len(encryptionContext))
	for name := range encryptionContext {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		fmt.Fprintf(&b, "%d:%s=%d:%s;", len(name), name, len(encryptionContext[name]), encryptionContext[name])
	}
	return []byte(b.String())
}

func (f *fakeKeys) GenerateDataKey(ctx context.Context, keyID string, encryptionContext map[string]string) (DataKey, error) {
	if err := ctx.Err(); err != nil {
		return DataKey{}, err
	}
	if err := ValidateKeyID(keyID); err != nil {
		return DataKey{}, err
	}
	plain := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, plain); err != nil {
		return DataKey{}, err
	}
	aead, err := newGCM(f.master)
	if err != nil {
		return DataKey{}, err
	}
	nonce := make([]byte, gcmNonceBytes)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return DataKey{}, err
	}
	aad := append([]byte(FakeKeyARN+"\x00"), canonicalContext(encryptionContext)...)
	return DataKey{Plaintext: plain, Wrapped: aead.Seal(nonce, nonce, plain, aad), KeyARN: FakeKeyARN}, nil
}

func (f *fakeKeys) Decrypt(ctx context.Context, keyARN string, wrapped []byte, encryptionContext map[string]string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if keyARN != FakeKeyARN || len(wrapped) < gcmNonceBytes+16 {
		return nil, errors.New("awsx: fake KMS Decrypt: InvalidCiphertextException")
	}
	aead, err := newGCM(f.master)
	if err != nil {
		return nil, err
	}
	aad := append([]byte(keyARN+"\x00"), canonicalContext(encryptionContext)...)
	plain, err := aead.Open(nil, wrapped[:gcmNonceBytes], wrapped[gcmNonceBytes:], aad)
	if err != nil {
		return nil, errors.New("awsx: fake KMS Decrypt: InvalidCiphertextException")
	}
	return plain, nil
}

// MemKeyService is an in-memory fake KMS for unit tests. Fail, when set,
// makes every call fail (a KMS outage or a denied key).
type MemKeyService struct {
	fakeKeys
	mu   sync.Mutex
	fail error
	// Calls counts GenerateDataKey and Decrypt calls.
	calls int
}

// NewMemKeyService returns a fake KMS with a random master key.
func NewMemKeyService() *MemKeyService {
	master := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, master); err != nil {
		panic(err)
	}
	return &MemKeyService{fakeKeys: fakeKeys{master: master}}
}

// SetFail makes every later call fail with err (nil restores service).
func (m *MemKeyService) SetFail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fail = err
}

// Calls returns how many calls reached the fake.
func (m *MemKeyService) Calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *MemKeyService) begin() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	return m.fail
}

func (m *MemKeyService) GenerateDataKey(ctx context.Context, keyID string, encryptionContext map[string]string) (DataKey, error) {
	if err := m.begin(); err != nil {
		return DataKey{}, err
	}
	return m.fakeKeys.GenerateDataKey(ctx, keyID, encryptionContext)
}

func (m *MemKeyService) Decrypt(ctx context.Context, keyARN string, wrapped []byte, encryptionContext map[string]string) ([]byte, error) {
	if err := m.begin(); err != nil {
		return nil, err
	}
	return m.fakeKeys.Decrypt(ctx, keyARN, wrapped, encryptionContext)
}

// DirKeyService is the directory fake's KMS: its master key is DIR/kms/key
// (32 random bytes, 0600), created on first use and then reused, so a
// server restarted on the same --fake-aws DIR opens what it sealed before.
type DirKeyService struct{ fakeKeys }

// NewDirKeyService opens or creates the master key under dir.
func NewDirKeyService(dir string) (*DirKeyService, error) {
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	master, err := root.ReadFile("key")
	if errors.Is(err, os.ErrNotExist) {
		fresh := make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, fresh); err != nil {
			return nil, err
		}
		tmp := tempName()
		if err := root.WriteFile(tmp, fresh, 0o600); err != nil {
			return nil, err
		}
		linkErr := root.Link(tmp, "key")
		_ = root.Remove(tmp)
		if linkErr != nil && !errors.Is(linkErr, os.ErrExist) {
			return nil, linkErr
		}
		master, err = root.ReadFile("key")
	}
	if err != nil {
		return nil, fmt.Errorf("awsx: read %s: %w", filepath.Join(dir, "key"), err)
	}
	if len(master) != 32 {
		return nil, fmt.Errorf("awsx: %s is not a 32-byte key", filepath.Join(dir, "key"))
	}
	return &DirKeyService{fakeKeys{master: master}}, nil
}
