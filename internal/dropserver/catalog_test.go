package dropserver_test

import (
	"bufio"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"ganigeorgiev.com/pocketbase/dbx"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

// The isolated probe is replaced with its wire contract; every customer and
// operator interaction below uses the hosted HTTP operations and upload routes.
func TestCatalogWorkspaceLifecycle(t *testing.T) {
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
	_, standardUser := h.User("standard@example.test", "user")
	node := h.MustOp(admin, "node.create", map[string]any{"name": "official-node", "host_id": hostA})
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "official-node", "pool": "shared"})
	_, nodeToken := h.NodeLogin("official-node", node["password"].(string))
	ready := reportOf(hostA)
	ready["nibrunner"].(map[string]any)["capacity"].(map[string]any)["vcpuCount"] = 16
	ready["nibrunner"].(map[string]any)["capacity"].(map[string]any)["memoryMib"] = 32768
	ready["nibrunner"].(map[string]any)["capacity"].(map[string]any)["cacheBytes"] = 100 * 1024 * 1024 * 1024
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["vcpuCount"] = 16
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["memoryMib"] = 32768
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["cacheBytes"] = 100 * 1024 * 1024 * 1024
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)["cpuQuarterQuota"] = true
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)[dropapi.CustomPublicIngress] = true
	if code, body := report(t, h, nodeToken, ready); code != 200 {
		t.Fatal(body)
	}
	stage := func(product, version string, seed byte) string {
		t.Helper()
		body := droptest.ELF(4096, seed)
		digest := sha(body)
		input := map[string]any{"product": product, "version": version, "commit_url": "https://github.com/example/product/commit/" + digest[:40]}
		wantError(t, h.Op(alice, "catalog.upload", input), 403, dropapi.CodeForbidden)
		link := h.MustOp(admin, "catalog.upload", input)
		path, _ := link["path"].(string)
		url, _ := link["url"].(string)
		if !strings.HasPrefix(path, dropapi.UploadRoutePrefix) || url != "https://"+droptest.Domain+path {
			t.Fatalf("catalog.upload path/url mismatch: %+v", link)
		}
		if link["method"] != http.MethodPut || int64(link["max_bytes"].(float64)) != dropapi.MaxReleaseBytes {
			t.Fatalf("catalog.upload method/max_bytes: %+v", link)
		}
		if expiresAt, _ := link["expires_at"].(string); expiresAt == "" {
			t.Fatalf("catalog.upload missing expires_at: %+v", link)
		} else if _, err := time.Parse(time.RFC3339, expiresAt); err != nil {
			t.Fatalf("catalog.upload invalid expires_at %q: %v", expiresAt, err)
		}
		if example, _ := link["example"].(string); !strings.Contains(example, url) {
			t.Fatalf("catalog.upload example missing url: %+v", link)
		}
		token := strings.TrimPrefix(path, dropapi.UploadRoutePrefix)
		for _, ev := range events(t, h, "catalog.upload") {
			if strings.Contains(ev.GetString("detail"), token) {
				t.Fatalf("catalog.upload event leaked upload token: %s", ev.GetString("detail"))
			}
		}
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
				m := strings.NewReplacer(`"app":"crew"`, fmt.Sprintf(`"app":%q`, product), `"version":"0.45.4-drop.4"`, fmt.Sprintf(`"version":%q`, version), `"s3_replica",`, ``, `"minimum":`, `"optional":["s3_replica"],"minimum":`).Replace(validCrewManifest)
				if product == "crew" {
					m = strings.Replace(m, `"optional":["s3_replica"]`, `"optional":["s3_replica","platform_backup_v1"]`, 1)
				}
				if product == "a-completely-new-app" {
					m = fmt.Sprintf(`{"schema":"drop.manifest/v1","app":%q,"version":%q,"http_port":8181,"health":"tcp","minimum":{"memory_mib":256,"cpu_quarters":1,"disk_mib":1024}}`, product, version)
				}
				if product == "atlas" && version == "1.0.0" {
					m = strings.ReplaceAll(strings.ReplaceAll(m, `"memory_mib":512`, `"memory_mib":256`), `"cpu_quarters":4`, `"cpu_quarters":1`)
				}
				err = json.NewEncoder(c).Encode(map[string]any{"outcome": "success", "manifest": json.RawMessage(m)})
			}
			ch <- err
		}()
		if res := h.Upload(path, body); res.Code != 200 {
			t.Fatal(res.Code, res.Body.String())
		}
		if err := <-ch; err != nil {
			t.Fatal(err)
		}
		if res := h.Upload(path, body); res.Code != 404 {
			t.Fatal("reused upload", res.Code)
		}
		return digest
	}
	publish := func(d string) {
		h.MustOp(admin, "catalog.publish", map[string]any{"sha256": d})
	}
	crew := stage("crew", "1.0.0", 1)
	if rows := h.MustOp(alice, "catalog.list", nil)["releases"].([]any); len(rows) != 0 {
		t.Fatal(rows)
	}
	wantError(t, h.Op(alice, "catalog.install", map[string]any{"product": "crew", "name": "Unpublished", "multiplier": 1}), 409, "release_unavailable")
	publish(crew)
	atlas := stage("atlas", "1.0.0", 2)
	publish(atlas)
	wantError(t, h.Op(alice, "app.create", map[string]any{"name": "Legacy", "slug": "legacy"}), 400, dropapi.CodeUnknownOp)
	wantError(t, h.Op(alice, "developer.create", map[string]any{"name": "Legacy", "slug": "legacy"}), 400, dropapi.CodeUnknownOp)
	create := func(user, product, name string) map[string]any {
		t.Helper()
		return appOf(t, h.MustOp(user, "catalog.install", map[string]any{"product": product, "name": name, "multiplier": 1}))
	}
	wantError(t, h.Op(alice, "catalog.install", map[string]any{"product": "crew", "name": "Invalid multiplier", "multiplier": 0}), 400, dropapi.CodeInvalidInput)
	old := appOf(t, h.MustOp(alice, "catalog.install", map[string]any{"product": "crew", "name": "Historical Crew", "multiplier": 1}))
	for _, op := range []string{"app.start", "app.stop"} {
		wantError(t, h.Op(alice, op, map[string]any{"app": old["id"]}), 403, dropapi.CodeForbidden)
		wantError(t, h.Op(bob, op, map[string]any{"app": old["id"]}), 404, dropapi.CodeNotFound)
	}
	if old["disk_mib"] != float64(2048) {
		t.Fatalf("1× disk: %v", old["disk_mib"])
	}
	resized := appOf(t, h.MustOp(alice, "app.resize", map[string]any{"app": old["id"], "multiplier": 2}))
	if resized["memory_mib"] != float64(512) {
		t.Fatal(resized)
	}
	// Standard users cannot pass explicit multiplier or release selection and cannot call app.resize.
	wantError(t, h.Op(standardUser, "catalog.install", map[string]any{"product": "atlas", "name": "No Size", "multiplier": 2}), 403, dropapi.CodeForbidden)
	wantError(t, h.Op(standardUser, "catalog.install", map[string]any{"product": "atlas", "name": "No Pin", "sha256": atlas}), 403, dropapi.CodeForbidden)
	userApp := appOf(t, h.MustOp(standardUser, "catalog.install", map[string]any{"product": "atlas", "name": "Auto Sized"}))
	wantError(t, h.Op(standardUser, "app.resize", map[string]any{"app": userApp["id"], "multiplier": 2}), 403, dropapi.CodeForbidden)

	a, b := create(alice, "atlas", "Research"), create(bob, "atlas", "Library")
	if a["product"] != "atlas" || a["name"] != "Research" {
		t.Fatal(a)
	}
	wantError(t, h.Op(bob, "app.resize", map[string]any{"app": a["id"], "multiplier": 2}), 404, dropapi.CodeNotFound)
	a2 := appOf(t, h.MustOp(alice, "app.resize", map[string]any{"app": a["id"], "multiplier": 8}))
	if a2["volume_id"] != a["volume_id"] || a2["disk_mib"] != a["disk_mib"] || a2["memory_mib"] != float64(2048) {
		t.Fatal(a2)
	}
	reportApp := func(a map[string]any, phase string) {
		t.Helper()
		ready["apps"] = []map[string]any{appReport(a["nib_app_id"].(string), a["deployment_id"].(string), phase)}
		if code, r := report(t, h, nodeToken, ready); code != 200 {
			t.Fatal(r)
		}
	}
	var units int
	if err := h.App.DB().NewQuery("SELECT units FROM drop_credit_executions WHERE deployment={:deployment}").Bind(dbx.Params{"deployment": a2["deployment_id"]}).Row(&units); err != nil || units != 8 {
		t.Fatalf("resize billing units %d: %v", units, err)
	}
	// Return to 1× before installing a release that recommends 4×.
	a1 := appOf(t, h.MustOp(alice, "app.resize", map[string]any{"app": a["id"], "multiplier": 1}))
	reportApp(a1, "running")
	newVersion := stage("atlas", "1.1.0", 3)
	publish(newVersion)
	// Publishing 1.1.0 automatically superseded 1.0.0 and enabled forward-only upgrades from any prior version.
	up := map[string]any{"app": a["id"], "sha256": newVersion}
	wantError(t, h.Op(bob, "app.upgrade", up), 404, dropapi.CodeNotFound)
	r := h.Op(alice, "app.upgrade", up, "upgrade-atlas")
	if r.Status != 200 {
		t.Fatal(r.Raw)
	}
	upgraded := appOf(t, r.Result)
	if got := h.Op(alice, "app.upgrade", up, "upgrade-atlas"); got.Status != 200 || !got.Replayed {
		t.Fatal(got.Raw)
	}
	if upgraded["volume_id"] != a["volume_id"] || upgraded["hostname"] != a["hostname"] || upgraded["installed_version"] != "1.0.0" {
		t.Fatal(upgraded)
	}
	reportApp(upgraded, "failed")
	wantError(t, h.Op(alice, "app.upgrade", map[string]any{"app": a["id"], "sha256": atlas}), 409, "release_changed")
	retry := appOf(t, h.MustOp(alice, "app.upgrade", up))
	reportApp(retry, "running")
	if actual := appOf(t, h.MustOp(alice, "app.get", map[string]any{"app": a["id"]})); actual["installed_version"] != "1.1.0" {
		t.Fatal(actual)
	}
	if appOf(t, h.MustOp(bob, "app.get", map[string]any{"app": b["id"]}))["target_sha256"] != atlas {
		t.Fatal("other owner's selection changed")
	}
	if third := create(bob, "atlas", "New library"); third["target_sha256"] != newVersion {
		t.Fatal(third)
	}
	ref := map[string]any{"sha256": newVersion}
	wantError(t, h.Op(alice, "catalog.archive", ref), 403, dropapi.CodeForbidden)
	h.MustOp(admin, "catalog.archive", ref)
	wantError(t, h.Op(admin, "catalog.publish", ref), 409, "release_archived")
	if actual := appOf(t, h.MustOp(alice, "app.get", map[string]any{"app": a["id"]})); actual["installed_version"] != "1.1.0" || actual["target_sha256"] != newVersion {
		t.Fatal("archive changed an installed executable", actual)
	}
	for _, rr := range h.MustOp(alice, "catalog.list", nil)["releases"].([]any) {
		if rr.(map[string]any)["product"] == "atlas" {
			t.Fatal("customer saw retired atlas release without a newer forward release")
		}
	}
	_, eve := h.User("eve@example.test", "developer")
	choose := map[string]any{"product": "atlas", "name": "Selected version", "multiplier": 1, "sha256": crew}
	wantError(t, h.Op(eve, "catalog.install", choose), 409, "release_unavailable")
	choose["sha256"] = newVersion
	wantError(t, h.Op(eve, "catalog.install", choose), 409, "release_archived")
	for _, token := range []string{eve, admin} {
		options := map[string]any{"all_versions": true, "include_archived": true}
		results := h.MustOp(token, "catalog.list", options)["releases"].([]any)
		if len(results) != 3 || results[0].(map[string]any)["sha256"] != newVersion || !results[0].(map[string]any)["archived"].(bool) {
			t.Fatalf("version listing: %v", results)
		}
		options["include_archived"] = false
		if got := h.MustOp(token, "catalog.list", options)["releases"].([]any); len(got) != 1 || got[0].(map[string]any)["product"] != "crew" {
			t.Fatal(got)
		}
	}
	choose["allow_archived"] = true
	if pinned := appOf(t, h.MustOp(eve, "catalog.install", choose)); pinned["target_sha256"] != newVersion {
		t.Fatal(pinned)
	}
	// Retiring the current release never silently falls back to an older version.
	wantError(t, h.Op(eve, "catalog.install", map[string]any{"product": "atlas", "name": "Retired default", "multiplier": 1}), 409, "release_unavailable")
	// Publishing a newer forward release (1.2.0) reopens atlas and lets apps on 1.0.0 jump straight to 1.2.0.
	atlas12 := stage("atlas", "1.2.0", 4)
	publish(atlas12)
	reportApp(b, "running")
	jumped := appOf(t, h.MustOp(bob, "app.upgrade", map[string]any{"app": b["id"]}))
	if jumped["target_sha256"] != atlas12 {
		t.Fatalf("expected direct multi-version jump from 1.0.0 to 1.2.0, got %v", jumped)
	}
	thirdProduct := "a-completely-new-app"
	thirdDigest := stage(thirdProduct, "1.0.0", 99)

	ref = map[string]any{"sha256": thirdDigest}
	wantError(t, h.Op(admin, "catalog.publish", ref), 400, dropapi.CodeInvalidInput)
	ref["prefix"] = "dev"
	wantError(t, h.Op(admin, "catalog.publish", ref), 400, dropapi.CodeInvalidInput)
	ref["prefix"] = "dev-preview"
	wantError(t, h.Op(admin, "catalog.publish", ref), 400, dropapi.CodeInvalidInput)
	ref["prefix"] = "crew"
	wantError(t, h.Op(admin, "catalog.publish", ref), 409, "prefix_taken")
	ref["prefix"] = "notes"
	h.MustOp(admin, "catalog.publish", ref)
	ref["prefix"] = "renamed"
	wantError(t, h.Op(admin, "catalog.publish", ref), 409, "prefix_assigned")
	h.MustOp(admin, "catalog.publish", map[string]any{"sha256": thirdDigest})
	h.MustOp(admin, "user.set", map[string]any{"user": "bob@example.test", "unfunded_app_limit": 5})
	thirdApp := appOf(t, h.MustOp(bob, "catalog.install", map[string]any{"product": thirdProduct, "name": "New app type", "multiplier": 4}))
	if !strings.HasPrefix(thirdApp["slug"].(string), "notes-") || thirdApp["product"] != thirdProduct {
		t.Fatal(thirdApp)
	}
	// Every newly published compatible release is immediately upgradeable from any prior release.
	reportApp(thirdApp, "running")
	next := stage(thirdProduct, "1.1.0", 100)
	wantError(t, h.Op(admin, "catalog.publish", map[string]any{"sha256": next, "upgrade_from": []string{crew}}), 400, dropapi.CodeInvalidInput)
	publish(next)
	upgradedThird := appOf(t, h.MustOp(bob, "app.upgrade", map[string]any{"app": thirdApp["id"], "sha256": next}))
	if upgradedThird["target_sha256"] != next {
		t.Fatal(upgradedThird)
	}
	wantError(t, h.Op(alice, "user.directory", nil), 403, dropapi.CodeForbidden)
	if users := h.MustOp(admin, "user.directory", map[string]any{"search": "alice", "status": "active", "apps": "yes", "credits": "no"})["users"].([]any); len(users) != 1 {
		t.Fatal(users)
	}
	t.Run("platform backups", func(t *testing.T) {
		reportApp(resized, "running")
		checkBackupRoundTrip(t, h, alice, bob, nodeToken, resized)
	})
}

func TestCatalogEmptyActivation(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "probe.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: sock})
	admin := h.Token(h.Owner())
	_, alice := h.User("alice@example.test", "user")
	_, dev := h.User("dev@example.test", "developer")

	node := h.MustOp(admin, "node.create", map[string]any{"name": "official-node", "host_id": hostA})
	_, nodeToken := h.NodeLogin("official-node", node["password"].(string))
	ready := reportOf(hostA)
	ready["nibrunner"].(map[string]any)["capacity"].(map[string]any)["vcpuCount"] = 16
	ready["nibrunner"].(map[string]any)["capacity"].(map[string]any)["memoryMib"] = 32768
	ready["nibrunner"].(map[string]any)["capacity"].(map[string]any)["cacheBytes"] = 100 * 1024 * 1024 * 1024
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["vcpuCount"] = 16
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["memoryMib"] = 32768
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["cacheBytes"] = 100 * 1024 * 1024 * 1024
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)["cpuQuarterQuota"] = true
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)[dropapi.CustomPublicIngress] = true
	if code, body := report(t, h, nodeToken, ready); code != 200 {
		t.Fatal(body)
	}

	checkActiveSurface := func(inst *droptest.Hosted, token string) {
		t.Helper()
		w := inst.Request(http.MethodGet, "/api/bundle/auth-mode", "", "")
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Drop-Catalog") != "" {
			t.Fatalf("active auth-mode: %d headers=%v", w.Code, w.Header())
		}
		meResp := inst.Request(http.MethodGet, dropapi.MeRoute, token, "")
		if meResp.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", dropapi.MeRoute, meResp.Code, meResp.Body)
		}
		var me dropapi.Me
		if err := json.Unmarshal(meResp.Body.Bytes(), &me); err != nil {
			t.Fatal(err)
		}
		if !me.Hosted || me.ID == "" {
			t.Fatalf("GET %s: expected hosted me, got %+v", dropapi.MeRoute, me)
		}
	}

	// a) Fresh hosted server has the catalog active even with no published releases.
	checkActiveSurface(h, alice)
	checkActiveSurface(h, dev)
	checkActiveSurface(h, admin)

	for _, token := range []string{alice, admin} {
		for _, input := range []map[string]any{
			{},
			{"all_versions": true, "include_archived": true},
		} {
			list := h.MustOp(token, "catalog.list", input)
			if enabled, ok := list["enabled"].(bool); !ok || !enabled {
				t.Fatalf("catalog.list(%v) enabled: %v", input, list)
			}
			if rows, ok := list["releases"].([]any); !ok || len(rows) != 0 {
				t.Fatalf("catalog.list(%v) releases: %v", input, list)
			}
		}
	}
	wantError(t, h.Op(alice, "catalog.install", map[string]any{"product": "crew", "name": "Workspace"}), http.StatusConflict, "release_unavailable")
	wantError(t, h.Op(alice, "app.create", map[string]any{"name": "Legacy3", "slug": "legacy-3"}), http.StatusBadRequest, dropapi.CodeUnknownOp)
	wantError(t, h.Op(alice, "developer.create", map[string]any{"name": "Legacy3", "slug": "legacy-3"}), http.StatusBadRequest, dropapi.CodeUnknownOp)

	// developer.submit remains available to developer accounts on an empty catalog.
	const commitURL = "https://github.com/example/product/commit/0123456789abcdef0123456789abcdef01234567"
	h.MustOp(dev, "developer.submit", map[string]string{"commit_url": commitURL})

	// b) Restart persistence on the same database.
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "official-node", "pool": "shared"})
	snapshot := filepath.Join(t.TempDir(), "drop.db")
	h.Snapshot(snapshot)
	restarted := droptest.NewHosted(t, droptest.Options{
		Database:    snapshot,
		ProbeSocket: sock,
		Secrets:     h.Secrets,
		Releases:    h.Releases,
	})
	restartedAdmin := restarted.Token(restarted.Owner())
	aliceRec, err := restarted.App.FindAuthRecordByEmail("users", "alice@example.test")
	if err != nil {
		t.Fatal(err)
	}
	restartedAlice := restarted.Token(aliceRec)
	checkActiveSurface(restarted, restartedAlice)
	checkActiveSurface(restarted, restartedAdmin)

	// e) First subsequent publication works and enables immediate catalog.install without re-activating.
	body := droptest.ELF(4096, 21)
	digest := sha(body)
	uploadPath := restarted.MustOp(restartedAdmin, "catalog.upload", map[string]any{
		"product":    "crew",
		"version":    "1.0.0",
		"commit_url": "https://github.com/example/product/commit/" + digest[:40],
	})["path"].(string)
	probeErr := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			probeErr <- err
			return
		}
		defer c.Close()
		reader := bufio.NewReader(c)
		if _, err = reader.ReadString('\n'); err == nil {
			_, err = io.CopyN(io.Discard, reader, int64(len(body)))
		}
		if err == nil {
			m := strings.NewReplacer(
				`"version":"0.45.4-drop.4"`, `"version":"1.0.0"`,
				`"s3_replica",`, ``,
				`"minimum":`, `"optional":["s3_replica","platform_backup_v1"],"minimum":`,
			).Replace(validCrewManifest)
			err = json.NewEncoder(c).Encode(map[string]any{"outcome": "success", "manifest": json.RawMessage(m)})
		}
		probeErr <- err
	}()
	if res := restarted.Upload(uploadPath, body); res.Code != http.StatusOK {
		t.Fatalf("catalog.upload PUT: %d %s", res.Code, res.Body)
	}
	if err := <-probeErr; err != nil {
		t.Fatal(err)
	}
	restarted.MustOp(restartedAdmin, "catalog.publish", map[string]any{"sha256": digest})

	listed := restarted.MustOp(restartedAlice, "catalog.list", nil)
	if listed["enabled"] != true {
		t.Fatalf("post-publish catalog.list enabled: %v", listed)
	}
	rows := listed["releases"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["product"] != "crew" || rows[0].(map[string]any)["sha256"] != digest {
		t.Fatalf("post-publish catalog.list releases: %v", rows)
	}
	installed := appOf(t, restarted.MustOp(restartedAlice, "catalog.install", map[string]any{
		"product": "crew",
		"name":    "First Workspace",
	}))
	if installed["product"] != "crew" || installed["target_sha256"] != digest {
		t.Fatalf("post-publish catalog.install: %v", installed)
	}
}

func TestCatalogAdminForceUpgrade(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	idJSON, err := json.Marshal(map[string]string{
		"key_id":      "test-key-1",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})),
	})
	if err != nil {
		t.Fatal(err)
	}
	idFile := filepath.Join(t.TempDir(), "guest-identity.json")
	if err := os.WriteFile(idFile, idJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DROP_GUEST_IDENTITY_FILE", idFile)

	sock := filepath.Join(t.TempDir(), "probe.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	h := droptest.NewHosted(t, droptest.Options{
		ProbeSocket: sock,
	})
	admin := h.Token(h.Owner())
	aliceRec, alice := h.User("alice@example.test", "user")
	_, dev := h.User("dev@example.test", "developer")

	node := h.MustOp(admin, "node.create", map[string]any{"name": "force-node", "host_id": hostA})
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "force-node", "pool": "shared"})
	_, nodeToken := h.NodeLogin("force-node", node["password"].(string))
	ready := reportOf(hostA)
	ready["nibrunner"].(map[string]any)["capacity"].(map[string]any)["vcpuCount"] = 16
	ready["nibrunner"].(map[string]any)["capacity"].(map[string]any)["memoryMib"] = 32768
	ready["nibrunner"].(map[string]any)["capacity"].(map[string]any)["cacheBytes"] = 100 * 1024 * 1024 * 1024
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["vcpuCount"] = 16
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["memoryMib"] = 32768
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["cacheBytes"] = 100 * 1024 * 1024 * 1024
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)["cpuQuarterQuota"] = true
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)[dropapi.CustomPublicIngress] = true
	if code, body := report(t, h, nodeToken, ready); code != 200 {
		t.Fatal(body)
	}

	serveProbe := func(body []byte, manifest string) chan error {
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
				err = json.NewEncoder(c).Encode(map[string]any{
					"outcome":  "success",
					"manifest": json.RawMessage(manifest),
				})
			}
			ch <- err
		}()
		return ch
	}

	stageAndPublish := func(product, version string, seed byte, identity bool) string {
		t.Helper()
		body := droptest.ELF(4096, seed)
		digest := sha(body)
		path := h.MustOp(admin, "catalog.upload", map[string]any{
			"product":    product,
			"version":    version,
			"commit_url": "https://github.com/example/product/commit/" + digest[:40],
		})["path"].(string)
		opt := `["s3_replica"]`
		if identity {
			opt = `["s3_replica","identity_login_v1"]`
		}
		m := strings.NewReplacer(
			`"app":"crew"`, fmt.Sprintf(`"app":%q`, product),
			`"version":"0.45.4-drop.4"`, fmt.Sprintf(`"version":%q`, version),
			`"s3_replica",`, ``,
			`"minimum":`, `"optional":`+opt+`,"minimum":`,
		).Replace(validCrewManifest)
		ch := serveProbe(body, m)
		if res := h.Upload(path, body); res.Code != http.StatusOK {
			t.Fatalf("upload %s %s: %d %s", product, version, res.Code, res.Body)
		}
		if err := <-ch; err != nil {
			t.Fatal(err)
		}
		h.MustOp(admin, "catalog.publish", map[string]any{"sha256": digest})
		return digest
	}

	reportApp := func(app map[string]any, phase string) {
		t.Helper()
		ready["apps"] = []map[string]any{appReport(app["nib_app_id"].(string), app["deployment_id"].(string), phase)}
		if code, body := report(t, h, nodeToken, ready); code != http.StatusOK {
			t.Fatal(body)
		}
	}

	// Publish pre-identity Crew 0.45.4-drop.7 and let Alice install two apps.
	vOld := stageAndPublish("crew", "0.45.4-drop.7", 41, false)
	app1 := appOf(t, h.MustOp(alice, "catalog.install", map[string]any{"product": "crew", "name": "Alice Primary"}))
	app2 := appOf(t, h.MustOp(alice, "catalog.install", map[string]any{"product": "crew", "name": "Alice Stuck"}))
	reportApp(app1, "running")
	// Leave app2 without a healthy report (official_installed != official_target).

	// Developer also creates a private custom app that admins must never see or touch.
	privBody := droptest.ELF(4096, 49)
	privDigest := sha(privBody)
	privManifest := `{"schema":"drop.manifest/v1","app":"my-private","version":"1.0.0","http_port":8080,"health":"tcp","minimum":{"memory_mib":256,"cpu_quarters":1,"disk_mib":2048}}`
	privPath := h.MustOp(dev, "developer.build_upload", nil)["path"].(string)
	privCh := serveProbe(privBody, privManifest)
	if res := h.Upload(privPath, privBody); res.Code != http.StatusOK {
		t.Fatalf("private upload: %d %s", res.Code, res.Body)
	}
	if err := <-privCh; err != nil {
		t.Fatal(err)
	}
	privApp := appOf(t, h.MustOp(dev, "developer.build_create", map[string]any{
		"sha256":     privDigest,
		"name":       "Private Tool",
		"multiplier": 1,
	}))

	// Publish Crew 0.46.1 declaring identity_login_v1.
	vNew := stageAndPublish("crew", "0.46.1", 42, true)

	// Isolation: non-admins and nodes get 403; admin targeting a custom app gets 400 invalid_input (not a catalog app).
	wantError(t, h.Op(alice, "catalog.upgrade_app", map[string]any{"app": app1["id"]}), http.StatusForbidden, dropapi.CodeForbidden)
	wantError(t, h.Op(dev, "catalog.upgrade_app", map[string]any{"app": app1["id"]}), http.StatusForbidden, dropapi.CodeForbidden)
	wantError(t, h.Op(nodeToken, "catalog.upgrade_app", map[string]any{"app": app1["id"]}), http.StatusForbidden, dropapi.CodeForbidden)
	wantError(t, h.Op(admin, "catalog.upgrade_app", map[string]any{"app": privApp["id"]}), http.StatusBadRequest, dropapi.CodeInvalidInput)

	// Mismatched sha256 fails cleanly with 409 release_changed.
	wantError(t, h.Op(admin, "catalog.upgrade_app", map[string]any{"app": app1["id"], "sha256": strings.Repeat("a", 64)}), http.StatusConflict, "release_changed")

	// Admin force-upgrades Alice's healthy app1 by slug; volume/hostname stay intact and identity env is injected.
	upgraded1 := appOf(t, h.MustOp(admin, "catalog.upgrade_app", map[string]any{
		"app":    app1["slug"],
		"sha256": vNew,
	}))
	if upgraded1["target_sha256"] != vNew || upgraded1["volume_id"] != app1["volume_id"] || upgraded1["hostname"] != app1["hostname"] {
		t.Fatalf("unexpected upgraded app1: %v", upgraded1)
	}
	if upgraded1["deployment_id"] == app1["deployment_id"] {
		t.Fatalf("expected deployment bump on force-upgrade, got %v", upgraded1["deployment_id"])
	}
	env1, _ := upgraded1["env"].(map[string]any)
	if cfg, _ := env1["POCKETCONTEXT_IDENTITY_LOGIN"].(string); !strings.Contains(cfg, aliceRec.Id) {
		t.Fatalf("expected POCKETCONTEXT_IDENTITY_LOGIN for alice %s, got %q", aliceRec.Id, cfg)
	}

	// Audit event records admin actor, app ID, and owner subject_user.
	evs := events(t, h, "catalog.upgrade_app")
	if len(evs) != 1 || evs[0].GetString("actor") != h.Owner().Id || evs[0].GetString("app") != app1["id"] || evs[0].GetString("subject_user") != aliceRec.Id {
		t.Fatalf("unexpected catalog.upgrade_app event: %+v", evs)
	}

	// Owner app.upgrade refuses app2 (stuck without healthy report), while admin catalog.upgrade_app unsticks it forward.
	wantError(t, h.Op(alice, "app.upgrade", map[string]any{"app": app2["id"]}), http.StatusConflict, "upgrade_pending")
	upgraded2 := appOf(t, h.MustOp(admin, "catalog.upgrade_app", map[string]any{"app": app2["id"]}))
	if upgraded2["target_sha256"] != vNew {
		t.Fatalf("expected admin force-upgrade to move stuck app forward to %s, got %v", vNew, upgraded2["target_sha256"])
	}

	// Credit-blocked owner's stopped app can still be force-upgraded by admin without starting it.
	h.MustOp(admin, "user.set", map[string]any{"user": aliceRec.Id, "unfunded_app_limit": 3})
	app3 := appOf(t, h.MustOp(alice, "catalog.install", map[string]any{"product": "crew", "name": "Alice Held"}))
	if _, err := h.App.DB().NewQuery("UPDATE apps SET desired_state='stopped', official_target={:old}, official_installed={:old} WHERE id={:id}").
		Bind(dbx.Params{"old": vOld, "id": app3["id"]}).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.App.DB().NewQuery("INSERT INTO drop_credit_accounts(owner,balance,paid,blocked) VALUES({:o},-500000000,0,1) ON CONFLICT(owner) DO UPDATE SET balance=-500000000, blocked=1").
		Bind(dbx.Params{"o": aliceRec.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	wantError(t, h.Op(alice, "app.upgrade", map[string]any{"app": app3["id"]}), http.StatusConflict, "credits_required")
	upgraded3 := appOf(t, h.MustOp(admin, "catalog.upgrade_app", map[string]any{"app": app3["id"]}))
	if upgraded3["target_sha256"] != vNew || upgraded3["desired_state"] != "stopped" {
		t.Fatalf("expected held app to upgrade while staying stopped: %v", upgraded3)
	}

	// Archived apps remain refused.
	if _, err := h.App.DB().NewQuery("UPDATE apps SET archived=1 WHERE id={:id}").
		Bind(dbx.Params{"id": app3["id"]}).Execute(); err != nil {
		t.Fatal(err)
	}
	wantError(t, h.Op(admin, "catalog.upgrade_app", map[string]any{"app": app3["id"]}), http.StatusConflict, dropapi.CodeAppArchived)
}
