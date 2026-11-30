package dropserver_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"ganigeorgiev.com/pocketbase/dbx"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

// The isolated probe is replaced with its wire contract; every customer and
// operator interaction below uses the hosted HTTP operations and upload routes.
func TestOfficialWorkspaceLifecycle(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "probe.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: sock, BetaNodes: []string{"official-node"}})
	admin := h.Token(h.Owner())
	_, alice := h.User("alice@example.test", "user")
	_, bob := h.User("bob@example.test", "user")
	node := h.MustOp(admin, "node.create", map[string]any{"name": "official-node", "host_id": hostA})
	_, nodeToken := h.NodeLogin("official-node", node["password"].(string))
	ready := reportOf(hostA)
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["vcpuCount"] = 8
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)["cpuQuarterQuota"] = true
	if code, body := report(t, h, nodeToken, ready); code != 200 {
		t.Fatal(body)
	}
	stage := func(product, version string, seed byte) string {
		t.Helper()
		body := droptest.ELF(4096, seed)
		digest := sha(body)
		input := map[string]any{"product": product, "version": version, "commit_url": "https://github.com/example/product/commit/" + digest[:40]}
		wantError(t, h.Op(alice, "catalog.upload", input), 403, dropapi.CodeForbidden)
		path := h.MustOp(admin, "catalog.upload", input)["path"].(string)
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
	publish := func(d, b string) {
		ref := map[string]any{"sha256": d}
		if b != "" {
			ref["upgrade_from"] = []string{b}
		}
		h.MustOp(admin, "catalog.publish", ref)
	}
	crew := stage("crew", "1.0.0", 1)
	if rows := h.MustOp(alice, "catalog.list", nil)["releases"].([]any); len(rows) != 0 {
		t.Fatal(rows)
	}
	if got := h.MustOp(admin, "catalog.activate", nil); got["enabled"] != true {
		t.Fatal(got)
	}
	wantError(t, h.Op(alice, "catalog.install", map[string]any{"product": "crew", "name": "Unpublished", "multiplier": 1}), 409, "release_unavailable")
	publish(crew, "")
	h.MustOp(admin, "catalog.activate", nil)
	atlas := stage("atlas", "1.0.0", 2)
	publish(atlas, "")
	h.MustOp(admin, "catalog.activate", nil)
	wantError(t, h.Op(alice, "app.create", map[string]any{"name": "Legacy", "slug": "legacy"}), 403, dropapi.CodeForbidden)
	wantError(t, h.Op(alice, "beta.import_url", map[string]any{"url": "https://example.test/file"}), 403, dropapi.CodeForbidden)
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
	a, b := create(alice, "atlas", "Research"), create(bob, "atlas", "Library")
	if a["official_product"] != "atlas" || a["name"] != "Research" {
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
	publish(newVersion, atlas)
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
	if appOf(t, h.MustOp(bob, "app.get", map[string]any{"app": b["id"]}))["beta_sha256"] != atlas {
		t.Fatal("other owner's selection changed")
	}
	if third := create(bob, "atlas", "New library"); third["beta_sha256"] != newVersion {
		t.Fatal(third)
	}
	ref := map[string]any{"sha256": newVersion}
	wantError(t, h.Op(alice, "catalog.archive", ref), 403, dropapi.CodeForbidden)
	h.MustOp(admin, "catalog.archive", ref)
	wantError(t, h.Op(admin, "catalog.publish", ref), 409, "release_archived")
	if actual := appOf(t, h.MustOp(alice, "app.get", map[string]any{"app": a["id"]})); actual["installed_version"] != "1.1.0" || actual["beta_sha256"] != newVersion {
		t.Fatal("archive changed an installed executable", actual)
	}
	for _, rr := range h.MustOp(alice, "catalog.list", nil)["releases"].([]any) {
		if rr.(map[string]any)["sha256"] == newVersion {
			t.Fatal("customer saw archived release")
		}
	}
	_, eve := h.User("eve@example.test", "user")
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
		if got := h.MustOp(token, "catalog.list", options)["releases"].([]any); len(got) != 2 {
			t.Fatal(got)
		}
	}
	choose["allow_archived"] = true
	if pinned := appOf(t, h.MustOp(eve, "catalog.install", choose)); pinned["beta_sha256"] != newVersion {
		t.Fatal(pinned)
	}
	if fallback := create(eve, "atlas", "Default version"); fallback["beta_sha256"] != atlas {
		t.Fatal(fallback)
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
	thirdApp := appOf(t, h.MustOp(bob, "catalog.install", map[string]any{"product": thirdProduct, "name": "New app type", "multiplier": 4}))
	if !strings.HasPrefix(thirdApp["slug"].(string), "notes-") || thirdApp["official_product"] != thirdProduct {
		t.Fatal(thirdApp)
	}
	// A release with no selected upgrade sources is available for new apps only.
	reportApp(thirdApp, "running")
	next := stage(thirdProduct, "1.1.0", 100)
	wantError(t, h.Op(admin, "catalog.publish", map[string]any{"sha256": next, "upgrade_from": []string{crew}}), 400, dropapi.CodeInvalidInput)
	publish(next, "")
	wantError(t, h.Op(bob, "app.upgrade", map[string]any{"app": thirdApp["id"], "sha256": next}), 409, "upgrade_unavailable")
	wantError(t, h.Op(alice, "user.directory", nil), 403, dropapi.CodeForbidden)
	if users := h.MustOp(admin, "user.directory", map[string]any{"search": "alice", "status": "active", "apps": "yes", "credits": "no"})["users"].([]any); len(users) != 1 {
		t.Fatal(users)
	}
	t.Run("platform backups", func(t *testing.T) {
		reportApp(resized, "running")
		checkBackupRoundTrip(t, h, alice, bob, nodeToken, resized)
	})
}

func TestOfficialCatalogEmptyActivation(t *testing.T) {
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
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["vcpuCount"] = 8
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)["cpuQuarterQuota"] = true
	if code, body := report(t, h, nodeToken, ready); code != 200 {
		t.Fatal(body)
	}

	// a) Fresh hosted server before activation.
	if w := h.Request(http.MethodGet, "/api/bundle/auth-mode", "", ""); w.Code != http.StatusOK || w.Header().Get("X-Drop-Catalog") != "" {
		t.Fatalf("pre-activation auth-mode: %d headers=%v", w.Code, w.Header())
	}
	if w := h.Request(http.MethodGet, "/deploy?name=demo", "", ""); w.Code != http.StatusFound || w.Header().Get("Location") != "/#/deploy?name=demo" {
		t.Fatalf("pre-activation /deploy: %d location=%q", w.Code, w.Header().Get("Location"))
	}
	for _, token := range []string{alice, admin} {
		list := h.MustOp(token, "catalog.list", nil)
		if enabled, ok := list["enabled"].(bool); !ok || enabled {
			t.Fatalf("pre-activation catalog.list enabled: %v", list)
		}
		if rows, ok := list["releases"].([]any); !ok || len(rows) != 0 {
			t.Fatalf("pre-activation catalog.list releases: %v", list)
		}
	}

	// Seed unused and used upload_links plus a drop_manifest_uploads row before cutover.
	legacyApp := appOf(t, h.MustOp(dev, "app.create", map[string]any{"name": "Legacy", "slug": "legacy-pre-cutover"}))
	usedPath := h.MustOp(dev, "release.upload_link", map[string]any{"app": legacyApp["id"]})["path"].(string)
	if w := h.Upload(usedPath, droptest.ELF(4096, 11)); w.Code != http.StatusOK {
		t.Fatalf("seed used upload link: %d %s", w.Code, w.Body)
	}
	h.MustOp(dev, "release.upload_link", map[string]any{"app": legacyApp["id"]})
	h.MustOp(dev, "beta.probe_upload", map[string]any{"sha256": sha(droptest.ELF(4096, 12))})

	countRows := func(app *droptest.Hosted, query string) int {
		t.Helper()
		var n int
		if err := app.App.DB().NewQuery(query).Row(&n); err != nil {
			t.Fatal(query, err)
		}
		return n
	}
	if got := countRows(h, "SELECT COUNT(*) FROM upload_links WHERE used_at=''"); got != 1 {
		t.Fatalf("expected 1 unused upload_link before activation, got %d", got)
	}
	if got := countRows(h, "SELECT COUNT(*) FROM upload_links WHERE used_at!=''"); got != 1 {
		t.Fatalf("expected 1 used upload_link before activation, got %d", got)
	}
	if got := countRows(h, "SELECT COUNT(*) FROM drop_manifest_uploads"); got != 1 {
		t.Fatalf("expected 1 drop_manifest_uploads row before activation, got %d", got)
	}

	// b) Admin activates an empty catalog (idempotent, writes event, cleans up links/probes).
	wantError(t, h.Op(alice, "catalog.activate", nil), http.StatusForbidden, dropapi.CodeForbidden)
	wantError(t, h.Op(dev, "catalog.activate", nil), http.StatusForbidden, dropapi.CodeForbidden)
	for i := range 2 {
		res := h.Op(admin, "catalog.activate", nil)
		if res.Status != http.StatusOK || res.Result["enabled"] != true {
			t.Fatalf("catalog.activate call %d: status=%d raw=%s", i+1, res.Status, res.Raw)
		}
	}
	if got := countRows(h, "SELECT COUNT(*) FROM events WHERE action='catalog.activate'"); got != 2 {
		t.Fatalf("expected 2 catalog.activate events, got %d", got)
	}
	if got := countRows(h, "SELECT COUNT(*) FROM upload_links WHERE used_at=''"); got != 0 {
		t.Fatalf("unused upload_links survived activation: %d", got)
	}
	if got := countRows(h, "SELECT COUNT(*) FROM upload_links WHERE used_at!=''"); got != 1 {
		t.Fatalf("used upload_links altered by activation: %d", got)
	}
	if got := countRows(h, "SELECT COUNT(*) FROM drop_manifest_uploads"); got != 0 {
		t.Fatalf("drop_manifest_uploads survived activation: %d", got)
	}

	checkActiveSurface := func(inst *droptest.Hosted, token string) {
		t.Helper()
		w := inst.Request(http.MethodGet, "/api/bundle/auth-mode", "", "")
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Drop-Catalog") != "official" {
			t.Fatalf("active auth-mode: %d headers=%v", w.Code, w.Header())
		}
		if w := inst.Request(http.MethodGet, "/deploy?name=demo", "", ""); w.Code != http.StatusFound || w.Header().Get("Location") != "/#/catalog" {
			t.Fatalf("active /deploy: %d location=%q", w.Code, w.Header().Get("Location"))
		}
		meResp := inst.Request(http.MethodGet, dropapi.MeRoute, token, "")
		if meResp.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", dropapi.MeRoute, meResp.Code, meResp.Body)
		}
		var me dropapi.Me
		if err := json.Unmarshal(meResp.Body.Bytes(), &me); err != nil {
			t.Fatal(err)
		}
		if !me.OfficialCatalog || !me.ReleaseSelection {
			t.Fatalf("GET %s: expected official_catalog=true and release_selection=true, got %+v", dropapi.MeRoute, me)
		}
	}

	// c) Immediately after empty activation.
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
	wantError(t, h.Op(alice, "catalog.install", map[string]any{"product": "crew", "name": "Workspace", "multiplier": 1}), http.StatusConflict, "release_unavailable")

	// LegacyDeployment() ops are refused for both developer and user accounts.
	wantError(t, h.Op(dev, "app.create", map[string]any{"name": "Legacy2", "slug": "legacy-2"}), http.StatusForbidden, dropapi.CodeForbidden)
	wantError(t, h.Op(alice, "app.create", map[string]any{"name": "Legacy3", "slug": "legacy-3"}), http.StatusForbidden, dropapi.CodeForbidden)
	wantError(t, h.Op(dev, "beta.import_url", map[string]any{"url": "https://example.test/file"}), http.StatusForbidden, dropapi.CodeForbidden)
	wantError(t, h.Op(dev, "beta.probe_upload", map[string]any{"sha256": sha(droptest.ELF(4096, 13))}), http.StatusForbidden, dropapi.CodeForbidden)
	wantError(t, h.Op(dev, "release.upload_link", map[string]any{"app": legacyApp["id"]}), http.StatusForbidden, dropapi.CodeForbidden)

	// developer.submit remains available to developer accounts after empty activation.
	const commitURL = "https://github.com/example/product/commit/0123456789abcdef0123456789abcdef01234567"
	h.MustOp(dev, "developer.submit", map[string]string{"commit_url": commitURL})

	// d) Restart persistence on the same database without re-calling catalog.activate.
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "official-node", "pool": "beta"})
	snapshot := filepath.Join(t.TempDir(), "drop.db")
	h.Snapshot(snapshot)
	restarted := droptest.NewHosted(t, droptest.Options{
		Database:    snapshot,
		ProbeSocket: sock,
		Secrets:     h.Secrets,
		Releases:    h.Releases,
	})
	var persistedEnabled bool
	if err := restarted.App.DB().NewQuery("SELECT enabled FROM drop_official_config WHERE id=1").Row(&persistedEnabled); err != nil || !persistedEnabled {
		t.Fatalf("persisted drop_official_config.enabled = %v, err = %v", persistedEnabled, err)
	}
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
		"product":    "crew",
		"name":       "First Workspace",
		"multiplier": 1,
	}))
	if installed["official_product"] != "crew" || installed["beta_sha256"] != digest {
		t.Fatalf("post-publish catalog.install: %v", installed)
	}
}
