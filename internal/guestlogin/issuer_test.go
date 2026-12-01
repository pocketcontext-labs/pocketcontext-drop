package guestlogin

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestAuthorizationCode(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const origin = "https://issuer.example"
	const owner = "owner-a"
	const workspace = "workspace-a"
	const callback = "https://guest.example/"
	allowed := true
	issuer, err := New(origin, "active", key, []Client{{ID: workspace, RedirectURI: callback}},
		func(subject, clientID string) bool { return allowed && subject == owner && clientID == workspace })
	if err != nil {
		t.Fatal(err)
	}
	verifier := strings.Repeat("a", 43)
	digest := sha256.Sum256([]byte(verifier))
	request := Request{
		ClientID: workspace, RedirectURI: callback,
		Challenge: base64.RawURLEncoding.EncodeToString(digest[:]), Nonce: "original-nonce",
	}
	if _, err := issuer.Issue(request, "other-account"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("issue for another account: %v", err)
	}
	badRequest := request
	badRequest.RedirectURI += "different"
	if _, err := issuer.Issue(badRequest, owner); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("issue for another redirect: %v", err)
	}
	issue := func() string {
		t.Helper()
		code, err := issuer.Issue(request, owner)
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	for _, attack := range []struct {
		name, client, redirect, verifier string
	}{
		{"another workspace", "workspace-b", callback, verifier},
		{"another redirect", workspace, callback + "different", verifier},
		{"wrong verifier", workspace, callback, strings.Repeat("b", 43)},
	} {
		t.Run(attack.name, func(t *testing.T) {
			code := issue()
			if _, err := issuer.Redeem(attack.client, attack.redirect, code, attack.verifier); !errors.Is(err, ErrInvalidGrant) {
				t.Fatalf("invalid exchange: %v", err)
			}
			if _, err := issuer.Redeem(workspace, callback, code, verifier); !errors.Is(err, ErrInvalidGrant) {
				t.Fatalf("used code: %v", err)
			}
		})
	}
	revoked := issue()
	allowed = false
	if _, err := issuer.Redeem(workspace, callback, revoked, verifier); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("revoked owner: %v", err)
	}
	allowed = true

	expired := issue()
	hash := sha256.Sum256([]byte(expired))
	pending := issuer.codes[hash]
	pending.expires = time.Now().Add(-time.Second)
	issuer.codes[hash] = pending
	if _, err := issuer.Redeem(workspace, callback, expired, verifier); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("expired code: %v", err)
	}

	code := issue()
	var workers sync.WaitGroup
	success := make(chan string, 2)
	for range 2 {
		workers.Go(func() {
			token, err := issuer.Redeem(workspace, callback, code, verifier)
			if err == nil {
				success <- token
			} else if !errors.Is(err, ErrInvalidGrant) {
				t.Errorf("unexpected exchange error: %v", err)
			}
		})
	}
	workers.Wait()
	if len(success) != 1 {
		t.Fatalf("successful exchanges: %d", len(success))
	}
	token, err := jwt.Parse(<-success, func(token *jwt.Token) (any, error) {
		if token.Header["kid"] != "active" {
			t.Errorf("unexpected signing key")
		}
		return &key.PublicKey, nil
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(origin),
		jwt.WithSubject(owner), jwt.WithAudience(workspace), jwt.WithExpirationRequired())
	if err != nil || token.Claims.(jwt.MapClaims)["nonce"] != request.Nonce {
		t.Fatalf("issued ID token has invalid claims: %v", err)
	}
}
