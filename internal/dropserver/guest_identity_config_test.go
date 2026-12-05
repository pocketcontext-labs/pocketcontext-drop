package dropserver

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func TestGuestIdentityConfigurationFollowsRegistration(t *testing.T) {
	app := core.NewBaseApp(core.BaseAppConfig{DataDir: t.TempDir()})
	collection := core.NewBaseCollection("apps")
	collection.Fields.Add(
		&core.TextField{Name: "hostname"},
		&core.TextField{Name: "owner"},
		&core.TextField{Name: "official_product"},
		&core.BoolField{Name: "sign_in_email_enabled"},
		&core.JSONField{Name: "env"},
	)
	record := core.NewRecord(collection)
	record.Id = "app000000000001"
	record.Set("owner", "owner0000000001")
	record.Set("hostname", "guest.example.test")
	record.Set("official_product", "atlas")
	record.Set("sign_in_email_enabled", true)
	record.Set("env", map[string]string{"PORT": "8080"})
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := NewGuestIdentityIssuer(app, "https://issuer.example.test", "active", key)
	if err != nil {
		t.Fatal(err)
	}
	SetServices(app, Services{GuestIdentity: issuer, AppDomain: "example.test"})

	checkChange := func(want bool) {
		t.Helper()
		got, err := applyGuestIdentityConfiguration(app, record, "0.25.0-drop.5")
		if got != want || err != nil {
			t.Fatalf("configuration changed=%t, want %t: %v", got, want, err)
		}
	}
	const name = "POCKETCONTEXT_IDENTITY_LOGIN"
	checkChange(true)
	env := appEnv(record)
	var config map[string]string
	if err := json.Unmarshal([]byte(env[name]), &config); err != nil {
		t.Fatal(err)
	}
	if env["PORT"] != "8080" || config["subject"] != record.GetString("owner") ||
		config["issuer"] != "https://issuer.example.test" || config["public_key"] == "" || config["private_key"] != "" {
		t.Fatal("unexpected guest configuration")
	}
	checkChange(false)
	SetServices(app, Services{})
	checkChange(true)
	if env := appEnv(record); len(env) != 1 || env["PORT"] != "8080" {
		t.Fatal("disabling sign-in did not restore the original environment")
	}
	checkChange(false)
}

func TestSupportsGuestIdentityVersions(t *testing.T) {
	cases := []struct {
		product, version string
		want             bool
	}{
		{"crew", "0.45.4-drop.8", false},
		{"crew", "0.45.4-drop.9", true},
		{"crew", "0.45.4-drop.17", true},
		{"crew", "0.45.4", false},
		{"crew", "0.45.3", false},
		{"crew", "0.45.5", true},
		{"crew", "0.46.0", true},
		{"crew", "0.46.0-rc.1", true},
		{"crew", "1.0.0", true},
		{"crew", "v0.46.0", false},
		{"crew", "bad", false},
		{"atlas", "0.25.0-drop.2", false},
		{"atlas", "0.25.0-drop.3", true},
		{"atlas", "0.25.0-drop.5", true},
		{"atlas", "0.25.0", false},
		{"atlas", "0.24.9", false},
		{"atlas", "0.25.1", true},
		{"atlas", "0.26.0", true},
		{"other", "1.0.0", false},
	}
	for _, tc := range cases {
		if got := supportsGuestIdentity(tc.product, tc.version); got != tc.want {
			t.Errorf("supportsGuestIdentity(%q, %q) = %t, want %t", tc.product, tc.version, got, tc.want)
		}
	}
}

func TestManifestIdentityLoginV1(t *testing.T) {
	rawOpt := []byte(`{"schema":"drop.manifest/v1","app":"customapp","version":"1.0.0","http_port":8080,"hook_port":0,"health":"tcp","hooks":[],"requires":["persistent_volume"],"optional":["identity_login_v1"],"minimum":{"memory_mib":256,"cpu_quarters":1,"disk_mib":1024}}`)
	mOpt, err := parseAppManifest(rawOpt)
	if err != nil {
		t.Fatalf("parseAppManifest optional identity_login_v1: %v", err)
	}
	if !manifestDeclaresGuestIdentity(mOpt) || manifestRequiresGuestIdentity(mOpt) {
		t.Fatalf("unexpected declaration flags for optional: declares=%t requires=%t", manifestDeclaresGuestIdentity(mOpt), manifestRequiresGuestIdentity(mOpt))
	}
	rawReq := []byte(`{"schema":"drop.manifest/v1","app":"customapp","version":"1.0.0","http_port":8080,"hook_port":0,"health":"tcp","hooks":[],"requires":["persistent_volume","identity_login_v1"],"optional":[],"minimum":{"memory_mib":256,"cpu_quarters":1,"disk_mib":1024}}`)
	mReq, err := parseAppManifest(rawReq)
	if err != nil {
		t.Fatalf("parseAppManifest required identity_login_v1: %v", err)
	}
	if !manifestDeclaresGuestIdentity(mReq) || !manifestRequiresGuestIdentity(mReq) {
		t.Fatalf("unexpected declaration flags for required: declares=%t requires=%t", manifestDeclaresGuestIdentity(mReq), manifestRequiresGuestIdentity(mReq))
	}

	app := core.NewBaseApp(core.BaseAppConfig{DataDir: t.TempDir()})
	collection := core.NewBaseCollection("apps")
	collection.Fields.Add(
		&core.TextField{Name: "hostname"},
		&core.TextField{Name: "owner"},
		&core.TextField{Name: "official_product"},
		&core.BoolField{Name: "sign_in_email_enabled"},
		&core.JSONField{Name: "env"},
	)
	record := core.NewRecord(collection)
	record.Id = "app000000000002"
	record.Set("owner", "owner0000000002")
	record.Set("hostname", "dev-custom.example.test")
	// Non-Crew/non-Atlas product with sign_in_email_enabled=false still gets identity_login_v1.
	record.Set("official_product", "")
	record.Set("sign_in_email_enabled", false)
	record.Set("env", map[string]string{"PORT": "8080"})

	// Required identity_login_v1 fails when issuer is absent; optional simply omits config.
	SetServices(app, Services{AppDomain: "example.test"})
	if _, err := applyGuestIdentityForManifest(app, record, &mReq, "1.0.0"); err == nil {
		t.Fatal("expected error when identity_login_v1 is required and issuer is unconfigured")
	}
	if changed, err := applyGuestIdentityForManifest(app, record, &mOpt, "1.0.0"); err != nil || changed {
		t.Fatalf("optional without issuer: changed=%t err=%v", changed, err)
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := NewGuestIdentityIssuer(app, "https://issuer.example.test", "active", key)
	if err != nil {
		t.Fatal(err)
	}
	SetServices(app, Services{GuestIdentity: issuer, AppDomain: "example.test"})

	changed, err := applyGuestIdentityForManifest(app, record, &mOpt, "1.0.0")
	if err != nil || !changed {
		t.Fatalf("expected identity_login_v1 injection: changed=%t err=%v", changed, err)
	}
	if appEnv(record)[guestIdentityEnvName] == "" {
		t.Fatal("expected POCKETCONTEXT_IDENTITY_LOGIN to be set")
	}
	// Switching to a manifest without identity_login_v1 removes it cleanly.
	noIdentity := dropapi.AppManifest{Schema: "drop.manifest/v1", App: "customapp", Version: "1.0.1"}
	changed, err = applyGuestIdentityForManifest(app, record, &noIdentity, "1.0.1")
	if err != nil || !changed {
		t.Fatalf("expected identity removal: changed=%t err=%v", changed, err)
	}
	if _, present := appEnv(record)[guestIdentityEnvName]; present {
		t.Fatal("expected POCKETCONTEXT_IDENTITY_LOGIN to be removed")
	}
}
