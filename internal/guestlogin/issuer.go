// Package guestlogin issues OIDC ID tokens for official workspaces.
package guestlogin

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	codeLifetime = 90 * time.Second
	maxCodes     = 1024
)

var (
	ErrInvalidRequest = errors.New("invalid workspace authorization request")
	ErrInvalidGrant   = errors.New("invalid or expired authorization code")
	ErrCapacity       = errors.New("workspace sign-in temporarily unavailable")
)

// Request carries the security parameters for a browser authorization.
type Request struct {
	ClientID    string
	RedirectURI string
	Challenge   string
	Nonce       string
}

// Eligible checks the current Drop account and workspace ownership. It must
// reject suspended accounts and unavailable workspaces.
type Eligible func(subject, clientID, redirectURI string) bool

type grant struct {
	request Request
	subject string
	expires time.Time
}

// VerificationKey is an additional public RSA key served in JWKS and guest configs
// during key rotation overlap windows.
type VerificationKey struct {
	KeyID string
	Key   *rsa.PublicKey
}

// Issuer stores short-lived pending codes in memory. Restarting invalidates them.
type Issuer struct {
	origin         string
	keyID          string
	key            *rsa.PrivateKey
	additionalKeys []VerificationKey
	eligible       Eligible

	mu    sync.Mutex
	codes map[[sha256.Size]byte]grant
}

// SetAdditionalKeys registers extra verification public keys (for zero-downtime key rotation).
func (i *Issuer) SetAdditionalKeys(keys []VerificationKey) error {
	if len(keys) > 7 {
		return errors.New("too many additional verification keys")
	}
	seen := map[string]bool{i.keyID: true}
	out := make([]VerificationKey, 0, len(keys))
	for _, k := range keys {
		if k.KeyID == "" || k.Key == nil || k.Key.N == nil || k.Key.N.BitLen() < 2048 || seen[k.KeyID] {
			return errors.New("invalid or duplicate additional verification key")
		}
		seen[k.KeyID] = true
		out = append(out, k)
	}
	i.additionalKeys = out
	return nil
}

func New(origin, keyID string, key *rsa.PrivateKey, eligible Eligible) (*Issuer, error) {
	u := httpsURL(origin)
	if u == nil || u.Path != "" || keyID == "" || key == nil || key.N == nil ||
		key.N.BitLen() < 2048 || key.Validate() != nil || eligible == nil {
		return nil, errors.New("invalid workspace identity issuer configuration")
	}
	return &Issuer{
		origin: origin, keyID: keyID, key: key, eligible: eligible,
		codes: make(map[[sha256.Size]byte]grant),
	}, nil
}

func httpsURL(value string) *url.URL {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil
	}
	return u
}

// validate checks the shape of the authorization request.
func (i *Issuer) validate(request Request) error {
	challenge, err := base64.RawURLEncoding.Strict().DecodeString(request.Challenge)
	callback := httpsURL(request.RedirectURI)
	if request.ClientID == "" || callback == nil || callback.Scheme+"://"+callback.Host == i.origin ||
		len(request.Challenge) != 43 || err != nil || len(challenge) != sha256.Size ||
		request.Nonce == "" || len(request.Nonce) > 256 {
		return ErrInvalidRequest
	}
	return nil
}

// Issue creates a code for the account already authenticated by Drop.
func (i *Issuer) Issue(request Request, subject string) (string, error) {
	if i.validate(request) != nil || subject == "" || !i.eligible(subject, request.ClientID, request.RedirectURI) {
		return "", ErrInvalidRequest
	}
	now := time.Now()
	var random [32]byte
	rand.Read(random[:])
	code := base64.RawURLEncoding.EncodeToString(random[:])
	hash := sha256.Sum256([]byte(code))

	const maxCodesPerSubject = 16
	i.mu.Lock()
	defer i.mu.Unlock()
	var subjCount int
	var oldestKey [32]byte
	var oldestExp time.Time
	for key, existing := range i.codes {
		if !now.Before(existing.expires) {
			delete(i.codes, key)
			continue
		}
		if existing.subject == subject {
			subjCount++
			if oldestExp.IsZero() || existing.expires.Before(oldestExp) {
				oldestKey, oldestExp = key, existing.expires
			}
		}
	}
	if subjCount >= maxCodesPerSubject {
		delete(i.codes, oldestKey)
	}
	if len(i.codes) >= maxCodes {
		return "", ErrCapacity
	}
	i.codes[hash] = grant{request: request, subject: subject, expires: now.Add(codeLifetime)}
	return code, nil
}

// Redeem consumes a code and returns an ID token scoped to the original client.
func (i *Issuer) Redeem(clientID, redirectURI, code, verifier string) (string, error) {
	if len(code) != 43 || len(verifier) < 43 || len(verifier) > 128 ||
		strings.IndexFunc(verifier, invalidVerifierRune) >= 0 {
		return "", ErrInvalidGrant
	}
	hash := sha256.Sum256([]byte(code))
	i.mu.Lock()
	pending, ok := i.codes[hash]
	delete(i.codes, hash)
	i.mu.Unlock()

	now := time.Now()
	challenge := sha256.Sum256([]byte(verifier))
	if !ok || !now.Before(pending.expires) || clientID != pending.request.ClientID ||
		redirectURI != pending.request.RedirectURI ||
		subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(challenge[:])), []byte(pending.request.Challenge)) != 1 ||
		!i.eligible(pending.subject, clientID, redirectURI) {
		return "", ErrInvalidGrant
	}
	claims := struct {
		jwt.RegisteredClaims
		Nonce string `json:"nonce"`
	}{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: i.origin, Subject: pending.subject, Audience: jwt.ClaimStrings{clientID},
			IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute)),
		},
		Nonce: pending.request.Nonce,
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = i.keyID
	return token.SignedString(i.key)
}

func invalidVerifierRune(r rune) bool {
	return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-._~", r))
}

// Origin returns the HTTPS origin of the Drop control plane (no trailing slash).
func (i *Issuer) Origin() string {
	return i.origin
}
