// Package guestlogin issues OIDC ID tokens for explicitly registered workspaces.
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

// Client binds a workspace to one exact callback.
type Client struct {
	ID          string `json:"id"`
	RedirectURI string `json:"redirect_uri"`
}

// Request carries the security parameters for a browser authorization.
type Request struct {
	ClientID    string
	RedirectURI string
	Challenge   string
	Nonce       string
}

// Eligible checks the current Drop account and workspace ownership. It must
// reject suspended accounts and unavailable workspaces.
type Eligible func(subject, clientID string) bool

type grant struct {
	request Request
	subject string
	expires time.Time
}

// Issuer stores short-lived pending codes in memory. Restarting invalidates them.
type Issuer struct {
	origin   string
	keyID    string
	key      *rsa.PrivateKey
	clients  map[string]string
	eligible Eligible

	mu    sync.Mutex
	codes map[[sha256.Size]byte]grant
}

func New(origin, keyID string, key *rsa.PrivateKey, clients []Client, eligible Eligible) (*Issuer, error) {
	u := httpsURL(origin)
	if u == nil || u.Path != "" || keyID == "" || key == nil || key.N == nil ||
		key.N.BitLen() < 2048 || key.Validate() != nil || len(clients) == 0 || eligible == nil {
		return nil, errors.New("invalid workspace identity issuer configuration")
	}
	configured := make(map[string]string, len(clients))
	for _, client := range clients {
		callback := httpsURL(client.RedirectURI)
		if client.ID == "" || configured[client.ID] != "" || callback == nil || callback.Host == u.Host {
			return nil, errors.New("invalid workspace identity client configuration")
		}
		configured[client.ID] = client.RedirectURI
	}
	return &Issuer{
		origin: origin, keyID: keyID, key: key, clients: configured, eligible: eligible,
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

// Validate checks a request before showing its authorization page.
func (i *Issuer) Validate(request Request) error {
	challenge, err := base64.RawURLEncoding.Strict().DecodeString(request.Challenge)
	if i.clients[request.ClientID] == "" || i.clients[request.ClientID] != request.RedirectURI ||
		len(request.Challenge) != 43 || err != nil || len(challenge) != sha256.Size ||
		request.Nonce == "" || len(request.Nonce) > 256 {
		return ErrInvalidRequest
	}
	return nil
}

// Issue creates a code for the account already authenticated by Drop.
func (i *Issuer) Issue(request Request, subject string) (string, error) {
	if i.Validate(request) != nil || subject == "" || !i.eligible(subject, request.ClientID) {
		return "", ErrInvalidRequest
	}
	now := time.Now()
	var random [32]byte
	rand.Read(random[:])
	code := base64.RawURLEncoding.EncodeToString(random[:])
	hash := sha256.Sum256([]byte(code))

	i.mu.Lock()
	defer i.mu.Unlock()
	for key, existing := range i.codes {
		if !now.Before(existing.expires) {
			delete(i.codes, key)
		}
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
		!i.eligible(pending.subject, clientID) {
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
