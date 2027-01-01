package dropserver_test

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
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
	_, devTok := h.User("obs-dev@example.test", "builder")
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

	// Post-compaction delete wave within S3's 7-day NoncurrentDays window
	// (1223 versions, 136 objects, 13 MiB noncurrent, 0 stale versions) must NOT
	// false-alarm s3_version_bloat on a single day.
	_ = dropserver.ExportSetDaily(h.App, app1ID, d0, usage.Stored{
		CurrentBytes:    4 << 20,
		NoncurrentBytes: 13 << 20,
		Objects:         136,
		Versions:        1223,
	})
	dropserver.ExportCheckStorageAnomalies(h.App, d0, now)
	resolvedBloat := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "resolved", "kind": "s3_version_bloat",
	}))
	if len(resolvedBloat.Incidents) != 1 {
		t.Fatalf("expected s3_version_bloat auto-resolved for recent post-compaction wave within 7d retention, got %+v", resolvedBloat.Incidents)
	}

	// Real S3 lifecycle breakage: noncurrent versions surviving past NoncurrentDays(7)+2d grace
	// immediately re-open s3_version_bloat even when total versions < 1000.
	_ = dropserver.ExportSetDaily(h.App, app1ID, d0, usage.Stored{
		CurrentBytes:            5 << 20,
		NoncurrentBytes:         10 << 20,
		Objects:                 120,
		Versions:                320,
		StaleNoncurrentVersions: 150,
		StaleNoncurrentBytes:    4 << 20,
	})
	dropserver.ExportCheckStorageAnomalies(h.App, d0, now)
	reopenedBloat := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "s3_version_bloat",
	}))
	if len(reopenedBloat.Incidents) != 1 || !strings.Contains(reopenedBloat.Incidents[0].Summary, "stale S3 noncurrent versions") {
		t.Fatalf("expected s3_version_bloat re-opened on stale noncurrent versions, got %+v", reopenedBloat.Incidents)
	}

	// Sustained 10-day fallback (>= 1000 versions and > 8x current objects for 10 consecutive days)
	// still catches lifecycle breakage even when LastModifiedDate is absent (stale=0).
	_ = dropserver.ExportSetDaily(h.App, app1ID, d0, usage.Stored{CurrentBytes: 5 << 20, NoncurrentBytes: 5 << 20, Objects: 185, Versions: 750})
	dropserver.ExportCheckStorageAnomalies(h.App, d0, now)
	for i := 0; i < 10; i++ {
		day := now.AddDate(0, 0, -i).Format(time.DateOnly)
		_ = dropserver.ExportSetDaily(h.App, app1ID, day, usage.Stored{
			CurrentBytes:    5 << 20,
			NoncurrentBytes: 10 << 20,
			Objects:         120,
			Versions:        1050,
		})
	}
	dropserver.ExportCheckStorageAnomalies(h.App, d0, now)
	sustainedBloat := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "s3_version_bloat",
	}))
	if len(sustainedBloat.Incidents) != 1 {
		t.Fatalf("expected s3_version_bloat re-opened on 10-day sustained >8x/>=1000 versions, got %+v", sustainedBloat.Incidents)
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
	_, devTok := h.User("hook-dev@example.test", "builder")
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

func postBootReport(t *testing.T, h *droptest.Hosted, nodeTok, hostID, bootID string, apps []dropapi.AppReport, now time.Time) *httptest.ResponseRecorder {
	t.Helper()
	rep := dropapi.Report{
		Schema:           dropapi.ReportSchema,
		HostID:           hostID,
		AgentVersion:     "0.49.0",
		DesiredSeq:       1,
		AcceptedRevision: "drop-1-abcdef123456",
		BootID:           bootID,
		Nibrunner: &dropapi.HostReport{
			State:       "ready",
			ReportedAt:  now.UTC().Format(time.RFC3339),
			Capacity:    map[string]any{"vcpuCount": 4, "memoryMib": 13719, "cacheBytes": 100 << 30},
			Allocatable: map[string]any{"vcpuCount": 4, "memoryMib": 13719, "cacheBytes": 100 << 30},
			Versions:    map[string]any{"tenantMemory": true},
		},
		Apps: apps,
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	return h.Request(http.MethodPost, dropapi.AgentReportRoute, nodeTok, string(raw))
}

func TestNodeRebootedStickyIncident(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	ownerTok := h.Token(h.Owner())
	_, devTok := h.User("reboot-dev@example.test", "builder")
	nodeTok := authNodeForMemoryTest(t, h, ownerTok, "firebat-test", "host-firebat-1")

	nodesBefore := decodeMap[dropapi.NodeList](t, h.MustOp(ownerTok, "node.list", map[string]any{}))
	if len(nodesBefore.Nodes) != 1 || nodesBefore.Nodes[0].BootID != "" || nodesBefore.Nodes[0].LastBootChangedAt != "" {
		t.Fatalf("expected initial empty boot_id, got %+v", nodesBefore.Nodes)
	}
	nodeID := nodesBefore.Nodes[0].ID

	managedAppID := newApp(t, h, devTok, "reboot-managed")
	privateAppID := newApp(t, h, devTok, "reboot-private-secret")
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": managedAppID, "node": "firebat-test"})
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": privateAppID, "node": "firebat-test"})
	privRec, err := h.App.FindRecordById("apps", privateAppID)
	if err != nil {
		t.Fatal(err)
	}
	privRec.Set("developer_private", true)
	if err := h.App.Save(privRec); err != nil {
		t.Fatal(err)
	}

	managedNib := "d-" + managedAppID
	managedDep := managedNib + "-dep-1"
	privateNib := "d-" + privateAppID
	privateDep := privateNib + "-dep-1"

	// Subscribe to admin wake_stream_v1 SSE doorbell on topic=incidents.
	wakeTok := decodeMap[dropapi.WakeTokenResult](t, h.MustOp(ownerTok, "wake.token", map[string]any{"topics": []string{"incidents"}}))
	ts := httptest.NewServer(h.Server.Public())
	defer ts.Close()
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+dropapi.WakeRoute, nil)
	sseReq.Host = droptest.Domain
	sseReq.Header.Set("Authorization", "Bearer "+wakeTok.Token)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("connect wake SSE: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("wake SSE status=%d, want 200", sseResp.StatusCode)
	}
	wakeEvents := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			if line := sc.Text(); strings.HasPrefix(line, "data:") {
				wakeEvents <- line
			}
		}
	}()

	now := time.Now().UTC().Truncate(time.Second)
	sleepingApps := []dropapi.AppReport{
		{AppID: managedNib, DeploymentID: managedDep, Phase: "sleeping"},
		{AppID: privateNib, DeploymentID: privateDep, Phase: "sleeping"},
	}

	// 1. Upgrade / first-seen safety: empty stored boot_id -> "boot-1" stores silently with 0 incidents.
	if w := postBootReport(t, h, nodeTok, "host-firebat-1", "boot-1", sleepingApps, now); w.Code != http.StatusOK {
		t.Fatalf("first boot_id report: %d %s", w.Code, w.Body)
	}
	nodesAfterFirst := decodeMap[dropapi.NodeList](t, h.MustOp(ownerTok, "node.list", map[string]any{}))
	if nodesAfterFirst.Nodes[0].BootID != "boot-1" || nodesAfterFirst.Nodes[0].LastBootChangedAt != "" {
		t.Fatalf("expected boot_id=boot-1 and empty last_boot_changed_at, got %+v", nodesAfterFirst.Nodes[0])
	}
	inc0 := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"kind": "node_rebooted"}))
	if len(inc0.Incidents) != 0 {
		t.Fatalf("expected 0 node_rebooted incidents on first-seen boot_id, got %+v", inc0.Incidents)
	}

	// 2. Steady state: subsequent reports with the same boot_id="boot-1" open 0 incidents.
	if w := postBootReport(t, h, nodeTok, "host-firebat-1", "boot-1", sleepingApps, now.Add(30*time.Second)); w.Code != http.StatusOK {
		t.Fatalf("steady boot-1 report: %d %s", w.Code, w.Body)
	}
	incSteady := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"kind": "node_rebooted"}))
	if len(incSteady.Incidents) != 0 {
		t.Fatalf("expected 0 node_rebooted incidents on steady boot-1, got %+v", incSteady.Incidents)
	}

	// 3. Reboot detection with all apps sleeping (0 running/failed apps): "boot-1" -> "boot-2".
	if w := postBootReport(t, h, nodeTok, "host-firebat-1", "boot-2", sleepingApps, now.Add(60*time.Second)); w.Code != http.StatusOK {
		t.Fatalf("reboot boot-2 report: %d %s", w.Code, w.Body)
	}
	nodesAfterReboot := decodeMap[dropapi.NodeList](t, h.MustOp(ownerTok, "node.list", map[string]any{}))
	if nodesAfterReboot.Nodes[0].BootID != "boot-2" || nodesAfterReboot.Nodes[0].LastBootChangedAt == "" {
		t.Fatalf("expected boot_id=boot-2 and non-empty last_boot_changed_at, got %+v", nodesAfterReboot.Nodes[0])
	}
	incBoot2 := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"origin": "platform", "status": "open", "kind": "node_rebooted",
	}))
	if len(incBoot2.Incidents) != 1 {
		t.Fatalf("expected 1 open node_rebooted incident, got %+v", incBoot2.Incidents)
	}
	b2 := incBoot2.Incidents[0]
	if b2.Origin != dropapi.IncidentOriginPlatform || b2.Severity != dropapi.IncidentSeverityWarning || b2.Status != dropapi.IncidentStatusOpen {
		t.Fatalf("unexpected boot-2 incident metadata: %+v", b2)
	}
	if b2.DedupKey != "node_rebooted:"+nodeID+":boot-2" {
		t.Fatalf("unexpected dedup_key: %q", b2.DedupKey)
	}
	if b2.Detail["previous_boot_id"] != "boot-1" || b2.Detail["boot_id"] != "boot-2" || b2.Detail["node_name"] != "firebat-test" {
		t.Fatalf("unexpected boot-2 detail: %+v", b2.Detail)
	}
	if incBoot2.Summary.PlatformAlerts < 1 {
		t.Fatalf("expected platform_alerts >= 1, got %+v", incBoot2.Summary)
	}
	// Admin wake doorbell must have fired for topic=incidents.
	select {
	case line := <-wakeEvents:
		if !strings.Contains(line, `"topic":"incidents"`) {
			t.Fatalf("expected incidents wake event, got %s", line)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for node_rebooted wake SSE event")
	}

	// 4. Sticky behavior: repeated healthy reports with boot-2 (apps running/sleeping) do NOT auto-resolve or duplicate.
	runningApps := []dropapi.AppReport{
		{AppID: managedNib, DeploymentID: managedDep, Phase: "running"},
		{AppID: privateNib, DeploymentID: privateDep, Phase: "running"},
	}
	for i := 1; i <= 3; i++ {
		if w := postBootReport(t, h, nodeTok, "host-firebat-1", "boot-2", runningApps, now.Add(time.Duration(60+30*i)*time.Second)); w.Code != http.StatusOK {
			t.Fatalf("healthy boot-2 report %d: %d %s", i, w.Code, w.Body)
		}
	}
	stillOpen := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"origin": "platform", "status": "open", "kind": "node_rebooted",
	}))
	if len(stillOpen.Incidents) != 1 || stillOpen.Incidents[0].ID != b2.ID || stillOpen.Incidents[0].Count != 1 {
		t.Fatalf("expected sticky boot-2 incident unchanged (count=1), got %+v", stillOpen.Incidents)
	}

	// 5. Manual resolution & subsequent reboot (with failed managed + custom apps):
	//    app_phase auto-resolves on recovery, private slug never leaks, and boot-3 opens a NEW incident.
	h.MustOp(ownerTok, "incident.update", map[string]any{"incident": b2.ID, "status": "resolved"})
	failedApps := []dropapi.AppReport{
		{AppID: managedNib, DeploymentID: managedDep, Phase: "failed", Message: "stopped on reboot"},
		{AppID: privateNib, DeploymentID: privateDep, Phase: "failed", Message: "stopped on reboot"},
	}
	if w := postBootReport(t, h, nodeTok, "host-firebat-1", "boot-3", failedApps, now.Add(4*time.Minute)); w.Code != http.StatusOK {
		t.Fatalf("reboot boot-3 report: %d %s", w.Code, w.Body)
	}
	// Recover apps to running -> app_phase auto-resolves, boot-3 node_rebooted stays open.
	if w := postBootReport(t, h, nodeTok, "host-firebat-1", "boot-3", runningApps, now.Add(5*time.Minute)); w.Code != http.StatusOK {
		t.Fatalf("recovery boot-3 report: %d %s", w.Code, w.Body)
	}
	incBoot3 := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"origin": "platform", "status": "open", "kind": "node_rebooted",
	}))
	if len(incBoot3.Incidents) != 1 || incBoot3.Incidents[0].ID == b2.ID {
		t.Fatalf("expected new open incident for boot-3 distinct from %s, got %+v", b2.ID, incBoot3.Incidents)
	}
	b3 := incBoot3.Incidents[0]
	if b3.Detail["previous_boot_id"] != "boot-2" || b3.Detail["boot_id"] != "boot-3" {
		t.Fatalf("unexpected boot-3 detail: %+v", b3.Detail)
	}
	if cnt, _ := b3.Detail["failed_app_count"].(float64); int(cnt) != 2 {
		t.Fatalf("expected failed_app_count=2, got %+v", b3.Detail)
	}
	// Ensure private custom app slug never leaked into platform incident detail.
	rawB3, _ := json.Marshal(incBoot3)
	leakscan.Require(t, []leakscan.Sentinel{{Label: "private slug", Value: "reboot-private-secret"}}, leakscan.Bytes("node_rebooted", rawB3))
	if !strings.Contains(string(rawB3), "reboot-managed") {
		t.Fatalf("expected managed failed app slug in boot-3 detail, got %s", rawB3)
	}
	// Verify managed app_phase auto-resolved while node_rebooted stayed open.
	openPhase := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"origin": "catalog", "status": "open", "kind": "app_phase",
	}))
	if len(openPhase.Incidents) != 0 {
		t.Fatalf("expected managed app_phase auto-resolved after recovery, got %+v", openPhase.Incidents)
	}

	// 6. Backward compatibility: old agent omitting boot_id ("") preserves stored "boot-3" and opens no new incident.
	if w := postBootReport(t, h, nodeTok, "host-firebat-1", "", runningApps, now.Add(6*time.Minute)); w.Code != http.StatusOK {
		t.Fatalf("legacy empty boot_id report: %d %s", w.Code, w.Body)
	}
	nodesAfterLegacy := decodeMap[dropapi.NodeList](t, h.MustOp(ownerTok, "node.list", map[string]any{}))
	if nodesAfterLegacy.Nodes[0].BootID != "boot-3" {
		t.Fatalf("empty boot_id overwrote stored boot-3: %+v", nodesAfterLegacy.Nodes[0])
	}
	incAfterLegacy := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"origin": "platform", "status": "open", "kind": "node_rebooted",
	}))
	if len(incAfterLegacy.Incidents) != 1 || incAfterLegacy.Incidents[0].ID != b3.ID {
		t.Fatalf("legacy empty boot_id altered incidents: %+v", incAfterLegacy.Incidents)
	}

	// 7. Invalid boot_id is rejected with 400 invalid_input on boot_id.
	if w := postBootReport(t, h, nodeTok, "host-firebat-1", "bad boot id\n", runningApps, now.Add(7*time.Minute)); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid boot_id, got %d %s", w.Code, w.Body)
	}
}

func TestUsageReconcileDriftMidDayRestartAndLowTrafficResolution(t *testing.T) {
	day1 := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	day2 := day1.AddDate(0, 0, 1)
	day3 := day2.AddDate(0, 0, 1)
	day4 := day3.AddDate(0, 0, 1)

	// 1. Control plane started mid-UTC-day (13:35:10Z > 00:00:00Z): proxy saw 0
	//    requests while access logs recorded 633 -> skips check, 0 incidents.
	t.Run("mid_day_restart_skips_partial_day", func(t *testing.T) {
		h := droptest.NewHosted(t, droptest.Options{})
		ownerTok := h.Token(h.Owner())
		appID := newApp(t, h, ownerTok, "reconcile-restart")

		restartAt := day1.Add(13*time.Hour + 35*time.Minute + 10*time.Second)
		dropserver.SetAgentClock(h.App, func() time.Time { return restartAt })
		if dropserver.ExportLiveS3CoversFullDay(h.App, day1) {
			t.Fatalf("expected CoversFullDay(%s) == false when started at %s", day1, restartAt)
		}

		// Sleeping app heartbeat after restart seeds a 0-request entry for day1.
		dep := "d-" + appID + "-dep-1"
		base := dropapi.UsageCounters{WriteRequests: 100, ReadRequests: 533}
		dropserver.ExportObserveLiveS3(h.App, appID, &dropapi.HostUsage{
			DeploymentID: dep,
			Seq:          1,
			Counters:     base,
		}, dep, 1, base, restartAt.Add(time.Minute))

		if err := dropserver.ExportAddHourly(h.App, appID, usage.HourOf(day1.Add(8*time.Hour)), usage.Counts{ClassA: 100, ClassB: 533}); err != nil {
			t.Fatal(err)
		}

		// Next day past grace window (02:06Z): must skip partial day1 cleanly.
		dropserver.ExportCheckUsageReconcileDrift(h.App, day2.Add(2*time.Hour+6*time.Minute))
		open := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
			"status": "open", "kind": "usage_reconcile_drift",
		}))
		if len(open.Incidents) != 0 {
			t.Fatalf("expected 0 usage_reconcile_drift incidents after mid-day restart, got %+v", open.Incidents)
		}
	})

	// 2. Control plane running for the full UTC day (startedAt <= day1):
	//    - Full day with proxyReqs=0 and logReqs=633 opens usage_reconcile_drift.
	//    - Subsequent full day with low traffic (<500) where proxyReqs=0 & logReqs>0 keeps it open.
	//    - Subsequent full day with low traffic (<500) where proxyReqs>0 & diff<=0.30 auto-resolves it.
	t.Run("full_day_drift_and_low_traffic_resolution", func(t *testing.T) {
		h := droptest.NewHosted(t, droptest.Options{})
		ownerTok := h.Token(h.Owner())
		appID := newApp(t, h, ownerTok, "reconcile-full")

		startedAt := day1.Add(-time.Hour)
		dropserver.SetAgentClock(h.App, func() time.Time { return startedAt })
		if !dropserver.ExportLiveS3CoversFullDay(h.App, day1) {
			t.Fatalf("expected CoversFullDay(%s) == true when started at %s", day1, startedAt)
		}

		dep := "d-" + appID + "-dep-1"
		base := dropapi.UsageCounters{WriteRequests: 100, ReadRequests: 533}

		// Day 1: proxy sees 0 new requests, logs see 633 -> opens incident on day2.
		dropserver.ExportObserveLiveS3(h.App, appID, &dropapi.HostUsage{
			DeploymentID: dep,
			Seq:          1,
			Counters:     base,
		}, dep, 1, base, day1.Add(10*time.Hour))
		if err := dropserver.ExportAddHourly(h.App, appID, usage.HourOf(day1.Add(10*time.Hour)), usage.Counts{ClassA: 100, ClassB: 533}); err != nil {
			t.Fatal(err)
		}
		dropserver.ExportCheckUsageReconcileDrift(h.App, day2.Add(2*time.Hour+6*time.Minute))
		open1 := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
			"status": "open", "kind": "usage_reconcile_drift",
		}))
		if len(open1.Incidents) != 1 || open1.Incidents[0].App != appID {
			t.Fatalf("expected 1 open usage_reconcile_drift incident on full day, got %+v", open1.Incidents)
		}

		// Day 2: low traffic (<500) with silent proxy (proxyReqs=0, logReqs=120) -> stays open.
		dropserver.ExportObserveLiveS3(h.App, appID, &dropapi.HostUsage{
			DeploymentID: dep,
			Seq:          1,
			Counters:     base,
		}, dep, 1, base, day2.Add(12*time.Hour))
		if err := dropserver.ExportAddHourly(h.App, appID, usage.HourOf(day2.Add(12*time.Hour)), usage.Counts{ClassA: 40, ClassB: 80}); err != nil {
			t.Fatal(err)
		}
		dropserver.ExportCheckUsageReconcileDrift(h.App, day3.Add(2*time.Hour+6*time.Minute))
		stillOpen := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
			"status": "open", "kind": "usage_reconcile_drift",
		}))
		if len(stillOpen.Incidents) != 1 || stillOpen.Incidents[0].ID != open1.Incidents[0].ID {
			t.Fatalf("expected open usage_reconcile_drift to stay open when proxyReqs=0 and logReqs=120, got %+v", stillOpen.Incidents)
		}

		// Day 3: low traffic (<500) where proxyReqs=100 and logReqs=95 (diff=5% <= 30%) -> auto-resolves!
		afterDay3 := dropapi.UsageCounters{
			WriteRequests: base.WriteRequests + 40,
			ReadRequests:  base.ReadRequests + 60,
		}
		dropserver.ExportObserveLiveS3(h.App, appID, &dropapi.HostUsage{
			DeploymentID: dep,
			Seq:          2,
			Counters:     afterDay3,
		}, dep, 1, base, day3.Add(12*time.Hour))
		if err := dropserver.ExportAddHourly(h.App, appID, usage.HourOf(day3.Add(12*time.Hour)), usage.Counts{ClassA: 38, ClassB: 57}); err != nil {
			t.Fatal(err)
		}
		dropserver.ExportCheckUsageReconcileDrift(h.App, day4.Add(2*time.Hour+6*time.Minute))
		openAfter := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
			"status": "open", "kind": "usage_reconcile_drift",
		}))
		if len(openAfter.Incidents) != 0 {
			t.Fatalf("expected usage_reconcile_drift auto-resolved on clean low-traffic day, got %+v", openAfter.Incidents)
		}
		resolved := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
			"status": "resolved", "kind": "usage_reconcile_drift",
		}))
		if len(resolved.Incidents) != 1 || resolved.Incidents[0].ResolvedBy != "system" {
			t.Fatalf("expected 1 system-resolved usage_reconcile_drift incident, got %+v", resolved.Incidents)
		}
	})
}

func TestIncidentAndSupportAppNameEnrichment(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	ownerTok := h.Token(h.Owner())
	devRec, devTok := h.User("dev-names@example.test", "builder")
	_ = devRec

	appID := newDevApp(t, h, devTok, "dev-6oaybjffaz4ho36")
	h.MustOp(devTok, "app.set", map[string]any{"app": appID, "name": "Invoice Sync"})

	// 1. Legacy stored incident whose summary still contains the raw slug gets
	//    app_name attached and summary rewritten on both incident.list and incident.update.
	now := time.Now().UTC().Unix()
	if _, err := h.App.DB().NewQuery(`INSERT INTO drop_incidents(
		id, dedup_key, origin, owner, kind, severity, status, app, app_slug, summary, detail_json, count, first_seen, last_seen
	) VALUES (
		'inclegacy000001', 'app_http_5xx:' || {:app}, 'custom', {:owner}, 'app_http_5xx', 'warning', 'open',
		{:app}, 'dev-6oaybjffaz4ho36',
		'App dev-6oaybjffaz4ho36 returned 4 HTTP 5xx responses this hour', '{}', 4, {:now}, {:now}
	)`).Bind(dbx.Params{"app": appID, "owner": devRec.Id, "now": now}).Execute(); err != nil {
		t.Fatalf("insert legacy incident: %v", err)
	}

	listed := decodeMap[dropapi.IncidentListResult](t, h.MustOp(devTok, "incident.list", map[string]any{"status": "open"}))
	if len(listed.Incidents) != 1 {
		t.Fatalf("expected 1 incident, got %+v", listed.Incidents)
	}
	got := listed.Incidents[0]
	if got.AppName != "Invoice Sync" || got.AppSlug != "dev-6oaybjffaz4ho36" {
		t.Fatalf("expected app_name='Invoice Sync' app_slug='dev-6oaybjffaz4ho36', got %+v", got)
	}
	if got.Summary != "App Invoice Sync returned 4 HTTP 5xx responses this hour" {
		t.Fatalf("expected slug rewritten to app name in summary, got %q", got.Summary)
	}

	updated := decodeMap[dropapi.IncidentResult](t, h.MustOp(devTok, "incident.update", map[string]any{
		"incident": got.ID,
		"status":   "acknowledged",
	}))
	if updated.Incident.AppName != "Invoice Sync" || updated.Incident.Summary != "App Invoice Sync returned 4 HTTP 5xx responses this hour" {
		t.Fatalf("incident.update lost app_name enrichment: %+v", updated.Incident)
	}

	// 2. Support ticket create/list/get/reply all return app_name alongside app_slug.
	created := decodeMap[dropapi.SupportTicketResult](t, h.MustOp(devTok, "support.create", map[string]any{
		"kind":    "bug",
		"subject": "5xx spike",
		"body":    "Investigating errors",
		"app":     appID,
	}))
	if created.Ticket.AppName != "Invoice Sync" || created.Ticket.AppSlug != "dev-6oaybjffaz4ho36" {
		t.Fatalf("support.create missing app_name: %+v", created.Ticket)
	}
	tickets := decodeMap[dropapi.SupportListResult](t, h.MustOp(ownerTok, "support.list", map[string]any{"all": true}))
	if len(tickets.Tickets) != 1 || tickets.Tickets[0].AppName != "Invoice Sync" {
		t.Fatalf("support.list missing app_name: %+v", tickets.Tickets)
	}
	fetched := decodeMap[dropapi.SupportTicketResult](t, h.MustOp(ownerTok, "support.get", map[string]any{"ticket": created.Ticket.ID}))
	if fetched.Ticket.AppName != "Invoice Sync" {
		t.Fatalf("support.get missing app_name: %+v", fetched.Ticket)
	}
	replied := decodeMap[dropapi.SupportReplyResult](t, h.MustOp(ownerTok, "support.reply", map[string]any{
		"ticket": created.Ticket.ID,
		"body":   "Looking into it",
	}))
	if replied.Ticket.AppName != "Invoice Sync" {
		t.Fatalf("support.reply missing app_name: %+v", replied.Ticket)
	}
}

func TestObservabilityNodeS3TransportThresholdAndAutoResolve(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	ownerTok := h.Token(h.Owner())
	_, devTok := h.User("s3-tune-dev@example.test", "builder")
	nodeTok := authNodeForMemoryTest(t, h, ownerTok, "s3-tune-node", "host-s3-tune")

	app1ID := newApp(t, h, devTok, "s3-tune-1")
	app2ID := newApp(t, h, devTok, "s3-tune-2")
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": app1ID, "node": "s3-tune-node"})
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": app2ID, "node": "s3-tune-node"})

	dep1 := "d-" + app1ID + "-dep-1"
	dep2 := "d-" + app2ID + "-dep-1"
	// Anchor at the start of the next UTC hour so baseNow and baseNow+5m always
	// share an hour bucket while baseNow+30m stays < 2h past wall-clock last_seen
	// and baseNow+2h10m is always >= 2h past wall-clock last_seen.
	baseNow := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	clock := baseNow
	dropserver.SetAgentClock(h.App, func() time.Time { return clock })

	// 1. Isolated PutObject:transport blips (1 per app < 3 per-app threshold,
	//    2 total < 5 node threshold) must NOT open either app_s3_upstream_error
	//    or node_s3_upstream_error.
	postObsReport(t, h, nodeTok, "host-s3-tune", &dropapi.HostServicesReport{SocketOK: true, Seq: 1}, []dropapi.AppReport{
		{
			AppID: "d-" + app1ID, DeploymentID: dep1, Phase: "running",
			Usage: &dropapi.HostUsage{
				DeploymentID: dep1, Seq: 1,
				Counters: dropapi.UsageCounters{WriteRequests: 100, UpstreamTransport: 1, LastUpstreamError: "PutObject:transport"},
			},
		},
		{
			AppID: "d-" + app2ID, DeploymentID: dep2, Phase: "running",
			Usage: &dropapi.HostUsage{
				DeploymentID: dep2, Seq: 1,
				Counters: dropapi.UsageCounters{WriteRequests: 100, UpstreamTransport: 1, LastUpstreamError: "PutObject:transport"},
			},
		},
	}, clock)

	appOpen := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "app_s3_upstream_error",
	}))
	if len(appOpen.Incidents) != 0 {
		t.Fatalf("expected 0 app_s3_upstream_error for single isolated transport blips, got %+v", appOpen.Incidents)
	}
	nodeOpen := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "node_s3_upstream_error",
	}))
	if len(nodeOpen.Incidents) != 0 {
		t.Fatalf("expected 0 node_s3_upstream_error for 2 isolated transport blips, got %+v", nodeOpen.Incidents)
	}

	// 2. Reaching >= 3 transport errors per app and >= 5 across >= 2 apps in the
	//    hour opens both per-app warning incidents and critical node_s3_upstream_error.
	clock = baseNow.Add(5 * time.Minute)
	postObsReport(t, h, nodeTok, "host-s3-tune", &dropapi.HostServicesReport{SocketOK: true, Seq: 2}, []dropapi.AppReport{
		{
			AppID: "d-" + app1ID, DeploymentID: dep1, Phase: "running",
			Usage: &dropapi.HostUsage{
				DeploymentID: dep1, Seq: 2,
				Counters: dropapi.UsageCounters{WriteRequests: 120, UpstreamTransport: 3, LastUpstreamError: "PutObject:transport"},
			},
		},
		{
			AppID: "d-" + app2ID, DeploymentID: dep2, Phase: "running",
			Usage: &dropapi.HostUsage{
				DeploymentID: dep2, Seq: 2,
				Counters: dropapi.UsageCounters{WriteRequests: 120, UpstreamTransport: 3, LastUpstreamError: "PutObject:transport"},
			},
		},
	}, clock)

	appOpen = decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "app_s3_upstream_error",
	}))
	if len(appOpen.Incidents) != 2 {
		t.Fatalf("expected 2 open app_s3_upstream_error warnings after 3 transport errors each, got %+v", appOpen.Incidents)
	}
	nodeOpen = decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "node_s3_upstream_error",
	}))
	if len(nodeOpen.Incidents) != 1 || nodeOpen.Incidents[0].Severity != dropapi.IncidentSeverityCritical {
		t.Fatalf("expected 1 critical node_s3_upstream_error after 6 transport errors, got %+v", nodeOpen.Incidents)
	}

	// 3. After 30 clean minutes (online), both app and node incidents stay open (< 2h clean window).
	clock = baseNow.Add(30 * time.Minute)
	postObsReport(t, h, nodeTok, "host-s3-tune", &dropapi.HostServicesReport{SocketOK: true, Seq: 3}, nil, clock)
	dropserver.ExportScanPlatformIncidents(h.App)
	appOpen = decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "app_s3_upstream_error",
	}))
	if len(appOpen.Incidents) != 2 {
		t.Fatalf("expected app_s3_upstream_error to remain open after 30m, got %+v", appOpen.Incidents)
	}
	nodeOpen = decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "node_s3_upstream_error",
	}))
	if len(nodeOpen.Incidents) != 1 {
		t.Fatalf("expected node_s3_upstream_error to remain open after 30m, got %+v", nodeOpen.Incidents)
	}

	// 4. After 2h+10m while node is offline (no recent heartbeat), incidents must
	//    NOT auto-resolve.
	clock = baseNow.Add(2*time.Hour + 10*time.Minute)
	dropserver.ExportScanPlatformIncidents(h.App)
	appOpen = decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "app_s3_upstream_error",
	}))
	if len(appOpen.Incidents) != 2 {
		t.Fatalf("expected app_s3_upstream_error to stay open while node is offline, got %+v", appOpen.Incidents)
	}
	nodeOpen = decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "node_s3_upstream_error",
	}))
	if len(nodeOpen.Incidents) != 1 {
		t.Fatalf("expected node_s3_upstream_error to stay open while node is offline, got %+v", nodeOpen.Incidents)
	}

	// 5. Once node reports cleanly online at 2h+10m, scan auto-resolves both
	//    node_s3_upstream_error and transport-only app_s3_upstream_error warnings.
	postObsReport(t, h, nodeTok, "host-s3-tune", &dropapi.HostServicesReport{SocketOK: true, Seq: 4}, nil, clock)
	dropserver.ExportScanPlatformIncidents(h.App)
	appOpen = decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "app_s3_upstream_error",
	}))
	if len(appOpen.Incidents) != 0 {
		t.Fatalf("expected transport-only app_s3_upstream_error auto-resolved after 2h clean online, got %+v", appOpen.Incidents)
	}
	appResolved := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "resolved", "kind": "app_s3_upstream_error",
	}))
	if len(appResolved.Incidents) != 2 || appResolved.Incidents[0].ResolvedBy != "system" || appResolved.Incidents[1].ResolvedBy != "system" {
		t.Fatalf("expected 2 system-resolved app_s3_upstream_error incidents, got %+v", appResolved.Incidents)
	}
	nodeOpen = decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "node_s3_upstream_error",
	}))
	if len(nodeOpen.Incidents) != 0 {
		t.Fatalf("expected node_s3_upstream_error auto-resolved after 2h clean online, got %+v", nodeOpen.Incidents)
	}
	nodeResolved := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "resolved", "kind": "node_s3_upstream_error",
	}))
	if len(nodeResolved.Incidents) != 1 || nodeResolved.Incidents[0].ResolvedBy != "system" {
		t.Fatalf("expected system-resolved node_s3_upstream_error, got %+v", nodeResolved.Incidents)
	}

	// 6. Non-transport errors (e.g. STS failures and 5xx warnings) still open
	//    app_s3_upstream_error and escalate node_s3_upstream_error immediately,
	//    and non-transport app_s3_upstream_error incidents do NOT auto-resolve.
	clock = baseNow.Add(3 * time.Hour)
	postObsReport(t, h, nodeTok, "host-s3-tune", &dropapi.HostServicesReport{SocketOK: true, Seq: 5}, []dropapi.AppReport{
		{
			AppID: "d-" + app1ID, DeploymentID: dep1, Phase: "running",
			Usage: &dropapi.HostUsage{
				DeploymentID: dep1, Seq: 3,
				Counters: dropapi.UsageCounters{WriteRequests: 121, UpstreamTransport: 3, STSErrors: 1, LastUpstreamError: "STS:AccessDenied"},
			},
		},
		{
			AppID: "d-" + app2ID, DeploymentID: dep2, Phase: "running",
			Usage: &dropapi.HostUsage{
				DeploymentID: dep2, Seq: 3,
				Counters: dropapi.UsageCounters{WriteRequests: 121, UpstreamTransport: 3, Upstream5xx: 1, LastUpstreamError: "PutObject:503:SlowDown"},
			},
		},
	}, clock)
	appOpen = decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "app_s3_upstream_error",
	}))
	if len(appOpen.Incidents) != 2 {
		t.Fatalf("expected immediate app_s3_upstream_error on STS/5xx errors, got %+v", appOpen.Incidents)
	}
	nodeOpen = decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "node_s3_upstream_error",
	}))
	if len(nodeOpen.Incidents) != 1 {
		t.Fatalf("expected immediate node_s3_upstream_error on STS/5xx across 2 apps, got %+v", nodeOpen.Incidents)
	}

	// 7. After 2h+10m clean online, non-transport app_s3_upstream_error (both
	//    critical STS and warning 5xx) must stay open for operator review.
	clock = baseNow.Add(5*time.Hour + 10*time.Minute)
	postObsReport(t, h, nodeTok, "host-s3-tune", &dropapi.HostServicesReport{SocketOK: true, Seq: 6}, nil, clock)
	dropserver.ExportScanPlatformIncidents(h.App)
	appOpen = decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "app_s3_upstream_error",
	}))
	if len(appOpen.Incidents) != 2 {
		t.Fatalf("expected non-transport app_s3_upstream_error incidents to stay open, got %+v", appOpen.Incidents)
	}
}
