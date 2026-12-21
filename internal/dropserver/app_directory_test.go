package dropserver_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/leakscan"
)

func TestAppDirectoryScaleFiltersPaginationAndRBAC(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	adminTok := h.Token(h.Owner())
	devRec, devTok := h.User("dir-dev@example.test", "developer")
	userRec, userTok := h.User("dir-user@example.test", "user")

	// Non-admins are strictly forbidden from app.directory.
	wantError(t, h.Op(userTok, "app.directory", nil), http.StatusForbidden, dropapi.CodeForbidden)
	wantError(t, h.Op(devTok, "app.directory", nil), http.StatusForbidden, dropapi.CodeForbidden)

	// Create a node so we can verify node filter + node facet.
	h.MustOp(adminTok, "node.create", map[string]any{"name": "dir-node-1", "host_id": "host-dir-1"})

	// 1. Catalog app owned by standard user (2x, placed on dir-node-1).
	catAppID := newApp(t, h, devTok, "zeta-atlas")
	catRec, err := h.App.FindRecordById("apps", catAppID)
	if err != nil {
		t.Fatal(err)
	}
	catRec.Set("name", "Zeta Atlas")
	catRec.Set("owner", userRec.Id)
	catRec.Set("official_product", "atlas")
	catRec.Set("official_version", "0.29.1")
	catRec.Set("memory_mib", 512)
	catRec.Set("disk_mib", 4096)
	if err := h.App.Save(catRec); err != nil {
		t.Fatal(err)
	}
	h.MustOp(adminTok, "placement.set", map[string]any{"app": catAppID, "node": "dir-node-1"})

	// 2. Active custom app owned by developer (1x, with secret + open incident).
	custom1 := newApp(t, h, devTok, "alpha-custom")
	c1Rec, _ := h.App.FindRecordById("apps", custom1)
	c1Rec.Set("name", "Alpha Custom")
	c1Rec.Set("developer_private", true)
	c1Rec.Set("memory_mib", 256)
	c1Rec.Set("disk_mib", 2048)
	if err := h.App.Save(c1Rec); err != nil {
		t.Fatal(err)
	}
	const secretSentinel = "dir-secret-never-leak-998877"
	h.MustOp(devTok, "secret.set", map[string]any{"app": custom1, "name": "API_TOKEN", "value": secretSentinel})
	now := time.Now().UTC().Unix()
	if _, err := h.App.DB().NewQuery(`INSERT INTO drop_incidents
		(id, dedup_key, origin, owner, kind, severity, status, app, app_slug, summary, detail_json, count, first_seen, last_seen)
		VALUES ('dirinc000000001', {:key}, 'custom', {:owner}, 'app_crash', 'warning', 'open', {:app}, 'alpha-custom', 'custom crash', '{}', 1, {:now}, {:now})`).
		Bind(dbx.Params{"key": "app_crash:" + custom1, "owner": devRec.Id, "app": custom1, "now": now}).Execute(); err != nil {
		t.Fatal(err)
	}

	// 3. Suspended custom app owned by developer (4x).
	custom2 := newApp(t, h, devTok, "beta-suspended")
	c2Rec, _ := h.App.FindRecordById("apps", custom2)
	c2Rec.Set("name", "Beta Suspended")
	c2Rec.Set("developer_private", true)
	c2Rec.Set("memory_mib", 1024)
	c2Rec.Set("disk_mib", 8192)
	if err := h.App.Save(c2Rec); err != nil {
		t.Fatal(err)
	}
	h.MustOp(adminTok, "app.suspend", map[string]any{"app": custom2, "suspended": true, "reason": "abuse review"})

	// 4. Archived custom app owned by developer.
	custom3 := newApp(t, h, devTok, "gamma-archived")
	c3Rec, _ := h.App.FindRecordById("apps", custom3)
	c3Rec.Set("name", "Gamma Archived")
	c3Rec.Set("developer_private", true)
	if err := h.App.Save(c3Rec); err != nil {
		t.Fatal(err)
	}
	h.MustOp(devTok, "app.archive", map[string]any{"app": custom3})

	// Default directory returns non-archived fleet (3 apps) + accurate fleet summary.
	raw := h.MustOp(adminTok, "app.directory", map[string]any{"limit": 2, "offset": 0})
	rawBytes, _ := json.Marshal(raw)
	leakscan.Require(t,
		[]leakscan.Sentinel{{Label: "API_TOKEN", Value: secretSentinel}},
		leakscan.Bytes("app.directory", rawBytes),
	)
	page1 := decodeMap[dropapi.AppDirectoryResult](t, raw)
	if page1.Total != 3 || len(page1.Apps) != 2 {
		t.Fatalf("expected total=3 len=2 on page 1, got total=%d len=%d", page1.Total, len(page1.Apps))
	}
	if page1.Summary.Total != 3 || page1.Summary.Catalog != 1 || page1.Summary.Custom != 2 || page1.Summary.Suspended != 1 || page1.Summary.Archived != 1 || page1.Summary.WithIncidents != 1 {
		t.Fatalf("unexpected fleet summary: %+v", page1.Summary)
	}
	if len(page1.Summary.Products) != 1 || page1.Summary.Products[0] != "atlas" {
		t.Fatalf("expected atlas product facet, got %+v", page1.Summary.Products)
	}
	if len(page1.Summary.Nodes) != 1 || page1.Summary.Nodes[0] != "dir-node-1" {
		t.Fatalf("expected dir-node-1 node facet, got %+v", page1.Summary.Nodes)
	}

	// Page 2 returns the 3rd active row.
	page2 := decodeMap[dropapi.AppDirectoryResult](t, h.MustOp(adminTok, "app.directory", map[string]any{"limit": 2, "offset": 2}))
	if page2.Total != 3 || len(page2.Apps) != 1 {
		t.Fatalf("expected total=3 len=1 on page 2, got total=%d len=%d", page2.Total, len(page2.Apps))
	}

	// Category + product + node filters.
	onlyCustom := decodeMap[dropapi.AppDirectoryResult](t, h.MustOp(adminTok, "app.directory", map[string]any{"category": "custom"}))
	if onlyCustom.Total != 2 {
		t.Fatalf("expected 2 active custom apps, got %d", onlyCustom.Total)
	}
	onlyCatalog := decodeMap[dropapi.AppDirectoryResult](t, h.MustOp(adminTok, "app.directory", map[string]any{"category": "catalog", "product": "atlas", "node": "dir-node-1"}))
	if onlyCatalog.Total != 1 || onlyCatalog.Apps[0].ID != catAppID {
		t.Fatalf("expected 1 catalog atlas app on dir-node-1, got %+v", onlyCatalog.Apps)
	}
	onlyUnplaced := decodeMap[dropapi.AppDirectoryResult](t, h.MustOp(adminTok, "app.directory", map[string]any{"node": "unplaced"}))
	if onlyUnplaced.Total != 2 {
		t.Fatalf("expected 2 unplaced custom apps, got %d", onlyUnplaced.Total)
	}

	// Status filters: suspended, incidents, archived.
	onlySusp := decodeMap[dropapi.AppDirectoryResult](t, h.MustOp(adminTok, "app.directory", map[string]any{"status": "suspended"}))
	if onlySusp.Total != 1 || onlySusp.Apps[0].ID != custom2 || !onlySusp.Apps[0].AdminSuspended || onlySusp.Apps[0].AdminSuspendedReason != "abuse review" {
		t.Fatalf("expected custom2 in suspended filter, got %+v", onlySusp.Apps)
	}
	onlyInc := decodeMap[dropapi.AppDirectoryResult](t, h.MustOp(adminTok, "app.directory", map[string]any{"status": "incidents"}))
	if onlyInc.Total != 1 || onlyInc.Apps[0].ID != custom1 || onlyInc.Apps[0].OpenIncidents != 1 {
		t.Fatalf("expected custom1 in incidents filter, got %+v", onlyInc.Apps)
	}
	onlyArch := decodeMap[dropapi.AppDirectoryResult](t, h.MustOp(adminTok, "app.directory", map[string]any{"status": "archived"}))
	if onlyArch.Total != 1 || onlyArch.Apps[0].ID != custom3 || !onlyArch.Apps[0].Archived {
		t.Fatalf("expected custom3 in archived filter, got %+v", onlyArch.Apps)
	}

	// Owner filter (by email & by ID) and search filter.
	byOwnerEmail := decodeMap[dropapi.AppDirectoryResult](t, h.MustOp(adminTok, "app.directory", map[string]any{"owner": "dir-user@example.test"}))
	if byOwnerEmail.Total != 1 || byOwnerEmail.Apps[0].ID != catAppID {
		t.Fatalf("expected user's catalog app by owner email, got %+v", byOwnerEmail.Apps)
	}
	byOwnerID := decodeMap[dropapi.AppDirectoryResult](t, h.MustOp(adminTok, "app.directory", map[string]any{"owner": userRec.Id}))
	if byOwnerID.Total != 1 || byOwnerID.Apps[0].ID != catAppID {
		t.Fatalf("expected user's catalog app by owner ID, got %+v", byOwnerID.Apps)
	}
	bySearch := decodeMap[dropapi.AppDirectoryResult](t, h.MustOp(adminTok, "app.directory", map[string]any{"search": "zeta"}))
	if bySearch.Total != 1 || bySearch.Apps[0].ID != catAppID {
		t.Fatalf("expected search='zeta' to match Zeta Atlas, got %+v", bySearch.Apps)
	}

	// Sort by size_desc puts 4x (custom2) first; incidents_desc puts custom1 first; name puts Alpha Custom first.
	bySize := decodeMap[dropapi.AppDirectoryResult](t, h.MustOp(adminTok, "app.directory", map[string]any{"sort": "size_desc"}))
	if len(bySize.Apps) < 3 || bySize.Apps[0].ID != custom2 {
		t.Fatalf("expected 4x custom2 first on sort=size_desc, got %+v", bySize.Apps)
	}
	byIncSort := decodeMap[dropapi.AppDirectoryResult](t, h.MustOp(adminTok, "app.directory", map[string]any{"sort": "incidents_desc"}))
	if len(byIncSort.Apps) < 3 || byIncSort.Apps[0].ID != custom1 {
		t.Fatalf("expected custom1 first on sort=incidents_desc, got %+v", byIncSort.Apps)
	}
	byName := decodeMap[dropapi.AppDirectoryResult](t, h.MustOp(adminTok, "app.directory", map[string]any{"sort": "name"}))
	if len(byName.Apps) < 3 || byName.Apps[0].ID != custom1 {
		t.Fatalf("expected Alpha Custom first on sort=name, got %+v", byName.Apps)
	}

	// Invalid filter or sort returns 400.
	wantError(t, h.Op(adminTok, "app.directory", map[string]any{"category": "bogus"}), http.StatusBadRequest, dropapi.CodeInvalidInput)
	wantError(t, h.Op(adminTok, "app.directory", map[string]any{"sort": "bogus"}), http.StatusBadRequest, dropapi.CodeInvalidInput)
}
