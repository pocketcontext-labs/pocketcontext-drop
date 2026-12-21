package dropserver_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-core/wakestream"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/leakscan"
)

func authNodeForMemoryTest(t *testing.T, h *droptest.Hosted, ownerTok, name, hostID string) string {
	t.Helper()
	res := h.MustOp(ownerTok, "node.create", map[string]any{"name": name, "host_id": hostID})
	pw := res["password"].(string)
	w := h.Request(http.MethodPost, dropapi.NodeAuthRoute, "", `{"identity":`+jsonString(name)+`,"password":`+jsonString(pw)+`}`)
	if w.Code != http.StatusOK {
		t.Fatalf("node auth %s failed: %d %s", name, w.Code, w.Body)
	}
	var body struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return body.Token
}

func postMemoryReport(t *testing.T, h *droptest.Hosted, nodeTok, hostID string, apps []dropapi.AppReport, now time.Time) *dropapi.ReportResult {
	t.Helper()
	rep := dropapi.Report{
		Schema:           dropapi.ReportSchema,
		HostID:           hostID,
		AgentVersion:     "0.44.0",
		DesiredSeq:       1,
		AcceptedRevision: "drop-1-abcdef123456",
		Nibrunner: &dropapi.HostReport{
			State:       "ready",
			ReportedAt:  now.UTC().Format(time.RFC3339),
			Capacity:    map[string]any{"vcpuCount": 8, "memoryMib": 16384, "cacheBytes": 100 << 30},
			Allocatable: map[string]any{"vcpuCount": 8, "memoryMib": 16384, "cacheBytes": 100 << 30},
			Versions:    map[string]any{"tenantMemory": true},
		},
		Apps: apps,
	}
	raw, _ := json.Marshal(rep)
	w := h.Request(http.MethodPost, dropapi.AgentReportRoute, nodeTok, string(raw))
	if w.Code != http.StatusOK {
		t.Fatalf("node report failed: %d %s", w.Code, w.Body)
	}
	var res dropapi.ReportResult
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	return &res
}

func TestAppMemoryTelemetryIsolationIncidentsAndLeakscan(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	ownerTok := h.Token(h.Owner())
	_, devTok := h.User("dev@example.test", "developer")
	_, otherDevTok := h.User("other-dev@example.test", "developer")
	userRec, userTok := h.User("plain-user@example.test", "user")

	n1Tok := authNodeForMemoryTest(t, h, ownerTok, "node-mem-1", "host-mem-1")
	n2Tok := authNodeForMemoryTest(t, h, ownerTok, "node-mem-2", "host-mem-2")

	// 1. Standard user app (non-private, placed on node-mem-1, 1x tier).
	userAppID := newApp(t, h, devTok, "managed-user-app")
	userAppRec, err := h.App.FindRecordById("apps", userAppID)
	if err != nil {
		t.Fatal(err)
	}
	userAppRec.Set("owner", userRec.Id)
	userAppRec.Set("memory_mib", 256)
	userAppRec.Set("disk_mib", 2048)
	userAppRec.Set("official_product", "forms")
	userAppRec.Set("official_version", "0.5.3")
	if err := h.App.Save(userAppRec); err != nil {
		t.Fatal(err)
	}
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": userAppID, "node": "node-mem-1"})

	// 2. Second catalog app of the same product+version to verify product_memory_oom aggregation.
	userApp2ID := newApp(t, h, devTok, "managed-user-app-2")
	userApp2Rec, _ := h.App.FindRecordById("apps", userApp2ID)
	userApp2Rec.Set("memory_mib", 256)
	userApp2Rec.Set("disk_mib", 2048)
	userApp2Rec.Set("official_product", "forms")
	userApp2Rec.Set("official_version", "0.5.3")
	if err := h.App.Save(userApp2Rec); err != nil {
		t.Fatal(err)
	}
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": userApp2ID, "node": "node-mem-1"})

	// 3. Developer-private custom app (1x tier, with secret sentinel for leakscan).
	privAppID := newApp(t, h, devTok, "dev-private-mem")
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": privAppID, "node": "node-mem-1"})
	privRec, _ := h.App.FindRecordById("apps", privAppID)
	privRec.Set("developer_private", true)
	privRec.Set("private_tiered", true)
	privRec.Set("memory_mib", 256)
	privRec.Set("disk_mib", 2048)
	if err := h.App.Save(privRec); err != nil {
		t.Fatal(err)
	}
	const secretSentinel = "super-secret-memory-sentinel-99887766"
	h.MustOp(devTok, "secret.set", map[string]any{"app": privAppID, "name": "API_KEY", "value": secretSentinel})
	privRec, _ = h.App.FindRecordById("apps", privAppID)
	privDep := "d-" + privAppID + "-dep-" + itoa(privRec.GetInt("deployment_seq"))

	// Tombstone with memory must be rejected (400).
	badRep := dropapi.Report{
		Schema:           dropapi.ReportSchema,
		HostID:           "host-mem-1",
		AgentVersion:     "0.44.0",
		DesiredSeq:       1,
		AcceptedRevision: "drop-1-abcdef123456",
		Apps: []dropapi.AppReport{{
			AppID:     "d-" + userAppID,
			Phase:     "stopped",
			Tombstone: true,
			Memory: &dropapi.AppMemoryTelemetry{
				DeploymentID: "d-" + userAppID + "-dep-1",
				Source:       dropapi.MemorySourceCgroupV2,
				CurrentMiB:   64,
				PeakMiB:      64,
				LimitMiB:     213,
				MeasuredAt:   now.Format(time.RFC3339),
			},
		}},
	}
	rawBad, _ := json.Marshal(badRep)
	if w := h.Request(http.MethodPost, dropapi.AgentReportRoute, n1Tok, string(rawBad)); w.Code != http.StatusBadRequest {
		t.Fatalf("tombstone with memory: status=%d, want 400 (%s)", w.Code, w.Body)
	}

	// Node N2 attempting to report memory for apps placed on N1 is ignored.
	spoofRes := postMemoryReport(t, h, n2Tok, "host-mem-2", []dropapi.AppReport{{
		AppID:        "d-" + userAppID,
		DeploymentID: "d-" + userAppID + "-dep-1",
		Phase:        "running",
		Memory: &dropapi.AppMemoryTelemetry{
			DeploymentID:        "d-" + userAppID + "-dep-1",
			Source:              dropapi.MemorySourceCgroupV2,
			CurrentMiB:          200,
			PeakMiB:             210,
			LimitMiB:            213,
			OOMKills:            5,
			ActiveSampleSeconds: 120,
			MeasuredAt:          now.Format(time.RFC3339),
		},
	}}, now)
	if len(spoofRes.Ignored) != 1 || spoofRes.Ignored[0] != "d-"+userAppID {
		t.Fatalf("expected N2 spoof to be ignored, got %+v", spoofRes)
	}

	// N1 reports OOM on userAppID, userApp2ID, and privAppID.
	postMemoryReport(t, h, n1Tok, "host-mem-1", []dropapi.AppReport{
		{
			AppID:        "d-" + userAppID,
			DeploymentID: "d-" + userAppID + "-dep-1",
			Phase:        "running",
			Memory: &dropapi.AppMemoryTelemetry{
				DeploymentID:        "d-" + userAppID + "-dep-1",
				Source:              dropapi.MemorySourceCgroupV2,
				CurrentMiB:          195,
				PeakMiB:             208,
				LimitMiB:            213,
				OOMKills:            1,
				MajorFaults:         500,
				ActiveSampleSeconds: 180,
				MeasuredAt:          now.Format(time.RFC3339),
			},
		},
		{
			AppID:        "d-" + userApp2ID,
			DeploymentID: "d-" + userApp2ID + "-dep-1",
			Phase:        "running",
			Memory: &dropapi.AppMemoryTelemetry{
				DeploymentID:        "d-" + userApp2ID + "-dep-1",
				Source:              dropapi.MemorySourceCgroupV2,
				CurrentMiB:          190,
				PeakMiB:             205,
				LimitMiB:            213,
				OOMKills:            2,
				ActiveSampleSeconds: 180,
				MeasuredAt:          now.Format(time.RFC3339),
			},
		},
		{
			AppID:        "d-" + privAppID,
			DeploymentID: privDep,
			Phase:        "running",
			Memory: &dropapi.AppMemoryTelemetry{
				DeploymentID:        privDep,
				Source:              dropapi.MemorySourceCgroupV2,
				CurrentMiB:          198,
				PeakMiB:             210,
				LimitMiB:            213,
				OOMKills:            1,
				ActiveSampleSeconds: 120,
				MeasuredAt:          now.Format(time.RFC3339),
			},
		},
	}, now)

	// Standard user MUST NOT see memory telemetry on app.get, app.status, or usage.get.
	userGet := decodeMap[dropapi.AppDetail](t, h.MustOp(userTok, "app.get", map[string]any{"app": userAppID}))
	if userGet.Memory != nil {
		t.Fatalf("standard user received memory telemetry on app.get: %+v", userGet.Memory)
	}
	userStatus := decodeMap[dropapi.Status](t, h.MustOp(userTok, "app.status", map[string]any{"app": userAppID}))
	if userStatus.Memory != nil {
		t.Fatalf("standard user received memory telemetry on app.status: %+v", userStatus.Memory)
	}
	userUsage := decodeMap[dropapi.Usage](t, h.MustOp(userTok, "usage.get", map[string]any{"app": userAppID}))
	if userUsage.Memory != nil {
		t.Fatalf("standard user received memory telemetry on usage.get: %+v", userUsage.Memory)
	}

	// Admin DOES see memory telemetry on non-private userAppID across app.get, app.status, usage.get.
	adminGet := decodeMap[dropapi.AppDetail](t, h.MustOp(ownerTok, "app.get", map[string]any{"app": userAppID}))
	if adminGet.Memory == nil || adminGet.Memory.Recommendation.Status != dropapi.MemoryStatusUpsize || adminGet.Memory.Recommendation.RecommendedTier != 2 {
		t.Fatalf("admin app.get expected upsize->2x, got %+v", adminGet.Memory)
	}
	adminUsage := decodeMap[dropapi.Usage](t, h.MustOp(ownerTok, "usage.get", map[string]any{"app": userAppID}))
	if adminUsage.Memory == nil || len(adminUsage.Memory.Hourly) != 1 || adminUsage.Memory.OOMKills != 1 {
		t.Fatalf("admin usage.get expected 1 hourly bucket and 1 OOM, got %+v", adminUsage.Memory)
	}

	// Developer sees full memory telemetry + manifest hint on their own developer_private app.
	devGet := decodeMap[dropapi.AppDetail](t, h.MustOp(devTok, "app.get", map[string]any{"app": privAppID}))
	if devGet.Memory == nil || devGet.Memory.Recommendation.Status != dropapi.MemoryStatusUpsize || devGet.Memory.Recommendation.ManifestTierHint != 2 {
		t.Fatalf("developer app.get expected upsize + manifest_tier_hint=2, got %+v", devGet.Memory)
	}
	devStatus := decodeMap[dropapi.Status](t, h.MustOp(devTok, "app.status", map[string]any{"app": privAppID}))
	if devStatus.Memory == nil || devStatus.Memory.OOMKills != 1 {
		t.Fatalf("developer app.status expected memory with oom_kills=1, got %+v", devStatus.Memory)
	}
	devUsage := decodeMap[dropapi.Usage](t, h.MustOp(devTok, "usage.get", map[string]any{"app": privAppID}))
	if devUsage.Memory == nil || len(devUsage.Memory.Hourly) != 1 {
		t.Fatalf("developer usage.get expected hourly series, got %+v", devUsage.Memory)
	}

	// Multi-tenant isolation: other developer and standard user get 404 on custom app;
	// admin CAN read custom app telemetry cleanly.
	for _, tok := range []string{otherDevTok, userTok} {
		for _, op := range []string{"app.get", "app.status", "usage.get"} {
			if r := h.Op(tok, op, map[string]any{"app": privAppID}); r.Status != http.StatusNotFound {
				t.Fatalf("expected 404 for %s on custom app, got %d (%s)", op, r.Status, r.Raw)
			}
		}
	}
	adminPrivGet := decodeMap[dropapi.AppDetail](t, h.MustOp(ownerTok, "app.get", map[string]any{"app": privAppID}))
	if adminPrivGet.Memory == nil || adminPrivGet.Memory.OOMKills != 1 {
		t.Fatalf("admin app.get on custom app expected memory with oom_kills=1, got %+v", adminPrivGet.Memory)
	}

	// Subsequent steady-state report with no new OOM must NOT falsely open app_memory_pressure.
	nextAt := now.Add(60 * time.Second)
	postMemoryReport(t, h, n1Tok, "host-mem-1", []dropapi.AppReport{{
		AppID:        "d-" + userAppID,
		DeploymentID: "d-" + userAppID + "-dep-1",
		Phase:        "running",
		Memory: &dropapi.AppMemoryTelemetry{
			DeploymentID:        "d-" + userAppID + "-dep-1",
			Source:              dropapi.MemorySourceCgroupV2,
			CurrentMiB:          110,
			PeakMiB:             110,
			LimitMiB:            213,
			OOMKills:            1,
			ActiveSampleSeconds: 240,
			MeasuredAt:          nextAt.Format(time.RFC3339),
		},
	}}, nextAt)

	// Admin default incidents (origin="managed"): catalog app_memory_oom + product_memory_oom,
	// ZERO app_memory_pressure false positive on an already-OOM app, and ZERO custom app in managed list or KPIs!
	incList := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"status": "open"}))
	var sawUserOOM, sawUserPressure, sawProductOOM, sawPrivIncident bool
	for _, inc := range incList.Incidents {
		if inc.App == privAppID {
			sawPrivIncident = true
		}
		if inc.Kind == "app_memory_oom" && inc.App == userAppID {
			sawUserOOM = true
		}
		if inc.Kind == "app_memory_pressure" && inc.App == userAppID {
			sawUserPressure = true
		}
		if inc.Kind == "product_memory_oom" && inc.Product == "forms" && inc.ProductVersion == "0.5.3" {
			sawProductOOM = true
		}
	}
	if sawPrivIncident {
		t.Fatalf("custom app should not appear in default managed admin incident list: %+v", incList.Incidents)
	}
	if sawUserPressure {
		t.Fatalf("subsequent report after OOM falsely opened app_memory_pressure: %+v", incList.Incidents)
	}
	if !sawUserOOM || !sawProductOOM {
		t.Fatalf("expected app_memory_oom and product_memory_oom incidents, got %+v", incList.Incidents)
	}
	if incList.Summary.CustomOpen != 1 {
		t.Fatalf("expected summary.custom_open=1 for custom app OOM, got %+v", incList.Summary)
	}

	// Admin origin="custom" shows the custom app OOM with origin="custom" and owner_email.
	adminCustom := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"origin": "custom", "status": "open"}))
	if len(adminCustom.Incidents) != 1 || adminCustom.Incidents[0].App != privAppID || adminCustom.Incidents[0].Origin != dropapi.IncidentOriginCustom || adminCustom.Incidents[0].OwnerEmail != "dev@example.test" {
		t.Fatalf("unexpected admin custom incidents: %+v", adminCustom.Incidents)
	}
	privIncID := adminCustom.Incidents[0].ID

	// Developer owner sees ONLY their own custom app incident, with node/node_name stripped, and can ack/resolve the shared record.
	devInc := decodeMap[dropapi.IncidentListResult](t, h.MustOp(devTok, "incident.list", map[string]any{"status": "open"}))
	if len(devInc.Incidents) != 1 || devInc.Incidents[0].ID != privIncID || devInc.Incidents[0].Node != "" || devInc.Incidents[0].NodeName != "" {
		t.Fatalf("unexpected developer incident list: %+v", devInc.Incidents)
	}
	// Multi-tenant isolation on incidents:
	// - Other developer sees 0 incidents and gets 404 trying to update dev's incident.
	// - Standard user gets 403 on incident.list and incident.update.
	// - Developer gets 404 trying to update a catalog/platform incident, and 403 on node/origin filters.
	otherInc := decodeMap[dropapi.IncidentListResult](t, h.MustOp(otherDevTok, "incident.list", map[string]any{"status": "open"}))
	if len(otherInc.Incidents) != 0 {
		t.Fatalf("other developer saw incidents: %+v", otherInc.Incidents)
	}
	wantError(t, h.Op(otherDevTok, "incident.update", map[string]any{"incident": privIncID, "status": "acknowledged"}), http.StatusNotFound, dropapi.CodeNotFound)
	wantError(t, h.Op(userTok, "incident.list", nil), http.StatusForbidden, dropapi.CodeForbidden)
	wantError(t, h.Op(userTok, "incident.update", map[string]any{"incident": privIncID, "status": "acknowledged"}), http.StatusForbidden, dropapi.CodeForbidden)
	wantError(t, h.Op(devTok, "incident.update", map[string]any{"incident": incList.Incidents[0].ID, "status": "acknowledged"}), http.StatusNotFound, dropapi.CodeNotFound)
	wantError(t, h.Op(devTok, "incident.list", map[string]any{"node": "mem-node-1"}), http.StatusForbidden, dropapi.CodeForbidden)
	wantError(t, h.Op(devTok, "incident.list", map[string]any{"origin": "all"}), http.StatusForbidden, dropapi.CodeForbidden)

	// Developer acknowledges the shared incident; admin immediately sees ack_by on the same record.
	ackRes := decodeMap[dropapi.IncidentResult](t, h.MustOp(devTok, "incident.update", map[string]any{"incident": privIncID, "status": "acknowledged"}))
	if ackRes.Incident.Status != dropapi.IncidentStatusAcknowledged || ackRes.Incident.AckBy != "dev@example.test" || ackRes.Incident.Node != "" || ackRes.Incident.NodeName != "" {
		t.Fatalf("unexpected developer ack result: %+v", ackRes.Incident)
	}
	adminAfterAck := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"origin": "custom", "status": "acknowledged"}))
	if len(adminAfterAck.Incidents) != 1 || adminAfterAck.Incidents[0].AckBy != "dev@example.test" {
		t.Fatalf("admin did not see developer ack on shared record: %+v", adminAfterAck.Incidents)
	}
	// Verify a new custom app OOM does NOT ring admin wakestream.
	var seqBefore uint64
	if broker := wakestream.FromApp(h.App); broker != nil {
		_, seqBefore, _ = broker.Stats(dropapi.WakeTopicIncidents)
	}
	h.MustOp(devTok, "incident.update", map[string]any{"incident": privIncID, "status": "resolved"})
	postMemoryReport(t, h, n1Tok, "host-mem-1", []dropapi.AppReport{{
		AppID:        "d-" + privAppID,
		DeploymentID: "d-" + privAppID + "-dep-1",
		Phase:        "running",
		Memory: &dropapi.AppMemoryTelemetry{
			DeploymentID:        "d-" + privAppID + "-dep-1",
			Source:              dropapi.MemorySourceCgroupV2,
			CurrentMiB:          210,
			PeakMiB:             212,
			LimitMiB:            213,
			OOMKills:            2,
			ActiveSampleSeconds: 960,
			MeasuredAt:          nextAt.Add(30 * time.Second).Format(time.RFC3339),
		},
	}}, nextAt.Add(30*time.Second))
	if broker := wakestream.FromApp(h.App); broker != nil {
		_, seqAfter, _ := broker.Stats(dropapi.WakeTopicIncidents)
		if seqAfter != seqBefore {
			t.Fatalf("custom app incident rang admin wakestream: seq %d -> %d", seqBefore, seqAfter)
		}
	}

	// Private tables must not be reachable on records API.
	for _, tbl := range []string{"drop_app_memory_hourly", "drop_app_memory_cursors"} {
		w := routerGet(h, "/api/collections/"+tbl+"/records", ownerTok)
		if w.Code != http.StatusNotFound {
			t.Fatalf("private table %s returned %d on records API, want 404", tbl, w.Code)
		}
	}

	// Leakscan: secret sentinel never appears in DB, memory responses, or incidents.
	devRaw, _ := json.Marshal(devUsage)
	incRaw, _ := json.Marshal(incList)
	leakscan.Require(t,
		[]leakscan.Sentinel{{Label: "API_KEY", Value: secretSentinel}},
		leakscan.DB("db", h.App.DB()),
		leakscan.Bytes("usage.get", devRaw),
		leakscan.Bytes("incident.list", incRaw),
	)
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
