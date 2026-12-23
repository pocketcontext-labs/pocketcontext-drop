package client

import (
	"strings"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func TestServeFakeAWSNeedsLoopback(t *testing.T) {
	dir := t.TempDir()
	a, err := parseArgs([]string{"--fake-aws", dir}, []string{"fake-aws"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	noenv := func(string) string { return "" }
	for _, listen := range []string{":80", "0.0.0.0:8100", "10.0.0.5:8100"} {
		if _, err := openServeStores(a, listen, noenv); err == nil || !strings.Contains(err.Error(), "--fake-aws") {
			t.Fatalf("listen %q: want a --fake-aws refusal, got %v", listen, err)
		}
	}
	for _, listen := range []string{"127.0.0.1:0", "127.0.0.1:8100"} {
		stores, err := openServeStores(a, listen, noenv)
		if err != nil || stores == nil || !stores.Fake {
			t.Fatalf("listen %q: want fake stores, got %v, %v", listen, stores, err)
		}
	}
	empty, err := parseArgs([]string{"--fake-aws", ""}, []string{"fake-aws"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openServeStores(empty, "127.0.0.1:0", noenv); err == nil {
		t.Fatal("an empty --fake-aws directory must be refused")
	}
}

// TestServeServicesHandOverTheWriteSide: serve gives the server the secret
// store as a write-only interface, and checks DROP_APP_DOMAIN.
func TestServeServicesHandOverTheWriteSide(t *testing.T) {
	a, _ := parseArgs([]string{"--fake-aws", t.TempDir()}, []string{"fake-aws"}, nil)
	env := map[string]string{EnvAppDomain: "apps.example.test"}
	s, err := serveServices(a, "127.0.0.1:0", func(k string) string { return env[k] })
	if err != nil || s.Secrets == nil || s.SSMPrefix != "/drop" || s.AppDomain != "apps.example.test" {
		t.Fatalf("%+v %v", s, err)
	}
	env[EnvAppDomain] = "Not A Domain"
	if _, err := serveServices(a, "127.0.0.1:0", func(k string) string { return env[k] }); err == nil {
		t.Fatal("a malformed DROP_APP_DOMAIN was accepted")
	}
}

// TestReplicaBarrierConfiguration: DROP_REPLICA_SOCKET turns the durability
// barrier on; without it there is none, and a malformed setting refuses serve.
func TestReplicaBarrierConfiguration(t *testing.T) {
	a, _ := parseArgs([]string{"--fake-aws", t.TempDir()}, []string{"fake-aws"}, nil)
	env := map[string]string{}
	read := func(key string) string { return env[key] }
	if s, err := serveServices(a, "127.0.0.1:0", read); err != nil || s.Replica != nil {
		t.Fatalf("unset: %+v %v", s.Replica, err)
	}
	env[EnvReplicaSocket] = "/run/drop-control-litestream/litestream.sock"
	s, err := serveServices(a, "127.0.0.1:0", read)
	if err != nil || s.Replica == nil {
		t.Fatalf("set: %v", err)
	}
	if b, err := replicaBarrier(read); err != nil || b.Timeout() != 5*time.Second {
		t.Fatalf("default timeout: %v", err)
	}
	env[EnvReplicaTimeout] = "2s"
	if b, err := replicaBarrier(read); err != nil || b.Timeout() != 2*time.Second {
		t.Fatalf("timeout: %v", err)
	}
	env[EnvControlLiveDB] = "/var/lib/drop/.cache/live/data.db"
	b, err := replicaBarrier(read)
	if err != nil {
		t.Fatal(err)
	}
	if b.BindPath("/elsewhere/live/data.db") == nil {
		t.Fatal("a working database other than DROP_CONTROL_LIVE_DB was accepted")
	}
	for _, bad := range []map[string]string{
		{EnvReplicaSocket: "relative.sock"},
		{EnvReplicaSocket: "/run/x.sock", EnvReplicaTimeout: "500ms"},
		{EnvReplicaSocket: "/run/x.sock", EnvReplicaTimeout: "2m"},
		{EnvReplicaSocket: "/run/x.sock", EnvReplicaTimeout: "soon"},
		{EnvReplicaSocket: "/run/x.sock", EnvControlLiveDB: "data.db"},
		{EnvReplicaTimeout: "5s"},
	} {
		if _, err := serveServices(a, "127.0.0.1:0", func(k string) string { return bad[k] }); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
}

// TestServePlatformCredentialKeys: --fake-aws hands the server a fake KMS
// with a default key id and an offline DNS zone; DROP_KMS_KEY_ID is checked.
func TestServePlatformCredentialKeys(t *testing.T) {
	a, _ := parseArgs([]string{"--fake-aws", t.TempDir()}, []string{"fake-aws"}, nil)
	env := map[string]string{}
	read := func(k string) string { return env[k] }
	s, err := serveServices(a, "127.0.0.1:0", read)
	if err != nil || s.Keys == nil || s.KMSKeyID != awsx.FakeKeyID || s.NewDNS == nil {
		t.Fatalf("%+v %v", s, err)
	}
	if zone, err := s.NewDNS(strings.Repeat("ab", 16), "token"); err != nil || zone == nil {
		t.Fatalf("fake dns: %v", err)
	}
	env[awsx.EnvKMSKeyID] = "alias/drop-control"
	if s, err := serveServices(a, "127.0.0.1:0", read); err != nil || s.KMSKeyID != "alias/drop-control" {
		t.Fatalf("%+v %v", s, err)
	}
	env[awsx.EnvKMSKeyID] = "not a key"
	if _, err := serveServices(a, "127.0.0.1:0", read); err == nil {
		t.Fatal("a malformed DROP_KMS_KEY_ID was accepted")
	}
}

// TestHostedConfigWithoutSMTP: core reads the environment as before when any
// DROP_SMTP_* is set; with none, Drop starts with SMTP off for the stored
// smtp credential.
func TestHostedConfigWithoutSMTP(t *testing.T) {
	env := map[string]string{"DROP_OWNER_EMAIL": "owner@example.test", "DROP_OWNER_ID": "abc"}
	read := func(k string) string { return env[k] }
	c := hostedConfigWithoutSMTP(read)
	if c == nil || c.OwnerEmail != "owner@example.test" || c.OwnerID != "abc" || c.SMTP.Enabled || c.From != "" {
		t.Fatalf("%+v", c)
	}
	env["DROP_SMTP_TLS"] = "tls"
	if hostedConfigWithoutSMTP(read) != nil {
		t.Fatal("an SMTP variable did not leave the configuration to core")
	}
	delete(env, "DROP_SMTP_TLS")
	env["DROP_OWNER_EMAIL"] = "Owner <owner@example.test>"
	if hostedConfigWithoutSMTP(read) != nil {
		t.Fatal("a malformed owner address was not left to core's refusal")
	}
}

func TestServeEnterpriseDemoConfig(t *testing.T) {
	a, _ := parseArgs([]string{"--fake-aws", t.TempDir()}, []string{"fake-aws"}, nil)
	// Default: standard edition, prepaid billing.
	if s, err := serveServices(a, "127.0.0.1:0", func(string) string { return "" }); err != nil || s.Edition != dropapi.EditionStandard || s.BillingMode != dropapi.BillingModePrepaid || s.EnterpriseDemo.Enabled {
		t.Fatalf("default: edition=%q billing=%q demo=%+v err=%v", s.Edition, s.BillingMode, s.EnterpriseDemo, err)
	}
	// Enterprise Demo edition.
	env := map[string]string{
		"DROP_EDITION":                "enterprise_demo",
		"DROP_ENTERPRISE_JIT_DOMAINS": "Zalando.DE, zalando.com, zalando.de",
		"DROP_ENTERPRISE_APP_LIMIT":   "30",
		"DROP_ENTERPRISE_ORG_NAME":    "Zalando",
	}
	s, err := serveServices(a, "127.0.0.1:0", func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("valid enterprise_demo env: %v", err)
	}
	if s.Edition != dropapi.EditionEnterpriseDemo ||
		!s.EnterpriseDemo.Enabled ||
		s.BillingMode != dropapi.BillingModeMetered ||
		len(s.EnterpriseDemo.JITDomains) != 2 ||
		s.EnterpriseDemo.JITDomains[0] != "zalando.de" ||
		s.EnterpriseDemo.JITDomains[1] != "zalando.com" ||
		s.EnterpriseDemo.AppLimit != 30 ||
		s.EnterpriseDemo.OrgName != "Zalando" {
		t.Fatalf("unexpected enterprise_demo config: %+v (edition=%q billing_mode=%q)", s.EnterpriseDemo, s.Edition, s.BillingMode)
	}
	// Production Enterprise edition (post-contract: metered, no demo switcher).
	entEnv := map[string]string{
		"DROP_EDITION":                "enterprise",
		"DROP_ENTERPRISE_ORG_NAME":    "Zalando",
		"DROP_ENTERPRISE_JIT_DOMAINS": "zalando.de",
	}
	sEnt, err := serveServices(a, "127.0.0.1:0", func(k string) string { return entEnv[k] })
	if err != nil {
		t.Fatalf("valid enterprise env: %v", err)
	}
	if sEnt.Edition != dropapi.EditionEnterprise ||
		sEnt.BillingMode != dropapi.BillingModeMetered ||
		sEnt.EnterpriseDemo.Enabled ||
		sEnt.EnterpriseDemo.OrgName != "Zalando" ||
		len(sEnt.EnterpriseDemo.JITDomains) != 1 {
		t.Fatalf("unexpected enterprise config: %+v (edition=%q billing_mode=%q)", sEnt.EnterpriseDemo, sEnt.Edition, sEnt.BillingMode)
	}
	// Standalone metered billing override on standard edition.
	sMetered, err := serveServices(a, "127.0.0.1:0", func(k string) string {
		if k == "DROP_BILLING_MODE" {
			return "metered"
		}
		return ""
	})
	if err != nil || sMetered.BillingMode != dropapi.BillingModeMetered || sMetered.EnterpriseDemo.Enabled {
		t.Fatalf("standalone metered mode = %+v, err=%v", sMetered, err)
	}
	// Fail-closed invalid configurations.
	for _, bad := range []map[string]string{
		{"DROP_EDITION": "sandbox"},
		{"DROP_BILLING_MODE": "chargeback"},
		{"DROP_EDITION": "enterprise_demo"},
		{"DROP_ENTERPRISE_JIT_DOMAINS": "zalando.de"},
		{"DROP_ENTERPRISE_ORG_NAME": "Zalando"},
		{"DROP_EDITION": "enterprise_demo", "DROP_ENTERPRISE_JIT_DOMAINS": "@zalando.de"},
		{"DROP_EDITION": "enterprise_demo", "DROP_ENTERPRISE_JIT_DOMAINS": "*.zalando.de"},
		{"DROP_EDITION": "enterprise_demo", "DROP_ENTERPRISE_JIT_DOMAINS": "localhost"},
		{"DROP_EDITION": "enterprise_demo", "DROP_ENTERPRISE_JIT_DOMAINS": "zalando.de", "DROP_ENTERPRISE_APP_LIMIT": "0"},
		{"DROP_EDITION": "enterprise_demo", "DROP_ENTERPRISE_JIT_DOMAINS": "zalando.de", "DROP_ENTERPRISE_ORG_NAME": "Bad\nOrg"},
	} {
		if _, err := serveServices(a, "127.0.0.1:0", func(k string) string { return bad[k] }); err == nil {
			t.Fatalf("accepted invalid edition env %v", bad)
		}
	}
}

func TestReplicaBucketEnvAndLocalBackupPresign(t *testing.T) {
	a := &args{flags: map[string]string{"fake-aws": t.TempDir()}}

	// Primary DROP_REPLICA_BUCKET wins over legacy DROP_CREW_REPLICA_BUCKET.
	s, err := serveServices(a, "127.0.0.1:0", func(k string) string {
		switch k {
		case EnvReplicaBucket:
			return "primary-replicas"
		case EnvLegacyCrewReplicaBucket:
			return "legacy-replicas"
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatalf("primary replica bucket: %v", err)
	}
	if s.ReplicaBucket != "primary-replicas" {
		t.Fatalf("ReplicaBucket = %q, want primary-replicas", s.ReplicaBucket)
	}
	if !s.LocalBackupPresignOnly {
		t.Fatalf("expected --fake-aws to set LocalBackupPresignOnly=true")
	}

	// Legacy DROP_CREW_REPLICA_BUCKET still works as fallback when DROP_REPLICA_BUCKET is unset.
	sLegacy, err := serveServices(a, "127.0.0.1:0", func(k string) string {
		if k == EnvLegacyCrewReplicaBucket {
			return "legacy-replicas"
		}
		return ""
	})
	if err != nil {
		t.Fatalf("legacy replica bucket: %v", err)
	}
	if sLegacy.ReplicaBucket != "legacy-replicas" {
		t.Fatalf("legacy fallback ReplicaBucket = %q, want legacy-replicas", sLegacy.ReplicaBucket)
	}
}
