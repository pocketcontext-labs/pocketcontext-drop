package dropserver

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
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
