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
	dropserver.SetServices(h.App, dropserver.Services{GuestIdentity: issuer, AppDomain: "example.test"})
	input := map[string]any{
		"client_id": id, "redirect_uri": callback, "code_challenge": request.Challenge, "nonce": request.Nonce,
	}
	// Without identity_login_v1 in the release manifest, even an atlas app is rejected (no legacy fallback).
	wantError(t, h.Op(token, "identity.authorize", input), 404, dropapi.CodeNotFound)

	rel, err := h.App.FindRecordById("releases", workspace.GetString("current_release"))
	if err != nil {
		t.Fatal(err)
	}
	rel.Set("private_manifest", `{"schema":"drop.manifest/v1","app":"atlas","version":"0.26.0","http_port":8080,"hook_port":0,"health":"tcp","hooks":[],"requires":["persistent_volume"],"optional":["identity_login_v1"],"minimum":{"memory_mib":256,"cpu_quarters":1,"disk_mib":1024}}`)
	if err := h.App.Save(rel); err != nil {
		t.Fatal(err)
	}

	for _, subject := range []string{other.Id, h.Owner().Id} {
		if _, err := issuer.Issue(request, subject); !errors.Is(err, guestlogin.ErrInvalidRequest) {
			t.Fatalf("issued a code to a non-owner: %v", err)
		}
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

func TestManifestDrivenGuestIdentityForCustomAppAndEnvProtection(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, token := h.User("dev-identity@example.test", "developer")
	_, otherToken := h.User("other-dev@example.test", "developer")
	id := deployedApp(t, h, token, "dev-identity", 1)
	workspace := appRecord(t, h, id)
	const hostname = "dev-identity.example.test"
	workspace.Set("hostname", hostname)
	workspace.Set("developer_private", true)
	workspace.Set("sign_in_email_enabled", false)
	if err := h.App.Save(workspace); err != nil {
		t.Fatal(err)
	}
	rel, err := h.App.FindRecordById("releases", workspace.GetString("current_release"))
	if err != nil {
		t.Fatal(err)
	}
	rel.Set("private_manifest", `{"schema":"drop.manifest/v1","app":"dev-identity","version":"1.0.0","http_port":8080,"hook_port":0,"health":"tcp","hooks":[],"requires":["persistent_volume"],"optional":["identity_login_v1"],"minimum":{"memory_mib":256,"cpu_quarters":1,"disk_mib":1024}}`)
	if err := h.App.Save(rel); err != nil {
		t.Fatal(err)
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := dropserver.NewGuestIdentityIssuer(h.App, "https://issuer.example.test", "active", key)
	if err != nil {
		t.Fatal(err)
	}
	dropserver.SetServices(h.App, dropserver.Services{GuestIdentity: issuer, AppDomain: "example.test"})

	// Non-Crew/non-Atlas custom developer app declaring identity_login_v1 authorizes its owner.
	callback := "https://" + hostname + "/"
	verifier := strings.Repeat("y", 43)
	digest := sha256.Sum256([]byte(verifier))
	input := map[string]any{
		"client_id": id, "redirect_uri": callback,
		"code_challenge": base64.RawURLEncoding.EncodeToString(digest[:]), "nonce": "n2",
	}
	wantError(t, h.Op(otherToken, "identity.authorize", input), 404, dropapi.CodeNotFound)
	code := h.MustOp(token, "identity.authorize", input)["code"].(string)
	if _, err := issuer.Redeem(id, callback, code, verifier); err != nil {
		t.Fatalf("redeem custom app code: %v", err)
	}

	// Users cannot spoof or remove POCKETCONTEXT_IDENTITY_LOGIN via app.set or secret.set.
	wantError(t, h.Op(token, "app.set", map[string]any{
		"app": id, "env": map[string]any{"set": map[string]string{"POCKETCONTEXT_IDENTITY_LOGIN": "{}"}},
	}), 400, dropapi.CodeInvalidInput)
	wantError(t, h.Op(token, "app.set", map[string]any{
		"app": id, "env": map[string]any{"unset": []string{"POCKETCONTEXT_IDENTITY_LOGIN"}},
	}), 400, dropapi.CodeInvalidInput)
	wantError(t, h.Op(token, "secret.set", map[string]any{
		"app": id, "name": "POCKETCONTEXT_IDENTITY_LOGIN", "value": "spoof",
	}), 400, dropapi.CodeInvalidInput)
}
