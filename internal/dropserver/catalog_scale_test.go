package dropserver_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func newSyntheticCatalogApp(col *core.Collection, ownerID, slug, product, target string) *core.Record {
	rec := core.NewRecord(col)
	id := fmt.Sprintf("crewinst%07s", slug[len(slug)-1:])
	rec.Load(map[string]any{
		"id":               id,
		"owner":            ownerID,
		"name":             slug,
		"slug":             slug,
		"nib_app_id":       "d-" + id,
		"volume_id":        "d-" + id + "-vol",
		"desired_state":    "on-request",
		"start_state":      "on-request",
		"idle_timeout_ms":  300000,
		"vcpu":             1,
		"memory_mib":       256,
		"disk_mib":         2048,
		"http_port":        8080,
		"executable_name":  product,
		"health_kind":      "tcp",
		"deployment_seq":   1,
		"official_product": product,
		"official_target":  target,
	})
	return rec
}

func TestCatalogPublishRejectsIncompatibleManifest(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "probe.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: sock})
	admin := h.Token(h.Owner())

	stageManifest := func(product, version string, seed byte, port int) string {
		t.Helper()
		body := droptest.ELF(4096, seed)
		digest := sha(body)
		path := h.MustOp(admin, "catalog.upload", map[string]any{
			"product":    product,
			"version":    version,
			"commit_url": "https://github.com/example/product/commit/" + digest[:40],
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
				m := fmt.Sprintf(`{"schema":"drop.manifest/v1","app":%q,"version":%q,"http_port":%d,"health":"tcp","minimum":{"memory_mib":256,"cpu_quarters":1,"disk_mib":1024}}`, product, version, port)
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
		return digest
	}

	v1 := stageManifest("ledger", "1.0.0", 11, 8080)
	h.MustOp(admin, "catalog.publish", map[string]any{"sha256": v1, "prefix": "ledger"})

	// Changing http_port on the same product breaks in-place upgrades and must be rejected at publish time.
	v2Breaking := stageManifest("ledger", "2.0.0", 12, 9090)
	wantError(t, h.Op(admin, "catalog.publish", map[string]any{"sha256": v2Breaking}), 409, "incompatible_release")

	// Publishing the breaking version as a new catalog app (ledger-v2) succeeds cleanly.
	v2NewApp := stageManifest("ledger-v2", "2.0.0", 13, 9090)
	h.MustOp(admin, "catalog.publish", map[string]any{"sha256": v2NewApp, "prefix": "ledger-v2"})
}

func TestCatalogAppsAndReleasesScaleAndIsolation(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	admin := h.Token(h.Owner())
	aliceRec, alice := h.User("alice@example.test", "user")
	_, dev := h.User("dev@example.test", "developer")

	// Bulk-seed 120 apps and 1,000 releases for "crew" (998 previous + 1 current + 1 staged)
	// plus 1 retired app and 1 staged-only app to exercise pagination, filtering, and counts at scale.
	var crewCurrent, crewOld500, crewStaged string
	if err := h.App.RunInTransaction(func(tx core.App) error {
		for i := 1; i <= 1000; i++ {
			digest := fmt.Sprintf("%064x", 100000+i)
			version := fmt.Sprintf("0.45.%d", i)
			published := int64(1700000000 + i)
			archived := 1
			if i == 999 {
				archived = 0
				crewCurrent = digest
			} else if i == 1000 {
				published = 0
				archived = 0
				crewStaged = digest
			} else if i == 500 {
				crewOld500 = digest
			}
			if _, err := tx.DB().NewQuery(`INSERT INTO drop_official_releases(digest,product,version,size,min_size,published,archived,commit_url,built_by)
				VALUES({:d},'crew',{:v},83256934,2,{:p},{:a},{:c},{:b})`).Bind(dbx.Params{
				"d": digest, "v": version, "p": published, "a": archived,
				"c": "https://github.com/example/crew/commit/" + digest[:40], "b": h.Owner().Id,
			}).Execute(); err != nil {
				return err
			}
		}
		for i := 1; i <= 119; i++ {
			product := fmt.Sprintf("app-%03d", i)
			prefix := fmt.Sprintf("p%03d", i)
			digest := fmt.Sprintf("%064x", 200000+i)
			published := int64(1700002000 + i)
			archived := 0
			if i == 118 {
				archived = 1 // retired app
			} else if i == 119 {
				published = 0 // staged-only app
			}
			if published > 0 {
				if _, err := tx.DB().NewQuery("INSERT INTO drop_official_products(product,prefix) VALUES({:p},{:px})").
					Bind(dbx.Params{"p": product, "px": prefix}).Execute(); err != nil {
					return err
				}
			}
			if _, err := tx.DB().NewQuery(`INSERT INTO drop_official_releases(digest,product,version,size,min_size,published,archived,commit_url,built_by)
				VALUES({:d},{:p},'1.0.0',20971520,1,{:pub},{:arch},{:c},{:b})`).Bind(dbx.Params{
				"d": digest, "p": product, "pub": published, "arch": archived,
				"c": "https://github.com/example/" + product + "/commit/" + digest[:40], "b": h.Owner().Id,
			}).Execute(); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Create 3 synthetic Crew installs: 1 on current (999) and 2 on old version 500.
	appsCol, err := h.App.FindCollectionByNameOrId("apps")
	if err != nil {
		t.Fatal(err)
	}
	for idx, target := range []string{crewCurrent, crewOld500, crewOld500} {
		rec := newSyntheticCatalogApp(appsCol, aliceRec.Id, fmt.Sprintf("crew-inst-%d", idx), "crew", target)
		if err := h.App.Save(rec); err != nil {
			t.Fatal(err)
		}
	}

	// Isolation: non-admins cannot call catalog.releases or use admin filters/sorts on catalog.apps.
	for _, token := range []string{alice, dev} {
		wantError(t, h.Op(token, "catalog.releases", map[string]any{"product": "crew"}), 403, dropapi.CodeForbidden)
		wantError(t, h.Op(token, "catalog.apps", map[string]any{"status": "staged"}), 403, dropapi.CodeForbidden)
		wantError(t, h.Op(token, "catalog.apps", map[string]any{"status": "retired"}), 403, dropapi.CodeForbidden)
		wantError(t, h.Op(token, "catalog.apps", map[string]any{"sort": "installs"}), 403, dropapi.CodeForbidden)
		wantError(t, h.Op(token, "catalog.apps", map[string]any{"sort": "behind"}), 403, dropapi.CodeForbidden)
		// Non-admin catalog.apps sees only active products (118 active: crew + app-001..117) and no tenant stats.
		pub := h.MustOp(token, "catalog.apps", map[string]any{"limit": 25, "offset": 0})
		if int(pub["total"].(float64)) != 118 {
			t.Fatalf("non-admin total apps = %v, want 118", pub["total"])
		}
		if _, hasSummary := pub["summary"]; hasSummary {
			t.Fatal("non-admin catalog.apps leaked admin summary")
		}
		first := pub["apps"].([]any)[0].(map[string]any)
		for _, forbiddenField := range []string{"active_installs", "behind_count", "staged_count", "total_releases"} {
			if _, ok := first[forbiddenField]; ok {
				t.Fatalf("non-admin catalog.apps leaked %s: %v", forbiddenField, first)
			}
		}
	}

	// Admin catalog.apps sees all 120 apps, paginated, with accurate summary and install counts.
	page1 := h.MustOp(admin, "catalog.apps", map[string]any{"limit": 25, "offset": 0})
	if int(page1["total"].(float64)) != 120 || len(page1["apps"].([]any)) != 25 {
		t.Fatalf("admin catalog.apps page1: total=%v len=%d", page1["total"], len(page1["apps"].([]any)))
	}
	summary := page1["summary"].(map[string]any)
	if int(summary["total_apps"].(float64)) != 120 ||
		int(summary["active_apps"].(float64)) != 118 ||
		int(summary["staged_apps"].(float64)) != 2 ||
		int(summary["retired_apps"].(float64)) != 2 ||
		int(summary["total_releases"].(float64)) != 1119 {
		t.Fatalf("unexpected summary: %v", summary)
	}

	// Search & sort by installs puts crew first with 3 active installs and 2 behind current.
	crewSearch := h.MustOp(admin, "catalog.apps", map[string]any{"search": "crew", "sort": "installs"})
	crewRow := crewSearch["apps"].([]any)[0].(map[string]any)
	if crewRow["product"] != "crew" ||
		int(crewRow["active_installs"].(float64)) != 3 ||
		int(crewRow["behind_count"].(float64)) != 2 ||
		int(crewRow["staged_count"].(float64)) != 1 ||
		int(crewRow["total_releases"].(float64)) != 1000 {
		t.Fatalf("unexpected crew app row: %v", crewRow)
	}

	// Admin catalog.releases on crew (1,000 releases): in_use defaults to just 3 rows (staged + current + v500).
	inUse := h.MustOp(admin, "catalog.releases", map[string]any{"product": "crew", "state": "in_use", "limit": 25})
	if int(inUse["total"].(float64)) != 3 {
		t.Fatalf("crew in_use total = %v, want 3", inUse["total"])
	}
	counts := inUse["counts"].(map[string]any)
	if int(counts["all"].(float64)) != 1000 || int(counts["previous"].(float64)) != 998 || int(counts["staged"].(float64)) != 1 || int(counts["current"].(float64)) != 1 {
		t.Fatalf("unexpected crew counts: %v", counts)
	}
	// Verify pagination through all 1,000 releases and SHA-256 search.
	allPage := h.MustOp(admin, "catalog.releases", map[string]any{"product": "crew", "state": "all", "limit": 25, "offset": 975})
	if int(allPage["total"].(float64)) != 1000 || len(allPage["releases"].([]any)) != 25 {
		t.Fatalf("crew page 40: total=%v len=%d", allPage["total"], len(allPage["releases"].([]any)))
	}
	shaHit := h.MustOp(admin, "catalog.releases", map[string]any{"search": crewOld500[len(crewOld500)-8:]})
	if int(shaHit["total"].(float64)) != 1 || shaHit["releases"].([]any)[0].(map[string]any)["sha256"] != crewOld500 {
		t.Fatalf("global sha lookup failed: %v", shaHit)
	}
	if inUse["staged"].([]any)[0].(map[string]any)["sha256"] != crewStaged {
		t.Fatalf("expected pinned staged release %s, got %v", crewStaged, inUse["staged"])
	}

	// Verify catalog.list single-product lookup returns 1 row (for WorkspaceDetail).
	one := h.MustOp(alice, "catalog.list", map[string]any{"product": "crew"})["releases"].([]any)
	if len(one) != 1 || one[0].(map[string]any)["sha256"] != crewCurrent {
		t.Fatalf("single-product catalog.list: %v", one)
	}
}
