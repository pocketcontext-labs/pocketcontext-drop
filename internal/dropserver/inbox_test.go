package dropserver_test

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/leakscan"
)

func TestActionInboxLifecycleIsolationAndLeakScan(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "probe.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	h := droptest.NewHosted(t, droptest.Options{
		ProbeSocket: sock,
		Edition:     dropapi.EditionEnterpriseDemo,
		BillingMode: dropapi.BillingModeMetered,
		EnterpriseDemo: dropserver.EnterpriseDemoConfig{
			JITDomains: []string{"acme.test"},
			OrgName:    "Acme",
		},
	})
	admin := h.Token(h.Owner())
	nodeRes := h.MustOp(admin, "node.create", map[string]any{"name": "inbox-node", "host_id": hostA})
	nodeID := nodeRes["node"].(map[string]any)["id"].(string)
	_, nodeToken := h.NodeLogin("inbox-node", nodeRes["password"].(string))
	h.MustOp(admin, "node.set_pool", map[string]any{"node": nodeID, "pool": "shared"})
	ready := reportOf(hostA)
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["vcpuCount"] = 8
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)["cpuQuarterQuota"] = true
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)[dropapi.CustomPublicIngress] = true
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)[dropapi.ActionInboxCapability] = true
	if code, body := report(t, h, nodeToken, ready); code != 200 {
		t.Fatalf("node report: %d %s", code, body)
	}

	otherNode := h.MustOp(admin, "node.create", map[string]any{"name": "other-inbox-node", "host_id": hostB})
	_, otherNodeToken := h.NodeLogin("other-inbox-node", otherNode["password"].(string))

	// Publish a Flow workflow app declaring action_inbox_v1 and cron_webhook_v1.
	manifest := `{"schema":"drop.manifest/v1","app":"lead-triage","display_name":"Lead Triage","version":"0.2.0","http_port":8080,"hook_port":8081,"health":"tcp","hooks":["suspend","resume","terminate"],"requires":["persistent_volume"],"optional":["platform_backup_v1","cron_webhook_v1","action_inbox_v1"],"minimum":{"memory_mib":256,"cpu_quarters":1,"disk_mib":1024}}`
	binBody := droptest.ELF(4096, 77)
	sum := sha256.Sum256(binBody)
	digest := hex.EncodeToString(sum[:])

	_, aliceToken := h.User("alice@acme.test", "developer")
	_, bobToken := h.User("bob@acme.test", "developer")

	upPath := h.MustOp(aliceToken, "developer.build_upload", nil)["path"].(string)
	probeDone := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			probeDone <- err
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		if _, err = r.ReadString('\n'); err == nil {
			_, err = io.CopyN(io.Discard, r, int64(len(binBody)))
		}
		if err == nil {
			err = json.NewEncoder(c).Encode(map[string]any{"outcome": "success", "manifest": json.RawMessage(manifest)})
		}
		probeDone <- err
	}()
	if res := h.Upload(upPath, binBody); res.Code != 200 {
		t.Fatalf("upload: %d %s", res.Code, res.Body.String())
	}
	if err := <-probeDone; err != nil {
		t.Fatal(err)
	}

	created := h.MustOp(aliceToken, "developer.build_create", map[string]any{
		"sha256":     digest,
		"name":       "Lead Router",
		"multiplier": 1,
	})
	appObj := created["app"].(map[string]any)
	appID := appObj["id"].(string)
	appSlug := appObj["slug"].(string)

	// Set a secret on Alice's app to verify leakscan later.
	const secretSentinel = "sk_inbox_drop_sentinel_99887766"
	h.MustOp(aliceToken, "secret.set", map[string]any{"app": appID, "name": "CRM_KEY", "value": secretSentinel})

	// 1. Zero-wake inbox.list before any sync returns 0 items and 1 eligible app.
	initial := h.MustOp(aliceToken, "inbox.list", nil)
	if initial["counts"].(map[string]any)["total"].(float64) != 0 {
		t.Fatalf("expected 0 initial items, got %+v", initial)
	}
	if len(initial["apps"].([]any)) != 1 {
		t.Fatalf("expected 1 eligible inbox app, got %+v", initial["apps"])
	}
	// Verify zero jobs were queued by inbox.list (strict zero-wake invariant).
	wJobs := h.Request("GET", dropapi.AgentJobsRoute, nodeToken, "")
	var jobsBefore dropapi.AgentJobsResult
	_ = json.Unmarshal(wJobs.Body.Bytes(), &jobsBefore)
	if len(jobsBefore.Jobs) != 0 {
		t.Fatalf("inbox.list must never queue agent jobs, got %+v", jobsBefore.Jobs)
	}

	// 2. inbox.sync dispatches an inbox_sync job; simulate node agent completing it concurrently.
	snap1 := map[string]any{
		"schema":       "drop.inbox/v1",
		"app":          "lead-triage",
		"app_name":     "Lead Triage",
		"generated_at": time.Now().UTC().Format(time.RFC3339),
		"revision":     "rev-001",
		"counts":       map[string]any{"approvals": 1, "needs_attention": 1, "failed": 0, "total": 2},
		"items": []map[string]any{
			{
				"item_id":        "apr_001",
				"kind":           "approval",
				"status":         "pending",
				"title":          "Sync Jane Doe (Acme Corp) to CRM",
				"description":    "Review lead before syncing.",
				"run_id":         "run_001",
				"step_id":        "approve_and_sync",
				"step_label":     "Approve & Sync to CRM",
				"created_at":     "2026-12-23T11:55:00Z",
				"updated_at":     "2026-12-23T11:55:00Z",
				"summary":        map[string]any{"company": "Acme Corp", "score": 95},
				"approve_text":   "Approve & Sync",
				"reject_text":    "Skip Lead",
				"deep_link_path": "/?tab=approvals&approval_id=apr_001",
				"actions":        []string{"approve", "reject"},
			},
			{
				"item_id":        "run_002",
				"kind":           "needs_attention",
				"status":         "needs_attention",
				"title":          "Schema mismatch on Approve & Sync",
				"description":    "Paused safely.",
				"run_id":         "run_002",
				"step_id":        "approve_and_sync",
				"step_label":     "Approve & Sync to CRM",
				"created_at":     "2026-12-23T11:50:00Z",
				"updated_at":     "2026-12-23T11:50:00Z",
				"error_message":  "missing required field org_id",
				"deep_link_path": "/?tab=runs&run_id=run_002",
				"actions":        []string{"replay", "cancel"},
			},
		},
	}
	snap1Bytes, _ := json.Marshal(snap1)

	syncDone := make(chan map[string]any, 1)
	go func() {
		syncDone <- h.MustOp(aliceToken, "inbox.sync", map[string]any{"app": appSlug})
	}()

	var syncJob dropapi.AgentJob
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		w := h.Request("GET", dropapi.AgentJobsRoute, nodeToken, "")
		var list dropapi.AgentJobsResult
		_ = json.Unmarshal(w.Body.Bytes(), &list)
		for _, j := range list.Jobs {
			if j.Kind == "inbox_sync" {
				syncJob = j
				break
			}
		}
		if syncJob.ID != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if syncJob.ID == "" {
		t.Fatal("expected inbox_sync job to be queued")
	}

	// Foreign node must NOT be able to complete Alice's node's job (404).
	resBody, _ := json.Marshal(dropapi.AgentJobResult{Success: true, StatusCode: 200, DurationMs: 18, InboxSnapshot: snap1Bytes})
	if w := h.Request("POST", dropapi.AgentJobsRoute+"/"+syncJob.ID+"/result", otherNodeToken, string(resBody)); w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 from foreign node, got %d %s", w.Code, w.Body.String())
	}
	if w := h.Request("POST", dropapi.AgentJobsRoute+"/"+syncJob.ID+"/result", nodeToken, string(resBody)); w.Code != http.StatusNoContent {
		t.Fatalf("expected 204 on inbox_sync result, got %d %s", w.Code, w.Body.String())
	}

	syncResult := <-syncDone
	if syncResult["counts"].(map[string]any)["total"].(float64) != 2 {
		t.Fatalf("expected 2 synced items, got %+v", syncResult["counts"])
	}

	// Verify me.badges.inbox_open == 2 and app.list / app.get show action_inbox_supported & inbox_open_count.
	meRes := h.MustOp(aliceToken, "me", nil)
	if meRes["badges"].(map[string]any)["inbox_open"].(float64) != 2 {
		t.Fatalf("expected badges.inbox_open=2, got %+v", meRes["badges"])
	}
	appDetail := h.MustOp(aliceToken, "app.get", map[string]any{"app": appID})["app"].(map[string]any)
	if appDetail["action_inbox_supported"] != true || appDetail["inbox_open_count"].(float64) != 2 {
		t.Fatalf("expected action_inbox_supported=true inbox_open_count=2, got %+v", appDetail)
	}

	// 3. Multi-tenant isolation checks!
	// Bob gets 404 (never 403) for Alice's app on inbox.list, inbox.sync, and inbox.act.
	if r := h.Op(bobToken, "inbox.list", map[string]any{"app": appID}, ""); r.Status != 404 {
		t.Fatalf("expected 404 for Bob inbox.list on Alice app, got %d %s", r.Status, r.Raw)
	}
	if r := h.Op(bobToken, "inbox.sync", map[string]any{"app": appSlug}, ""); r.Status != 404 {
		t.Fatalf("expected 404 for Bob inbox.sync on Alice app, got %d %s", r.Status, r.Raw)
	}
	if r := h.Op(bobToken, "inbox.act", map[string]any{"app": appID, "item_id": "apr_001", "kind": "approval", "action": "approve"}, ""); r.Status != 404 {
		t.Fatalf("expected 404 for Bob inbox.act on Alice app, got %d %s", r.Status, r.Raw)
	}
	// Bob's unfiltered inbox.list sees 0 items.
	bobList := h.MustOp(bobToken, "inbox.list", nil)
	if bobList["counts"].(map[string]any)["total"].(float64) != 0 {
		t.Fatalf("Bob must not see Alice inbox items: %+v", bobList)
	}
	// Node token refused on inbox ops (403).
	if r := h.Op(nodeToken, "inbox.list", nil, ""); r.Status != 403 {
		t.Fatalf("expected 403 for node token on inbox.list, got %d", r.Status)
	}
	// Collection rules on unfiltered PocketBase router: Alice sees 2, Bob sees 0, node sees 0, writes refused.
	if n := listCount(t, h, "/api/collections/inbox_items/records", aliceToken); n != 2 {
		t.Fatalf("Alice inbox_items rule count = %d, want 2", n)
	}
	if n := listCount(t, h, "/api/collections/inbox_items/records", bobToken); n != 0 {
		t.Fatalf("Bob inbox_items rule count = %d, want 0", n)
	}
	if n := listCount(t, h, "/api/collections/inbox_items/records", nodeToken); n != 0 {
		t.Fatalf("Node inbox_items rule count = %d, want 0", n)
	}
	// Public route allowlist blocks direct /api/collections/inbox_items/records (404).
	if w := h.Request("GET", "/api/collections/inbox_items/records", aliceToken, ""); w.Code != 404 {
		t.Fatalf("expected 404 on public /api/collections/inbox_items/records, got %d", w.Code)
	}

	// 4. inbox.act with idempotency_key, server-enforced actor_email, and fresh snapshot reconciliation!
	snap2 := map[string]any{
		"schema":       "drop.inbox/v1",
		"app":          "lead-triage",
		"app_name":     "Lead Triage",
		"generated_at": time.Now().UTC().Format(time.RFC3339),
		"revision":     "rev-002",
		"counts":       map[string]any{"approvals": 0, "needs_attention": 1, "failed": 0, "total": 1},
		"items":        snap1["items"].([]map[string]any)[1:],
	}
	snap2Bytes, _ := json.Marshal(snap2)

	actDone := make(chan droptest.OpResult, 1)
	go func() {
		actDone <- h.Op(aliceToken, "inbox.act", map[string]any{
			"app":     appID,
			"item_id": "apr_001",
			"kind":    "approval",
			"action":  "approve",
			"comment": "Looks great!",
		}, "act-key-1")
	}()

	var actJob dropapi.AgentJob
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		w := h.Request("GET", dropapi.AgentJobsRoute, nodeToken, "")
		var list dropapi.AgentJobsResult
		_ = json.Unmarshal(w.Body.Bytes(), &list)
		for _, j := range list.Jobs {
			if j.Kind == "inbox_action" {
				actJob = j
				break
			}
		}
		if actJob.ID != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if actJob.ID == "" {
		t.Fatal("expected inbox_action job to be queued")
	}
	var sentGuestReq dropapi.InboxActionRequest
	if err := json.Unmarshal([]byte(actJob.InboxPayload), &sentGuestReq); err != nil {
		t.Fatalf("decode guest action payload: %v", err)
	}
	if sentGuestReq.ActorEmail != "alice@acme.test" || sentGuestReq.Action != "approve" || sentGuestReq.ItemID != "apr_001" {
		t.Fatalf("unexpected guest action payload: %+v", sentGuestReq)
	}
	actResBody, _ := json.Marshal(dropapi.AgentJobResult{
		Success:       true,
		StatusCode:    200,
		DurationMs:    22,
		ActionResult:  json.RawMessage(`{"approval_id":"apr_001","status":"approved"}`),
		InboxSnapshot: snap2Bytes,
	})
	if w := h.Request("POST", dropapi.AgentJobsRoute+"/"+actJob.ID+"/result", nodeToken, string(actResBody)); w.Code != http.StatusNoContent {
		t.Fatalf("expected 204 on inbox_action result, got %d %s", w.Code, w.Body.String())
	}

	actOut := <-actDone
	if actOut.Status != 200 {
		t.Fatalf("inbox.act failed: %d %s", actOut.Status, actOut.Raw)
	}
	if actOut.Result["counts"].(map[string]any)["total"].(float64) != 1 {
		t.Fatalf("expected 1 remaining item after approve, got %+v", actOut.Result["counts"])
	}

	// Idempotent replay with same key succeeds without queueing a second job!
	replay := h.Op(aliceToken, "inbox.act", map[string]any{
		"app":     appID,
		"item_id": "apr_001",
		"kind":    "approval",
		"action":  "approve",
		"comment": "Looks great!",
	}, "act-key-1")
	if replay.Status != 200 || !replay.Replayed {
		t.Fatalf("expected replayed=true 200, got status=%d replayed=%v raw=%s", replay.Status, replay.Replayed, replay.Raw)
	}
	// Same key with different action conflicts with 409.
	conflict := h.Op(aliceToken, "inbox.act", map[string]any{
		"app":     appID,
		"item_id": "apr_001",
		"kind":    "approval",
		"action":  "reject",
	}, "act-key-1")
	if conflict.Status != 409 {
		t.Fatalf("expected 409 idempotency_conflict, got %d %s", conflict.Status, conflict.Raw)
	}

	// 5. Post-cron automatic inbox snapshot refresh!
	sched := h.MustOp(aliceToken, "schedule.create", map[string]any{
		"app":       appID,
		"name":      "daily-check",
		"cron_expr": "0 9 * * *",
		"timezone":  "UTC",
	})
	runRes := h.MustOp(aliceToken, "schedule.run", map[string]any{"schedule": sched["id"].(string)})
	cronJobID := runRes["job"].(string)
	wCron := h.Request("GET", dropapi.AgentJobsRoute, nodeToken, "")
	var cronJobs dropapi.AgentJobsResult
	_ = json.Unmarshal(wCron.Body.Bytes(), &cronJobs)
	foundSyncAfter := false
	for _, j := range cronJobs.Jobs {
		if j.ID == cronJobID && j.Kind == "cron" && j.SyncInboxAfter {
			foundSyncAfter = true
		}
	}
	if !foundSyncAfter {
		t.Fatalf("expected cron job %s to set SyncInboxAfter=true, got %+v", cronJobID, cronJobs.Jobs)
	}
	cronResBody, _ := json.Marshal(dropapi.AgentJobResult{
		Success:       true,
		StatusCode:    200,
		DurationMs:    40,
		InboxSnapshot: snap1Bytes, // re-populates 2 items automatically!
	})
	if w := h.Request("POST", dropapi.AgentJobsRoute+"/"+cronJobID+"/result", nodeToken, string(cronResBody)); w.Code != http.StatusNoContent {
		t.Fatalf("cron result with snapshot failed: %d %s", w.Code, w.Body.String())
	}
	afterCron := h.MustOp(aliceToken, "inbox.list", nil)
	if afterCron["counts"].(map[string]any)["total"].(float64) != 2 {
		t.Fatalf("expected post-cron snapshot to update inbox to 2 items, got %+v", afterCron["counts"])
	}

	// 6. Event-driven inbox snapshot push via POST /api/drop/agent/report (create/update AND delete).
	appRec, err := h.App.FindRecordById("apps", appID)
	if err != nil {
		t.Fatalf("find app: %v", err)
	}
	snapPush := map[string]any{
		"schema":       "drop.inbox/v1",
		"app":          "lead-triage",
		"app_name":     "Lead Triage",
		"generated_at": time.Now().UTC().Format(time.RFC3339),
		"revision":     "rev-push-003",
		"counts":       map[string]any{"approvals": 1, "needs_attention": 0, "failed": 0, "total": 1},
		"items": []map[string]any{
			{
				"item_id":        "apr_pushed_99",
				"kind":           "approval",
				"status":         "pending",
				"title":          "Pushed in real time from Flow",
				"run_id":         "run_999",
				"step_id":        "approve_and_sync",
				"created_at":     time.Now().UTC().Format(time.RFC3339),
				"updated_at":     time.Now().UTC().Format(time.RFC3339),
				"deep_link_path": "/?tab=approvals&approval_id=apr_pushed_99",
				"actions":        []string{"approve", "reject"},
			},
		},
	}
	snapPushBytes, _ := json.Marshal(snapPush)
	pushReport := dropapi.Report{
		Schema:       dropapi.ReportSchema,
		HostID:       hostA,
		AgentVersion: "0.1.0",
		DesiredSeq:   1,
		Apps:         []dropapi.AppReport{},
		InboxSnapshots: []dropapi.InboxReportSnapshot{
			{
				AppID:        appRec.GetString("nib_app_id"),
				DeploymentID: fmt.Sprintf("%s-dep-%d", appRec.GetString("nib_app_id"), appRec.GetInt("deployment_seq")),
				Revision:     "rev-push-003",
				Snapshot:     snapPushBytes,
			},
		},
	}
	pushReportBody, _ := json.Marshal(pushReport)
	if w := h.Request("POST", dropapi.AgentReportRoute, nodeToken, string(pushReportBody)); w.Code != http.StatusOK {
		t.Fatalf("report with inboxSnapshots failed: %d %s", w.Code, w.Body.String())
	} else {
		var repRes dropapi.ReportResult
		_ = json.Unmarshal(w.Body.Bytes(), &repRes)
		if len(repRes.AcceptedInbox) != 1 || repRes.AcceptedInbox[0] != appRec.GetString("nib_app_id") {
			t.Fatalf("expected acceptedInbox to contain %s, got %+v", appRec.GetString("nib_app_id"), repRes.AcceptedInbox)
		}
	}
	afterPush := h.MustOp(aliceToken, "inbox.list", nil)
	if afterPush["counts"].(map[string]any)["total"].(float64) != 1 {
		t.Fatalf("expected pushed snapshot to reconcile inbox to 1 item, got %+v", afterPush["counts"])
	}
	pushedItems := afterPush["items"].([]any)
	if pushedItems[0].(map[string]any)["item_id"] != "apr_pushed_99" {
		t.Fatalf("expected apr_pushed_99 after push, got %+v", pushedItems[0])
	}

	// Empty snapshot deletes the final item via PocketBase Delete (firing Realtime).
	snapEmpty, _ := json.Marshal(map[string]any{
		"schema":       "drop.inbox/v1",
		"app":          "lead-triage",
		"app_name":     "Lead Triage",
		"generated_at": time.Now().UTC().Format(time.RFC3339),
		"revision":     "rev-push-empty",
		"counts":       map[string]any{"approvals": 0, "needs_attention": 0, "failed": 0, "total": 0},
		"items":        []any{},
	})
	pushReport.InboxSnapshots[0].Revision = "rev-push-empty"
	pushReport.InboxSnapshots[0].Snapshot = snapEmpty
	emptyReportBody, _ := json.Marshal(pushReport)
	if w := h.Request("POST", dropapi.AgentReportRoute, nodeToken, string(emptyReportBody)); w.Code != http.StatusOK {
		t.Fatalf("empty inboxSnapshots report failed: %d %s", w.Code, w.Body.String())
	}
	afterEmpty := h.MustOp(aliceToken, "inbox.list", nil)
	if afterEmpty["counts"].(map[string]any)["total"].(float64) != 0 {
		t.Fatalf("expected empty snapshot to clear inbox, got %+v", afterEmpty["counts"])
	}

	// Restore 2 items for role-switch and leakscan checks.
	pushReport.InboxSnapshots[0].Revision = "rev-001"
	pushReport.InboxSnapshots[0].Snapshot = snap1Bytes
	restoreBody, _ := json.Marshal(pushReport)
	if w := h.Request("POST", dropapi.AgentReportRoute, nodeToken, string(restoreBody)); w.Code != http.StatusOK {
		t.Fatalf("restore inboxSnapshots report failed: %d %s", w.Code, w.Body.String())
	}

	// 7. Enterprise Demo instant role switch preserves session and cached inbox items.
	h.MustOp(aliceToken, "demo.set_role", map[string]any{"role": "admin"})
	h.MustOp(aliceToken, "demo.set_role", map[string]any{"role": "developer"})
	afterSwitch := h.MustOp(aliceToken, "inbox.list", nil)
	if afterSwitch["counts"].(map[string]any)["total"].(float64) != 2 {
		t.Fatalf("expected inbox preserved after demo role switch, got %+v", afterSwitch["counts"])
	}

	// 8. Leak scan across entire Drop DB and responses.
	rawList, _ := json.Marshal(afterSwitch)
	if strings.Contains(string(rawList), secretSentinel) {
		t.Fatal("secret sentinel found in inbox.list output")
	}
	leakscan.Require(t,
		[]leakscan.Sentinel{{Label: "app-secret", Value: secretSentinel}},
		leakscan.DB("drop.db", h.App.DB()),
		leakscan.Bytes("inbox.list", rawList),
		leakscan.Text("inbox.act", actOut.Raw),
	)
}
