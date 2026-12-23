package dropserver_test

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

const validCrewManifest = `{"schema":"drop.manifest/v1","app":"crew","version":"0.45.4-drop.4","http_port":8080,"hook_port":8081,"health":"tcp","hooks":["suspend","resume","terminate"],"requires":["persistent_volume","s3_replica","verified_owner_email","sign_in_email"],"minimum":{"memory_mib":512,"cpu_quarters":4,"disk_mib":1024}}`

func stageOfficialManifest(t *testing.T, h *droptest.Hosted, ln net.Listener, admin, product, version string, body []byte, manifest json.RawMessage) string {
	t.Helper()
	digest := sha(body)
	path := h.MustOp(admin, "catalog.upload", map[string]any{
		"product":    product,
		"version":    version,
		"commit_url": "https://github.com/example/" + product + "/commit/" + digest[:40],
	})["path"].(string)
	ch := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			ch <- err
			return
		}
		defer c.Close()
		reader := bufio.NewReader(c)
		if _, err = reader.ReadString('\n'); err == nil {
			_, err = io.CopyN(io.Discard, reader, int64(len(body)))
		}
		if err == nil {
			err = json.NewEncoder(c).Encode(map[string]any{"outcome": "success", "manifest": manifest})
		}
		ch <- err
	}()
	res := h.Upload(path, body)
	if err := <-ch; err != nil {
		t.Fatal(err)
	}
	if res.Code != http.StatusOK {
		t.Fatalf("catalog.upload PUT: %d %s", res.Code, res.Body)
	}
	return digest
}

func TestCatalogRevocationAndPlacementHeadroom(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "probe.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: sock})
	admin := h.Token(h.Owner())
	_, alice := h.User("alice@example.test", "developer")
	_, bob := h.User("bob@example.test", "developer")
	_, plainUser := h.User("plain@example.test", "user")
	body := droptest.ELF(4096, 7)
	digest := sha(body)
	ref := map[string]any{"sha256": digest}
	for _, op := range []string{"catalog.approve", "catalog.revoke"} {
		wantError(t, h.Op(alice, op, ref), 403, dropapi.CodeForbidden)
	}
	wantError(t, h.Op(admin, "catalog.approve", map[string]any{"sha256": "not-a-digest"}), 400, dropapi.CodeInvalidInput)

	stageOfficialManifest(t, h, ln, admin, "crew", "0.45.4-drop.4", body, json.RawMessage(validCrewManifest))
	h.MustOp(admin, "catalog.publish", ref)

	wantError(t, h.Op(plainUser, "catalog.install", map[string]any{"product": "crew", "name": "User Sized", "multiplier": 2}), 403, dropapi.CodeForbidden)
	for _, bad := range []any{-1, 0, 9, 12, 4.5} {
		wantError(t, h.Op(alice, "catalog.install", map[string]any{"product": "crew", "name": "Bad", "multiplier": bad}), 400, dropapi.CodeInvalidInput)
	}
	// Exhausting the overdraft limit blocks deploying required-S3 apps; topping up restores eligibility.
	aliceUser, err := h.App.FindAuthRecordByEmail("users", "alice@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if r := h.Op(admin, "billing.adjust", map[string]any{"account": aliceUser.Id, "target_microcredits": -50_000_000}, "exhaust-alice"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	wantError(t, h.Op(alice, "catalog.install", map[string]any{"product": "crew", "name": "Unpaid", "multiplier": 1}), 409, "storage_credits_required")
	for i, user := range []string{alice, bob} {
		if result := h.Op(user, "billing.buy", map[string]any{}, "storage-pack-"+string(rune('a'+i))); result.Status != 200 {
			t.Fatal(result.Raw)
		}
	}

	installArgs := map[string]any{"product": "crew", "name": "Alice Crew", "multiplier": 5}
	wantError(t, h.Op(alice, "catalog.install", installArgs), 409, "no_capacity")

	// Owner-only pool nodes do not accept non-owner apps.
	ownerNode := h.MustOp(admin, "node.create", map[string]any{"name": "owner-node", "host_id": "owner-node"})
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "owner-node", "pool": "owner"})
	_, ownerNodeToken := h.NodeLogin("owner-node", ownerNode["password"].(string))
	ownerReport := reportOf("owner-node")
	ownerReport["nibrunner"].(map[string]any)["versions"].(map[string]any)["cpuQuarterQuota"] = true
	if code, r := report(t, h, ownerNodeToken, ownerReport); code != http.StatusOK {
		t.Fatal(code, r)
	}
	wantError(t, h.Op(alice, "catalog.install", installArgs), 409, "no_capacity")

	// Fractional multiplier (5) needs cpuQuarterQuota capability.
	node := h.MustOp(admin, "node.create", map[string]any{"name": "shared-node", "host_id": hostA})
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "shared-node", "pool": "shared"})
	_, token := h.NodeLogin("shared-node", node["password"].(string))
	if code, r := report(t, h, token, reportOf(hostA)); code != http.StatusOK {
		t.Fatal(code, r)
	}
	wantError(t, h.Op(alice, "catalog.install", installArgs), 409, "no_capacity")

	ready := reportOf(hostA)
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)["cpuQuarterQuota"] = true
	if code, r := report(t, h, token, ready); code != http.StatusOK {
		t.Fatal(code, r)
	}

	// The earlier busy node is still eligible, but its observed RAM peak
	// leaves less room than the second node.
	_, _, anotherToken := h.Node("another-node", hostB)
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "another-node", "pool": "shared"})
	reportMemory := func(host, token string, used int, at time.Time) {
		t.Helper()
		doc := reportOf(host)
		nib := doc["nibrunner"].(map[string]any)
		nib["reportedAt"] = at.Format(time.RFC3339Nano)
		if host == hostB {
			nib["allocatable"].(map[string]any)["memoryMib"] = 3500
		}
		nib["guestMemory"] = map[string]any{"at": at.Unix(), "used_mib": used, "running_vms": 2}
		nib["versions"].(map[string]any)["cpuQuarterQuota"] = true
		if code, r := report(t, h, token, doc); code != http.StatusOK {
			t.Fatal(code, r)
		}
	}
	now := time.Now().UTC()
	reportMemory(hostA, token, 8000, now.Add(-30*time.Second))
	reportMemory(hostA, token, 300, now.Add(-15*time.Second))
	reportMemory(hostB, anotherToken, 2000, now.Add(-15*time.Second))

	installed := h.Op(alice, "catalog.install", installArgs, "install-1")
	if installed.Status != 200 {
		t.Fatal(installed.Raw)
	}
	a := appOf(t, installed.Result)
	if a["product"] != "crew" || a["target_sha256"] != digest || num(a["vcpu"]) != 2 || num(a["memory_mib"]) != 1280 || num(a["disk_mib"]) != 10240 {
		t.Fatal(a)
	}
	app := a["id"].(string)
	if other := h.Op(alice, "catalog.install", installArgs, "install-1"); other.Status != 200 || appOf(t, other.Result)["id"] != app {
		t.Fatal(other.Raw)
	}
	if d, _ := desired(t, h, anotherToken); len(d.Apps) != 1 {
		t.Fatalf("node with more headroom did not receive the deployment: %+v", d.Apps)
	}
	if appRecord(t, h, app).GetDateTime("first_placed_at").IsZero() {
		t.Fatal("placement did not lock disk")
	}

	// Revoking the digest stops running apps and blocks new installs.
	h.MustOp(admin, "catalog.revoke", ref)
	wantError(t, h.Op(bob, "catalog.install", map[string]any{"product": "crew", "name": "Revoked", "multiplier": 1}), 409, "unsupported_binary")
	if appRecord(t, h, app).GetString("desired_state") != "stopped" {
		t.Fatal("revocation did not stop app")
	}
	// Re-approving allows new installs without automatically restarting stopped apps.
	h.MustOp(admin, "catalog.approve", ref)
	if appRecord(t, h, app).GetString("desired_state") != "stopped" {
		t.Fatal("approval restarted the app")
	}
	small := appOf(t, h.MustOp(bob, "catalog.install", map[string]any{"product": "crew", "name": "Bob Crew", "multiplier": 1}))
	if num(small["memory_mib"]) != 256 || num(small["disk_mib"]) != 2048 || num(small["vcpu"]) != 1 {
		t.Fatal(small)
	}
}

func TestCatalogIndependentServicesAndStorageEntitlement(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		required                    []string
		optional                    []string
		storage, email, owner, paid bool
	}{
		{name: "paid-storage", required: []string{"s3_replica"}, storage: true, paid: true},
		{name: "trial-storage", optional: []string{"s3_replica"}, storage: true},
		{name: "mail-only", required: []string{"sign_in_email"}, email: true},
		{name: "owner-only", required: []string{"verified_owner_email"}, owner: true},
		{name: "no-services"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sock := filepath.Join(t.TempDir(), "probe.sock")
			ln, err := net.Listen("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()

			h := droptest.NewHosted(t, droptest.Options{ProbeSocket: sock})
			admin := h.Token(h.Owner())
			_, user := h.User("manifest@example.test", "user")
			_, _, node := h.Node("manifest-node", hostA)
			h.MustOp(admin, "node.set_pool", map[string]any{"node": "manifest-node", "pool": "shared"})
			heartbeat := reportOf(hostA)
			heartbeat["nibrunner"].(map[string]any)["versions"].(map[string]any)["cpuQuarterQuota"] = true
			if code, reply := report(t, h, node, heartbeat); code != 200 {
				t.Fatal(code, reply)
			}
			body := droptest.ELF(4096, 1)
			rawManifest, err := json.Marshal(map[string]any{
				"schema": "drop.manifest/v1", "app": "sample", "version": "1",
				"http_port": 8080, "hook_port": 0, "health": "tcp",
				"hooks": []string{}, "requires": tc.required, "optional": tc.optional,
				"minimum": map[string]any{"cpu_quarters": 1, "memory_mib": 256, "disk_mib": 2048},
			})
			if err != nil {
				t.Fatal(err)
			}
			digest := stageOfficialManifest(t, h, ln, admin, "sample", "1", body, rawManifest)
			h.MustOp(admin, "catalog.publish", map[string]any{"sha256": digest, "prefix": "sample"})

			args := map[string]any{"product": "sample", "name": "Sample App"}
			if tc.paid {
				if r := h.Op(admin, "billing.configure", map[string]any{
					"pack": 50, "cap": 10000, "starting": 0, "overdraft_limit": 50,
					"euro_micros_per_credit": 10000,
				}); r.Status != 200 {
					t.Fatal(r.Raw)
				}
				uRec, err := h.App.FindAuthRecordByEmail("users", "manifest@example.test")
				if err != nil {
					t.Fatal(err)
				}
				if r := h.Op(admin, "billing.adjust", map[string]any{"account": uRec.Id, "target_microcredits": -50_000_000}, "exhaust-storage"); r.Status != 200 {
					t.Fatal(r.Raw)
				}
				wantError(t, h.Op(user, "catalog.install", args), 409, "storage_credits_required")
				if r := h.Op(user, "billing.buy", nil, "storage-1"); r.Status != 200 {
					t.Fatal(r.Raw)
				}
				// Still at €0.00 after one pack; must return strictly > €0.00 to unblock.
				wantError(t, h.Op(user, "catalog.install", args), 409, "storage_credits_required")
				if r := h.Op(user, "billing.buy", nil, "storage-2"); r.Status != 200 {
					t.Fatal(r.Raw)
				}
			}
			h.MustOp(user, "catalog.install", args)
			d, raw := desired(t, h, node)
			if len(d.Apps) != 1 {
				t.Fatal(raw)
			}
			got := d.Apps[0]
			if got.ManagedCrew != tc.storage || got.SignInEmailEnabled != tc.email || (got.CrewOwnerEmail != "" && !got.PrivateOwnerEmail) != tc.owner || got.ProxyOnly != tc.storage || got.LocalOnly || got.DesiredState == "stopped" {
				t.Fatal(raw)
			}
		})
	}
}

func TestParseAppManifestRejectsIncompatible(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "probe.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: sock})
	admin := h.Token(h.Owner())
	for i, bad := range []string{
		`{"schema":"other"}`,
		`{"schema":"drop.manifest/v1","app":"crew","version":"1.0.0","http_port":8080,"hook_port":8081,"health":"tcp","hooks":["suspend"],"minimum":{"memory_mib":256,"cpu_quarters":1,"disk_mib":1024}}`,
		`{"schema":"drop.manifest/v1","app":"crew","version":"1.0.0","http_port":8080,"hook_port":0,"health":"tcp","hooks":[],"requires":["unknown_feature"],"minimum":{"memory_mib":256,"cpu_quarters":1,"disk_mib":1024}}`,
	} {
		body := droptest.ELF(4096, byte(50+i))
		digest := sha(body)
		path := h.MustOp(admin, "catalog.upload", map[string]any{
			"product":    "crew",
			"version":    "1.0.0",
			"commit_url": "https://github.com/example/crew/commit/" + digest[:40],
		})["path"].(string)
		ch := make(chan error, 1)
		go func(raw string) {
			c, err := ln.Accept()
			if err != nil {
				ch <- err
				return
			}
			defer c.Close()
			reader := bufio.NewReader(c)
			if _, err = reader.ReadString('\n'); err == nil {
				_, err = io.CopyN(io.Discard, reader, int64(len(body)))
			}
			if err == nil {
				err = json.NewEncoder(c).Encode(map[string]any{"outcome": "success", "manifest": json.RawMessage(raw)})
			}
			ch <- err
		}(bad)
		res := h.Upload(path, body)
		if err := <-ch; err != nil {
			t.Fatal(err)
		}
		if res.Code != http.StatusBadRequest {
			t.Fatalf("case %d: expected 400, got %d %s", i, res.Code, res.Body)
		}
	}
}

func TestLocalOnlyInstallWithoutReplicaBucketAndRequiredS3Rejection(t *testing.T) {
	for _, billingMode := range []dropapi.BillingMode{dropapi.BillingModeMetered, dropapi.BillingModePrepaid} {
		t.Run(string(billingMode), func(t *testing.T) {
			sock := filepath.Join(t.TempDir(), "probe.sock")
			ln, err := net.Listen("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()

			h := droptest.NewHosted(t, droptest.Options{ProbeSocket: sock})
			// Configure server with NO ReplicaBucket and NO AWSRegion (local-only host).
			dropserver.SetServices(h.App, dropserver.Services{
				Releases:    h.Releases,
				Secrets:     h.Secrets,
				ProbeSocket: sock,
				AppDomain:   droptest.AppDomain,
				BillingMode: billingMode,
			})
			admin := h.Token(h.Owner())
			uRec, user := h.User("localonly@example.test", "user")
			// Seed a positive balance (like a legacy demo_initial row) to verify
			// balance > 0 never blocks optional s3_replica on a local-only server.
			if _, err := h.App.DB().NewQuery(`INSERT INTO drop_credit_ledger(owner, app, kind, source, delta, created)
				VALUES({:o}, '', 'adjustment', 'legacy_seed', 5000000000, unixepoch())`).
				Bind(dbx.Params{"o": uRec.Id}).Execute(); err != nil {
				t.Fatal(err)
			}
			_, _, node := h.Node("local-node", hostA)
			h.MustOp(admin, "node.set_pool", map[string]any{"node": "local-node", "pool": "shared"})
			hb := reportOf(hostA)
			hb["nibrunner"].(map[string]any)["versions"].(map[string]any)["cpuQuarterQuota"] = true
			if code, reply := report(t, h, node, hb); code != 200 {
				t.Fatal(code, reply)
			}

			// 1. Optional s3_replica (like Forms/Atlas/Crew/Links/Sites): succeeds in LocalOnly mode.
			optManifest, err := json.Marshal(map[string]any{
				"schema": "drop.manifest/v1", "app": "forms", "version": "0.5.7",
				"http_port": 8080, "hook_port": 8081, "health": "tcp",
				"hooks":    []string{"suspend", "resume", "terminate"},
				"requires": []string{"persistent_volume", "verified_owner_email", "sign_in_email"},
				"optional": []string{"s3_replica"},
				"minimum":  map[string]any{"cpu_quarters": 1, "memory_mib": 256, "disk_mib": 2048},
			})
			if err != nil {
				t.Fatal(err)
			}
			optDigest := stageOfficialManifest(t, h, ln, admin, "forms", "0.5.7", droptest.ELF(4096, 71), optManifest)
			h.MustOp(admin, "catalog.publish", map[string]any{"sha256": optDigest, "prefix": "forms"})

			res := h.MustOp(user, "catalog.install", map[string]any{"product": "forms", "name": "My Forms"})
			app := appOf(t, res)
			if app["kind"] != "managed" {
				t.Fatalf("expected kind=managed, got %v", app["kind"])
			}
			d, raw := desired(t, h, node)
			if len(d.Apps) != 1 {
				t.Fatalf("expected 1 desired app, got %s", raw)
			}
			if !d.Apps[0].LocalOnly || d.Apps[0].ProxyOnly || d.Apps[0].CrewReplicaBucket != "" || d.Apps[0].DesiredState == "stopped" {
				t.Fatalf("expected LocalOnly active app without replica bucket, got %+v", d.Apps[0])
			}

			// 2. Required s3_replica on a server with no replica bucket: rejected cleanly without mentioning Crew.
			reqManifest, err := json.Marshal(map[string]any{
				"schema": "drop.manifest/v1", "app": "stricts3", "version": "1.0.0",
				"http_port": 8080, "hook_port": 8081, "health": "tcp",
				"hooks":    []string{"suspend", "resume", "terminate"},
				"requires": []string{"persistent_volume", "s3_replica", "verified_owner_email"},
				"minimum":  map[string]any{"cpu_quarters": 1, "memory_mib": 256, "disk_mib": 2048},
			})
			if err != nil {
				t.Fatal(err)
			}
			reqDigest := stageOfficialManifest(t, h, ln, admin, "stricts3", "1.0.0", droptest.ELF(4096, 72), reqManifest)
			h.MustOp(admin, "catalog.publish", map[string]any{"sha256": reqDigest, "prefix": "stricts3"})

			failRes := h.Op(user, "catalog.install", map[string]any{"product": "stricts3", "name": "Strict App"})
			wantError(t, failRes, http.StatusBadRequest, dropapi.CodeInvalidInput)
			if strings.Contains(strings.ToLower(failRes.Raw), "crew") {
				t.Fatalf("error message should not mention Crew: %s", failRes.Raw)
			}
		})
	}
}
