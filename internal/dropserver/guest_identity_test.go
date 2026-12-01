package dropserver_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/guestlogin"
)

func TestGuestIdentityRequiresCurrentWorkspaceOwner(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, token := h.User("workspace-owner@example.test", "developer")
	other, otherToken := h.User("other-owner@example.test", "developer")
	id := deployedApp(t, h, token, "identity-guest", 1)
	workspace := appRecord(t, h, id)
	const hostname = "identity-guest.example.test"
	workspace.Set("hostname", hostname)
	workspace.Set("official_product", "atlas")
	workspace.Set("sign_in_email_enabled", true)
	if err := h.App.Save(workspace); err != nil {
		t.Fatal(err)
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	callback := "https://" + hostname + "/"
	issuer, err := dropserver.NewGuestIdentityIssuer(h.App, "https://issuer.example.test", "active", key)
	if err != nil {
		t.Fatal(err)
	}
	verifier := strings.Repeat("x", 43)
	digest := sha256.Sum256([]byte(verifier))
	request := guestlogin.Request{
		ClientID: id, RedirectURI: callback, Nonce: "nonce",
		Challenge: base64.RawURLEncoding.EncodeToString(digest[:]),
	}
	for _, subject := range []string{other.Id, h.Owner().Id} {
		if _, err := issuer.Issue(request, subject); !errors.Is(err, guestlogin.ErrInvalidRequest) {
			t.Fatalf("issued a code to a non-owner: %v", err)
		}
	}
	dropserver.SetServices(h.App, dropserver.Services{GuestIdentity: issuer, AppDomain: "example.test"})
	input := map[string]any{
		"client_id": id, "redirect_uri": callback, "code_challenge": request.Challenge, "nonce": request.Nonce,
	}
	wantError(t, h.Op(otherToken, "identity.authorize", input), 404, dropapi.CodeNotFound)
	wantError(t, h.Op(h.Token(h.Owner()), "identity.authorize", input), 403, dropapi.CodeForbidden)
	issue := func() string {
		t.Helper()
		return h.MustOp(token, "identity.authorize", input)["code"].(string)
	}
	code := issue()
	if _, err := issuer.Redeem(id, callback, code, verifier); err != nil {
		t.Fatal(err)
	}
	invalid := map[string]any{
		"client_id": id, "redirect_uri": "https://different.example.test/",
		"code_challenge": request.Challenge, "nonce": request.Nonce,
	}
	wantError(t, h.Op(token, "identity.authorize", invalid), 404, dropapi.CodeNotFound)
	code = issue()
	workspace.Set("hostname", "new-identity-guest.example.test")
	if err := h.App.Save(workspace); err != nil {
		t.Fatal(err)
	}
	if _, err := issuer.Redeem(id, callback, code, verifier); !errors.Is(err, guestlogin.ErrInvalidGrant) {
		t.Fatalf("redeemed a code after workspace hostname changed: %v", err)
	}
	workspace.Set("hostname", hostname)
	if err := h.App.Save(workspace); err != nil {
		t.Fatal(err)
	}
	code = issue()
	workspace.Set("archived", true)
	if err := h.App.Save(workspace); err != nil {
		t.Fatal(err)
	}
	if _, err := issuer.Redeem(id, callback, code, verifier); !errors.Is(err, guestlogin.ErrInvalidGrant) {
		t.Fatalf("redeemed a code after workspace archive: %v", err)
	}
}
