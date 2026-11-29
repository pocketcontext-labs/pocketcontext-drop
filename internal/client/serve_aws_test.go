package client

import (
	"strings"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
)

func TestServeFakeAWSNeedsLoopback(t *testing.T) {
	dir := t.TempDir()
	a, err := parseArgs([]string{"--fake-aws", dir}, []string{"fake-aws"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, listen := range []string{":80", "0.0.0.0:8100", "10.0.0.5:8100"} {
		if _, err := openServeStores(a, true, listen); err == nil || !strings.Contains(err.Error(), "--fake-aws") {
			t.Fatalf("listen %q: want a --fake-aws refusal, got %v", listen, err)
		}
	}
	for _, listen := range []string{"127.0.0.1:0", "127.0.0.1:8100"} {
		stores, err := openServeStores(a, listen != "127.0.0.1:0", listen)
		if err != nil || stores == nil || !stores.Fake {
			t.Fatalf("listen %q: want fake stores, got %v, %v", listen, stores, err)
		}
	}
	empty, err := parseArgs([]string{"--fake-aws", ""}, []string{"fake-aws"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openServeStores(empty, false, "127.0.0.1:0"); err == nil {
		t.Fatal("an empty --fake-aws directory must be refused")
	}
	none, _ := parseArgs(nil, []string{"fake-aws"}, nil)
	if stores, err := openServeStores(none, false, "127.0.0.1:0"); err != nil || stores != nil {
		t.Fatalf("plain serve without --fake-aws opens nothing, got %v, %v", stores, err)
	}
}

// TestServeServicesHandOverTheWriteSide: serve gives the server the secret
// store as a write-only interface, and checks DROP_APP_DOMAIN.
func TestServeServicesHandOverTheWriteSide(t *testing.T) {
	a, _ := parseArgs([]string{"--fake-aws", t.TempDir()}, []string{"fake-aws"}, nil)
	env := map[string]string{EnvAppDomain: "apps.example.test"}
	s, err := serveServices(a, false, "127.0.0.1:0", func(k string) string { return env[k] })
	if err != nil || s.Secrets == nil || s.SSMPrefix != "/drop" || s.AppDomain != "apps.example.test" {
		t.Fatalf("%+v %v", s, err)
	}
	env[EnvAppDomain] = "Not A Domain"
	if _, err := serveServices(a, false, "127.0.0.1:0", func(k string) string { return env[k] }); err == nil {
		t.Fatal("a malformed DROP_APP_DOMAIN was accepted")
	}
	none, _ := parseArgs(nil, []string{"fake-aws"}, nil)
	if s, err := serveServices(none, false, "127.0.0.1:0", func(string) string { return "" }); err != nil || s.Secrets != nil {
		t.Fatalf("plain serve has no secret store: %+v %v", s, err)
	}
}

func TestBetaNodePoolsAreDisjoint(t *testing.T) {
	env := map[string]string{"DROP_BETA_NODES": "public-node", "DROP_BETA_OWNER_NODES": "private-node"}
	read := func(key string) string { return env[key] }
	s, err := serveServices(&args{}, false, "127.0.0.1:0", read)
	if err != nil || len(s.BetaOwnerNodes) != 1 || s.BetaOwnerNodes[0] != "private-node" || len(s.BetaNodes) != 1 || s.BetaNodes[0] != "public-node" {
		t.Fatalf("unexpected node pools: %v, %v, %v", s.BetaOwnerNodes, s.BetaNodes, err)
	}
	env["DROP_BETA_NODES"] = "private-node"
	if _, err := serveServices(&args{}, false, "127.0.0.1:0", read); err == nil {
		t.Fatal("accepted the same node in both pools")
	}
}

// TestReplicaBarrierConfiguration: DROP_REPLICA_SOCKET turns the durability
// barrier on; without it there is none, and a malformed setting refuses serve.
func TestReplicaBarrierConfiguration(t *testing.T) {
	env := map[string]string{}
	read := func(key string) string { return env[key] }
	if s, err := serveServices(&args{}, false, "127.0.0.1:0", read); err != nil || s.Replica != nil {
		t.Fatalf("unset: %+v %v", s.Replica, err)
	}
	env[EnvReplicaSocket] = "/run/drop-control-litestream/litestream.sock"
	s, err := serveServices(&args{}, false, "127.0.0.1:0", read)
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
		if _, err := serveServices(&args{}, false, "127.0.0.1:0", func(k string) string { return bad[k] }); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
}

// TestServePlatformCredentialKeys: --fake-aws hands the server a fake KMS
// with a default key id and an offline DNS zone; DROP_KMS_KEY_ID is checked;
// plain serve has no KMS.
func TestServePlatformCredentialKeys(t *testing.T) {
	a, _ := parseArgs([]string{"--fake-aws", t.TempDir()}, []string{"fake-aws"}, nil)
	env := map[string]string{}
	read := func(k string) string { return env[k] }
	s, err := serveServices(a, false, "127.0.0.1:0", read)
	if err != nil || s.Keys == nil || s.KMSKeyID != awsx.FakeKeyID || s.NewDNS == nil {
		t.Fatalf("%+v %v", s, err)
	}
	if zone, err := s.NewDNS(strings.Repeat("ab", 16), "token"); err != nil || zone == nil {
		t.Fatalf("fake dns: %v", err)
	}
	env[awsx.EnvKMSKeyID] = "alias/drop-control"
	if s, err := serveServices(a, false, "127.0.0.1:0", read); err != nil || s.KMSKeyID != "alias/drop-control" {
		t.Fatalf("%+v %v", s, err)
	}
	env[awsx.EnvKMSKeyID] = "not a key"
	if _, err := serveServices(a, false, "127.0.0.1:0", read); err == nil {
		t.Fatal("a malformed DROP_KMS_KEY_ID was accepted")
	}
	none, _ := parseArgs(nil, []string{"fake-aws"}, nil)
	if s, err := serveServices(none, false, "127.0.0.1:0", func(string) string { return "" }); err != nil || s.Keys != nil {
		t.Fatalf("plain serve has no KMS: %+v %v", s, err)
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
