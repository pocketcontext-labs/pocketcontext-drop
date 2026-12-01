package guestlogin

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestTokenEndpoint(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const client = "workspace-a"
	const callback = "https://guest.example/"
	issuer, err := New("https://issuer.example", "active", key, []Client{{ID: client, RedirectURI: callback}},
		func(subject, clientID string) bool { return subject == "owner-a" && clientID == client })
	if err != nil {
		t.Fatal(err)
	}
	verifier := strings.Repeat("x", 43)
	digest := sha256.Sum256([]byte(verifier))
	code, err := issuer.Issue(Request{
		ClientID: client, RedirectURI: callback, Nonce: "nonce",
		Challenge: base64.RawURLEncoding.EncodeToString(digest[:]),
	}, "owner-a")
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{
		"grant_type": {"authorization_code"}, "client_id": {client}, "redirect_uri": {callback},
		"code": {code}, "code_verifier": {verifier},
	}.Encode()
	exchange := func(body string, status int) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, TokenPath, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		issuer.ServeToken(w, r)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("exchange status %d, want %d", w.Code, status)
		}
		var response map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	if got := exchange(form+"&code=duplicate", http.StatusBadRequest)["error"]; got != "invalid_request" {
		t.Fatalf("duplicate code parameter: %v", got)
	}
	if result := exchange(form, http.StatusOK); result["id_token"] == nil || result["access_token"] == nil || result["refresh_token"] != nil {
		t.Fatal("invalid token response")
	}
	if got := exchange(form, http.StatusBadRequest)["error"]; got != "invalid_grant" {
		t.Fatalf("redeemed code replay: %v", got)
	}
}
