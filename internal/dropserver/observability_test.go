package dropserver_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	sqlite3 "github.com/mattn/go-sqlite3"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/leakscan"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/usage"
)

func postObsReport(t *testing.T, h *droptest.Hosted, nodeTok, hostID string, hs *dropapi.HostServicesReport, apps []dropapi.AppReport, now time.Time) {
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
		HostServices: hs,
		Apps:         apps,
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	w := h.Request(http.MethodPost, dropapi.AgentReportRoute, nodeTok, string(raw))
	if w.Code != http.StatusOK {
		t.Fatalf("report failed: %d %s", w.Code, w.Body)
	}
}

func TestObservabilityHostS3SMTPAndRuntimeIncidents(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	ownerTok := h.Token(h.Owner())
	_, devTok := h.User("obs-dev@example.test", "developer")
	nodeTok := authNodeForMemoryTest(t, h, ownerTok, "obs-node", "host-obs-1")

	app1ID := newApp(t, h, devTok, "obs-public")
	app2ID := newApp(t, h, devTok, "obs-private")
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": app1ID, "node": "obs-node"})
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": app2ID, "node": "obs-node"})

	appRec1, err := h.App.FindRecordById("apps", app1ID)
	if err != nil {
		t.Fatal(err)
	}
	appRec2, err := h.App.FindRecordById("apps", app2ID)
	if err != nil {
		t.Fatal(err)
	}
	appRec2.Set("developer_private", true)
	if err := h.App.Save(appRec2); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	nib1 := appRec1.GetString("nib_app_id")
	nib2 := appRec2.GetString("nib_app_id")
	dep1 := nib1 + "-dep-1"
	dep2 := nib2 + "-dep-1"

	// Post real drop.report/v1 carrying S3 BadDigest errors on both apps,
	// unhealthy host-services socket, SMTP auth failures, wake failures, and
	// guest Litestream/SQLite/panic runtime counters.
	postObsReport(t, h, nodeTok, "host-obs-1", &dropapi.HostServicesReport{
		SocketOK:       false,
		Seq:            1,
		MailFailed:     2,
		LastMailError:  "auth",
		WakeRingFailed: 1,
	}, []dropapi.AppReport{
		{
			AppID:        nib1,
			DeploymentID: dep1,
			Phase:        "running",
			Usage: &dropapi.HostUsage{
				DeploymentID: dep1,
				Seq:          1,
				Counters: dropapi.UsageCounters{
					WriteRequests:     10,
					Upstream4xx:       3,
					LastUpstreamError: "DeleteObjects:400:BadDigest",
				},
			},
			RuntimeMetrics: &dropapi.AppRuntimeMetrics{
				DeploymentID:     dep1,
				Seq:              1,
				LitestreamErrors: 4,
				SQLiteErrors:     1,
				Panics:           1,
			},
		},
		{
			AppID:        nib2,
			DeploymentID: dep2,
			Phase:        "running",
			Usage: &dropapi.HostUsage{
				DeploymentID: dep2,
				Seq:          1,
				Counters: dropapi.UsageCounters{
					WriteRequests:     10,
					Upstream4xx:       2,
					LastUpstreamError: "DeleteObjects:400:BadDigest",
				},
			},
			RuntimeMetrics: &dropapi.AppRuntimeMetrics{
				DeploymentID:     dep2,
				Seq:              1,
				LitestreamErrors: 4,
				SQLiteErrors:     1,
				Panics:           2,
			},
		},
	}, now)

	// Default admin list (origin="managed") excludes custom apps; origin="custom" shows them!
	incList := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"status": "open"}))
	kinds := map[string]dropapi.Incident{}
	for _, inc := range incList.Incidents {
		if inc.App == app2ID {
			t.Fatalf("custom app should not appear in default managed admin incidents: %+v", inc)
		}
		kinds[inc.Kind] = inc
	}
	for _, want := range []string{
		"app_s3_upstream_error",
		"node_s3_upstream_error",
		"node_host_services_unhealthy",
		"node_smtp_failed",
		"node_wake_failed",
		"app_litestream_error",
		"node_litestream_error",
		"app_sqlite_error",
		"app_panic",
	} {
		if _, ok := kinds[want]; !ok {
			t.Errorf("missing expected incident kind %q", want)
		}
	}
	if incList.Summary.StorageAlerts == 0 || incList.Summary.PlatformAlerts == 0 {
		t.Fatalf("expected non-zero storage/platform summary alerts, got %+v", incList.Summary)
	}
	// Custom app incidents ARE recorded with origin="custom" and visible to admin under origin="custom" and to the owning developer.
	customList := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"origin": "custom", "status": "open"}))
	customKinds := map[string]bool{}
	for _, inc := range customList.Incidents {
		if inc.App != app2ID || inc.Origin != dropapi.IncidentOriginCustom {
			t.Fatalf("unexpected custom incident row: %+v", inc)
		}
		customKinds[inc.Kind] = true
	}
	for _, want := range []string{"app_s3_upstream_error", "app_litestream_error", "app_sqlite_error", "app_panic"} {
		if !customKinds[want] {
			t.Errorf("missing expected custom app incident kind %q", want)
		}
	}
	devOwn := decodeMap[dropapi.IncidentListResult](t, h.MustOp(devTok, "incident.list", map[string]any{"status": "open"}))
	if len(devOwn.Incidents) != len(customList.Incidents) {
		t.Fatalf("developer saw %d custom incidents, admin saw %d", len(devOwn.Incidents), len(customList.Incidents))
	}
	for _, inc := range devOwn.Incidents {
		if inc.Node != "" || inc.NodeName != "" || inc.Origin != dropapi.IncidentOriginCustom {
			t.Fatalf("developer incident leaked node or wrong origin: %+v", inc)
		}
	}

	// Socket recovery auto-resolves node_host_services_unhealthy.
	postObsReport(t, h, nodeTok, "host-obs-1", &dropapi.HostServicesReport{
		SocketOK: true,
		Seq:      1,
	}, nil, now.Add(30*time.Second))
	resList := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "resolved", "kind": "node_host_services_unhealthy",
	}))
	if len(resList.Incidents) != 1 {
		t.Fatalf("expected node_host_services_unhealthy auto-resolved, got %+v", resList.Incidents)
	}

	// Leak scan over default managed incident list JSON ensures custom slug never appears in managed list.
	raw, _ := json.Marshal(incList)
	leakscan.Require(t, []leakscan.Sentinel{{Label: "private slug", Value: "obs-private"}}, leakscan.Bytes("incident.list", raw))
}

func TestObservabilityAccessLogInventoryAndWorkers(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	ownerTok := h.Token(h.Owner())
	app1ID := newApp(t, h, ownerTok, "obs-storage")
	appRec1, err := h.App.FindRecordById("apps", app1ID)
	if err != nil {
		t.Fatal(err)
	}
	nib1 := appRec1.GetString("nib_app_id")
	appsByNib := map[string]string{nib1: app1ID}

	// 0. Expected non-app bucket-config/platform lines (0 unexpected, 25 total) must NOT open s3_unattributed_spike.
	dropserver.ExportObserveAccessLogBatch(h.App, appsByNib, nil, 30, 0, 25, 0)
	noSpike := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "s3_unattributed_spike",
	}))
	if len(noSpike.Incidents) != 0 {
		t.Fatalf("expected no s3_unattributed_spike for expected non-app ops, got %+v", noSpike.Incidents)
	}

	// 1. Access log BadDigest + unexpected unattributed spike.
	dropserver.ExportObserveAccessLogBatch(h.App, appsByNib, map[usage.ErrorKey]int64{
		{App: nib1, Operation: "REST.POST.MULTI_OBJECT_DELETE", Status: 400, Code: "BadDigest"}: 12,
	}, 100, 25, 25, 0)

	// 2. Inventory anomalies: 3 days of monotonic growth (within Litestream's 72h
	// snapshot retention window) must NOT trigger s3_object_growth; 4 days MUST.
	now := time.Now().UTC()
	d3 := now.AddDate(0, 0, -3).Format(time.DateOnly)
	d2 := now.AddDate(0, 0, -2).Format(time.DateOnly)
	d1 := now.AddDate(0, 0, -1).Format(time.DateOnly)
	d0 := now.Format(time.DateOnly)
	_ = dropserver.ExportSetDaily(h.App, app1ID, d2, usage.Stored{CurrentBytes: 2 << 20, Objects: 120, Versions: 150})
	_ = dropserver.ExportSetDaily(h.App, app1ID, d1, usage.Stored{CurrentBytes: 2 << 20, Objects: 200, Versions: 400})
	_ = dropserver.ExportSetDaily(h.App, app1ID, d0, usage.Stored{CurrentBytes: 2 << 20, NoncurrentBytes: 150 << 20, Objects: 310, Versions: 1800})
	_ = dropserver.ExportAddHourly(h.App, app1ID, usage.HourOf(now.Add(-2*time.Hour)), usage.Counts{ClassA: 250, BytesOut: 80 << 20})

	dropserver.ExportCheckStorageAnomalies(h.App, d0, now)
	onlyThreeDays := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "s3_object_growth",
	}))
	if len(onlyThreeDays.Incidents) != 0 {
		t.Fatalf("expected 3-day growth not to trigger s3_object_growth (72h retention window), got %+v", onlyThreeDays.Incidents)
	}

	// Adding a 4th earlier day establishes 4 consecutive days of monotonic replica growth.
	_ = dropserver.ExportSetDaily(h.App, app1ID, d3, usage.Stored{CurrentBytes: 2 << 20, Objects: 90, Versions: 120})
	dropserver.ExportCheckStorageAnomalies(h.App, d0, now)

	// 3. Stale inventory manifest (> 48h old).
	staleDay := now.AddDate(0, 0, -4).Format(time.DateOnly)
	_, _ = h.App.DB().NewQuery("INSERT INTO drop_usage_state (name, value) VALUES ('inventory_manifest', {:v}) ON CONFLICT(name) DO UPDATE SET value=excluded.value").
		Bind(dbx.Params{"v": "inv/bucket/cfg/" + staleDay + "T01-00Z/manifest.json"}).Execute()
	dropserver.ExportCheckInventoryFreshness(h.App, now)

	// 4. Consecutive worker failures -> open then auto-resolve.
	for i := 0; i < 3; i++ {
		dropserver.ExportReportWorkerOutcome(h.App, "dns_sync_failed", "dns_sync_failed", "DNS sync failed", 3, 10, errors.New("cf 502"), nil)
	}

	open := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"status": "open"}))
	gotKinds := map[string]bool{}
	for _, inc := range open.Incidents {
		gotKinds[inc.Kind] = true
	}
	for _, want := range []string{
		"s3_accesslog_error",
		"s3_unattributed_spike",
		"s3_object_growth",
		"s3_version_bloat",
		"s3_egress_anomaly",
		"usage_inventory_stale",
		"dns_sync_failed",
	} {
		if !gotKinds[want] {
			t.Errorf("missing expected incident %q; got=%v", want, gotKinds)
		}
	}

	// Worker recovery auto-resolves dns_sync_failed.
	dropserver.ExportReportWorkerOutcome(h.App, "dns_sync_failed", "dns_sync_failed", "", 3, 10, nil, nil)
	resolved := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "resolved", "kind": "dns_sync_failed",
	}))
	if len(resolved.Incidents) != 1 {
		t.Fatalf("expected dns_sync_failed auto-resolved, got %+v", resolved.Incidents)
	}

	// Clean access-log batch auto-resolves s3_unattributed_spike.
	dropserver.ExportObserveAccessLogBatch(h.App, appsByNib, nil, 50, 0, 5, 0)
	resolvedSpike := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "resolved", "kind": "s3_unattributed_spike",
	}))
	if len(resolvedSpike.Incidents) != 1 {
		t.Fatalf("expected s3_unattributed_spike auto-resolved on clean batch, got %+v", resolvedSpike.Incidents)
	}

	// Healthy 7-day 1s-sync noncurrent churn (185 objects, 750 versions, 5 MiB noncurrent)
	// must auto-resolve s3_version_bloat instead of false-alarming.
	_ = dropserver.ExportSetDaily(h.App, app1ID, d0, usage.Stored{
		CurrentBytes:    5 << 20,
		NoncurrentBytes: 5 << 20,
		Objects:         185,
		Versions:        750,
	})
	dropserver.ExportCheckStorageAnomalies(h.App, d0, now)
	resolvedBloat := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "resolved", "kind": "s3_version_bloat",
	}))
	if len(resolvedBloat.Incidents) != 1 {
		t.Fatalf("expected s3_version_bloat auto-resolved for healthy 7-day churn, got %+v", resolvedBloat.Incidents)
	}

	// Real lifecycle breakage (>= 1000 versions and > 8x current objects) re-opens s3_version_bloat.
	_ = dropserver.ExportSetDaily(h.App, app1ID, d0, usage.Stored{
		CurrentBytes:    5 << 20,
		NoncurrentBytes: 10 << 20,
		Objects:         120,
		Versions:        1050,
	})
	dropserver.ExportCheckStorageAnomalies(h.App, d0, now)
	reopenedBloat := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "s3_version_bloat",
	}))
	if len(reopenedBloat.Incidents) != 1 {
		t.Fatalf("expected s3_version_bloat re-opened on >8x/>=1000 versions, got %+v", reopenedBloat.Incidents)
	}

	// Immutable <app>/files/ static assets (e.g., 200 site blobs out of 280 total
	// objects -> 80 replica objects) must be excluded from s3_object_growth so
	// static sites do not trip the Litestream compaction threshold.
	_ = dropserver.ExportSetDaily(h.App, app1ID, d3, usage.Stored{CurrentBytes: 6 << 20, Objects: 260, AssetObjects: 200, AssetBytes: 4 << 20, Versions: 300})
	_ = dropserver.ExportSetDaily(h.App, app1ID, d2, usage.Stored{CurrentBytes: 6 << 20, Objects: 266, AssetObjects: 200, AssetBytes: 4 << 20, Versions: 310})
	_ = dropserver.ExportSetDaily(h.App, app1ID, d1, usage.Stored{CurrentBytes: 6 << 20, Objects: 272, AssetObjects: 200, AssetBytes: 4 << 20, Versions: 320})
	_ = dropserver.ExportSetDaily(h.App, app1ID, d0, usage.Stored{CurrentBytes: 6 << 20, Objects: 280, AssetObjects: 200, AssetBytes: 4 << 20, Versions: 330})
	dropserver.ExportCheckStorageAnomalies(h.App, d0, now)
	resolvedGrowth := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "resolved", "kind": "s3_object_growth",
	}))
	if len(resolvedGrowth.Incidents) != 1 {
		t.Fatalf("expected s3_object_growth auto-resolved when static files/ assets are excluded, got %+v", resolvedGrowth.Incidents)
	}
}

func TestObservabilityHookDedupAndPrivateAppIsolation(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	ownerTok := h.Token(h.Owner())
	_, devTok := h.User("hook-dev@example.test", "developer")
	nodeTok := authNodeForMemoryTest(t, h, ownerTok, "hook-node", "host-hook-1")

	pubID := newApp(t, h, devTok, "hook-public")
	privID := newApp(t, h, devTok, "hook-private")
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": pubID, "node": "hook-node"})
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": privID, "node": "hook-node"})
	privRec, _ := h.App.FindRecordById("apps", privID)
	privRec.Set("developer_private", true)
	if err := h.App.Save(privRec); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	hookTime := now.Add(-5 * time.Minute).Format(time.RFC3339)
	pubDep := "d-" + pubID + "-dep-1"
	privDep := "d-" + privID + "-dep-1"

	// Report same failed hook 3 times (simulating 30s heartbeats): count must stay 1!
	// Also report failed phase + HTTP 5xx + failed hook on private app: must stay invisible to admins!
	for i := 0; i < 3; i++ {
		postObsReport(t, h, nodeTok, "host-hook-1", nil, []dropapi.AppReport{
			{
				AppID:        "d-" + pubID,
				DeploymentID: pubDep,
				Phase:        "sleeping",
				LastHook:     &dropapi.HookResult{Event: "suspend", Outcome: "error", Time: hookTime, DurationMs: 40},
			},
			{
				AppID:        "d-" + privID,
				DeploymentID: privDep,
				Phase:        "failed",
				RestartCount: 3,
				LastHook:     &dropapi.HookResult{Event: "suspend", Outcome: "error", Time: hookTime, DurationMs: 40},
				HTTPMetrics:  &dropapi.AppHTTPMetrics{DeploymentID: privDep, Seq: int64(i + 1), Total: int64(i + 1), Status5xx: int64(i + 1)},
			},
		}, now.Add(time.Duration(i)*30*time.Second))
	}

	open := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"status": "open"}))
	if len(open.Incidents) != 1 || open.Incidents[0].Kind != "app_hook" || open.Incidents[0].Count != 1 {
		t.Fatalf("expected exactly 1 managed app_hook incident with Count=1, got %+v", open.Incidents)
	}
	if open.Summary.DegradedApps != 0 || open.Summary.RecentHTTP5xx != 0 {
		t.Fatalf("expected custom app excluded from managed admin summary counts, got %+v", open.Summary)
	}
	if open.Summary.CustomOpen < 4 {
		t.Fatalf("expected custom app incidents tracked in custom_open (phase, crash, hook, http_5xx), got %+v", open.Summary)
	}
	devOpen := decodeMap[dropapi.IncidentListResult](t, h.MustOp(devTok, "incident.list", map[string]any{"status": "open"}))
	devKinds := map[string]bool{}
	for _, inc := range devOpen.Incidents {
		if inc.App != privID || inc.Node != "" || inc.NodeName != "" {
			t.Fatalf("unexpected developer incident: %+v", inc)
		}
		devKinds[inc.Kind] = true
	}
	for _, want := range []string{"app_phase", "app_crash", "app_hook", "app_http_5xx"} {
		if !devKinds[want] {
			t.Errorf("developer missing expected custom incident kind %q (got %v)", want, devKinds)
		}
	}

	// Subsequent ok suspend hook auto-resolves app_hook.
	postObsReport(t, h, nodeTok, "host-hook-1", nil, []dropapi.AppReport{
		{
			AppID:        "d-" + pubID,
			DeploymentID: pubDep,
			Phase:        "sleeping",
			LastHook:     &dropapi.HookResult{Event: "suspend", Outcome: "ok", Time: now.Format(time.RFC3339), DurationMs: 25},
		},
	}, now.Add(2*time.Minute))

	stillOpen := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"status": "open", "kind": "app_hook"}))
	if len(stillOpen.Incidents) != 0 {
		t.Fatalf("expected app_hook auto-resolved after ok hook, got %+v", stillOpen.Incidents)
	}
}

func TestInternalErrorKindAndBusyTransactionRetry(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, "internal"},
		{"sqlite_err_busy", sqlite3.Error{Code: sqlite3.ErrBusy}, "sqlite_busy"},
		{"sqlite_err_locked", sqlite3.Error{Code: sqlite3.ErrLocked}, "sqlite_busy"},
		{"wrapped_busy_text", errors.New("database is locked; failed query: UPDATE nodes"), "sqlite_busy"},
		{"no_rows", sql.ErrNoRows, "sql_no_rows"},
		{"timeout", context.DeadlineExceeded, "timeout"},
		{"canceled", context.Canceled, "canceled"},
		{"generic_secret_never_leaked", errors.New("super-secret-value-xyz"), "internal"},
	}
	for _, tc := range cases {
		if got := dropserver.ExportInternalErrorKind(tc.err); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}

	attempts := 0
	err := dropserver.ExportRetryBusyTransaction(context.Background(), []time.Duration{time.Millisecond, time.Millisecond}, func() error {
		attempts++
		if attempts < 3 {
			return errors.New("database is locked")
		}
		return nil
	})
	if err != nil || attempts != 3 {
		t.Fatalf("expected busy retry to succeed on attempt 3, got attempts=%d err=%v", attempts, err)
	}

	nonBusyAttempts := 0
	boom := errors.New("constraint failed")
	err = dropserver.ExportRetryBusyTransaction(context.Background(), []time.Duration{time.Millisecond, time.Millisecond}, func() error {
		nonBusyAttempts++
		return boom
	})
	if !errors.Is(err, boom) || nonBusyAttempts != 1 {
		t.Fatalf("expected non-busy error not to retry, got attempts=%d err=%v", nonBusyAttempts, err)
	}
}
