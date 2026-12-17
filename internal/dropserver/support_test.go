package dropserver_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func decodeMap[T any](t *testing.T, m map[string]any) T {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSupportLifecycleIsolationAndWake(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	ownerTok := h.Token(h.Owner())
	_, aliceTok := h.User("alice@example.test", "user")
	_, bobTok := h.User("bob@example.test", "user")

	// Non-admin cannot access admin wake/incident operations.
	for _, op := range []string{"wake.status", "wake.token", "wake.test", "wake_webhook.status", "wake_webhook.set", "incident.list"} {
		r := h.Op(aliceTok, op, map[string]any{})
		if r.Status != http.StatusForbidden {
			t.Fatalf("user calling %s: status=%d, want 403 (%s)", op, r.Status, r.Raw)
		}
	}

	// Admin mints a wake token and subscribes to /.well-known/drop/wake.
	tok := decodeMap[dropapi.WakeTokenResult](t, h.MustOp(ownerTok, "wake.token", map[string]any{"topics": []string{"support", "incidents"}}))
	if !strings.HasPrefix(tok.Token, "pcw1.") {
		t.Fatalf("expected pcw1. token, got %q", tok.Token)
	}

	// Anonymous request to /.well-known/drop/wake is refused with 401.
	anonW := h.Request(http.MethodGet, dropapi.WakeRoute, "", "")
	if anonW.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous wake stream: status=%d, want 401", anonW.Code)
	}

	// Open live SSE wake stream with admin's pcw1. token.
	ts := httptest.NewServer(h.Server.Public())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+dropapi.WakeRoute, nil)
	sseReq.Host = droptest.Domain
	sseReq.Header.Set("Authorization", "Bearer "+tok.Token)
	resp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("connecting to wake SSE: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("wake SSE status=%d, want 200", resp.StatusCode)
	}

	eventsCh := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data:") {
				eventsCh <- line
			}
		}
	}()

	// Alice opens a bug ticket (notify_email defaults to true).
	created := decodeMap[dropapi.SupportTicketResult](t, h.MustOp(aliceTok, "support.create", map[string]any{
		"kind":    "bug",
		"subject": "Cannot connect custom domain",
		"body":    "I get an error when checking DNS.",
	}))
	if created.Ticket.ID == "" || !created.Ticket.NotifyEmail || created.Ticket.Status != "open" {
		t.Fatalf("unexpected created ticket: %+v", created.Ticket)
	}
	if _, ok := created.Ticket.Diagnostics["account_limits"].(map[string]any); !ok {
		t.Fatalf("expected diagnostics.account_limits in created ticket, got %+v", created.Ticket.Diagnostics)
	}
	adminView := decodeMap[dropapi.SupportTicketResult](t, h.MustOp(ownerTok, "support.get", map[string]any{"ticket": created.Ticket.ID}))
	if adminView.LiveContext == nil || adminView.LiveContext.AccountLimits == nil || adminView.LiveContext.AccountLimits.AppLimit <= 0 {
		t.Fatalf("expected live_context.account_limits for admin, got %+v", adminView.LiveContext)
	}
	adminMe := decodeMap[dropapi.Me](t, h.MustOp(ownerTok, "me", map[string]any{}))
	if adminMe.Badges == nil || adminMe.Badges.SupportOpen != 1 {
		t.Fatalf("expected admin me.badges.support_open=1, got %+v", adminMe.Badges)
	}

	// Admin SSE wake stream must receive an opaque doorbell ring on topic=support (never user prose).
	select {
	case line := <-eventsCh:
		if !strings.Contains(line, `"topic":"support"`) {
			t.Fatalf("expected support wake event, got %s", line)
		}
		if strings.Contains(line, "Cannot connect") || strings.Contains(line, "alice@example.test") {
			t.Fatalf("wake event leaked user prose/PII: %s", line)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for support wake SSE event")
	}

	// Isolation: Bob gets 404 on Alice's ticket and cannot list all tickets.
	if r := h.Op(bobTok, "support.get", map[string]any{"ticket": created.Ticket.ID}); r.Status != http.StatusNotFound {
		t.Fatalf("bob reading alice ticket: status=%d, want 404", r.Status)
	}
	if r := h.Op(bobTok, "support.reply", map[string]any{"ticket": created.Ticket.ID, "body": "hijack"}); r.Status != http.StatusNotFound {
		t.Fatalf("bob replying to alice ticket: status=%d, want 404", r.Status)
	}
	if r := h.Op(bobTok, "support.list", map[string]any{"all": true}); r.Status != http.StatusForbidden {
		t.Fatalf("bob listing all tickets: status=%d, want 403", r.Status)
	}

	// Admin adds an internal note (must stay hidden from Alice and queue no email).
	noteRes := decodeMap[dropapi.SupportReplyResult](t, h.MustOp(ownerTok, "support.reply", map[string]any{
		"ticket":        created.Ticket.ID,
		"body":          "Internal triage note for agent.",
		"internal_note": true,
	}))
	if noteRes.EmailQueued {
		t.Fatal("internal note must not queue customer email")
	}

	// Admin posts a public reply (must queue customer email and move status to waiting_on_user).
	pubRes := decodeMap[dropapi.SupportReplyResult](t, h.MustOp(ownerTok, "support.reply", map[string]any{
		"ticket": created.Ticket.ID,
		"body":   "Thanks! We checked your DNS record and it is propagating now.",
	}))
	if !pubRes.EmailQueued || pubRes.Ticket.Status != "waiting_on_user" {
		t.Fatalf("unexpected admin public reply result: %+v", pubRes)
	}
	aliceMe := decodeMap[dropapi.Me](t, h.MustOp(aliceTok, "me", map[string]any{}))
	if aliceMe.Badges == nil || aliceMe.Badges.SupportWaitingOnUser != 1 {
		t.Fatalf("expected alice me.badges.support_waiting_on_user=1, got %+v", aliceMe.Badges)
	}
	adminMeAfter := decodeMap[dropapi.Me](t, h.MustOp(ownerTok, "me", map[string]any{}))
	if adminMeAfter.Badges != nil && adminMeAfter.Badges.SupportOpen != 0 {
		t.Fatalf("expected admin me.badges.support_open=0 after reply, got %+v", adminMeAfter.Badges)
	}

	// Alice sees the public reply, never the internal note.
	aliceView := decodeMap[dropapi.SupportTicketResult](t, h.MustOp(aliceTok, "support.get", map[string]any{"ticket": created.Ticket.ID}))
	if len(aliceView.Messages) != 2 {
		t.Fatalf("alice should see 2 public messages, got %d", len(aliceView.Messages))
	}
	for _, m := range aliceView.Messages {
		if m.InternalNote || strings.Contains(m.Body, "Internal triage") {
			t.Fatalf("internal note leaked to customer: %+v", m)
		}
	}

	// Alice turns off email notifications (opt-out).
	updated := decodeMap[dropapi.SupportTicketResult](t, h.MustOp(aliceTok, "support.update", map[string]any{"ticket": created.Ticket.ID, "notify_email": false}))
	if updated.Ticket.NotifyEmail {
		t.Fatal("expected notify_email=false after opt-out")
	}
	pubRes2 := decodeMap[dropapi.SupportReplyResult](t, h.MustOp(ownerTok, "support.reply", map[string]any{
		"ticket": created.Ticket.ID,
		"body":   "Following up without email.",
	}))
	if pubRes2.EmailQueued {
		t.Fatal("expected no email queued after user opted out")
	}
}

func TestIncidentsFromNodeReportAndHTTP5xx(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	ownerTok := h.Token(h.Owner())
	_, aliceTok := h.User("alice@example.test", "developer")

	// Register a node and sign in as node.
	nodeRes := h.MustOp(ownerTok, "node.create", map[string]any{"name": "node-inc", "host_id": "host-inc-1"})
	password := nodeRes["password"].(string)
	authW := h.Request(http.MethodPost, dropapi.NodeAuthRoute, "", `{"identity":"node-inc","password":`+jsonString(password)+`}`)
	if authW.Code != http.StatusOK {
		t.Fatalf("node auth failed: %d %s", authW.Code, authW.Body)
	}
	var authBody struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(authW.Body.Bytes(), &authBody)
	nodeToken := authBody.Token

	appID := newApp(t, h, aliceTok, "inc-app")
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": appID, "node": "node-inc"})

	// Send node report with phase=failed + HTTP 5xx counters.
	rep := dropapi.Report{
		Schema:           dropapi.ReportSchema,
		HostID:           "host-inc-1",
		AgentVersion:     "0.42.0",
		DesiredSeq:       1,
		AcceptedRevision: "drop-1-abcdef123456",
		Nibrunner: &dropapi.HostReport{
			State:       "ready",
			ReportedAt:  time.Now().UTC().Format(time.RFC3339),
			Capacity:    map[string]any{"vcpuCount": 4, "memoryMib": 8192, "cacheBytes": 100 << 30},
			Allocatable: map[string]any{"vcpuCount": 4, "memoryMib": 8192, "cacheBytes": 100 << 30},
			Versions:    map[string]any{"appSupportUrl": true},
		},
		Apps: []dropapi.AppReport{
			{
				AppID:        "d-" + appID,
				DeploymentID: "d-" + appID + "-dep-1",
				Phase:        "failed",
				Message:      "container exited with status 1",
				RestartCount: 3,
				HTTPMetrics: &dropapi.AppHTTPMetrics{
					DeploymentID:      "d-" + appID + "-dep-1",
					Seq:               1,
					Total:             20,
					Status4xx:         2,
					Status5xx:         5,
					Status502_503_504: 3,
				},
			},
		},
	}
	raw, _ := json.Marshal(rep)
	w := h.Request(http.MethodPost, dropapi.AgentReportRoute, nodeToken, string(raw))
	if w.Code != http.StatusOK {
		t.Fatalf("node report failed: %d %s", w.Code, w.Body)
	}

	incList := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"status": "open"}))
	kinds := map[string]bool{}
	for _, inc := range incList.Incidents {
		kinds[inc.Kind] = true
	}
	if !kinds["app_phase"] || !kinds["app_crash"] || !kinds["app_http_5xx"] {
		t.Fatalf("expected app_phase, app_crash, and app_http_5xx incidents, got %v", kinds)
	}
	if incList.Summary.RecentHTTP5xx != 5 {
		t.Fatalf("expected RecentHTTP5xx=5, got %d", incList.Summary.RecentHTTP5xx)
	}

	// Next report recovers the app to running: app_phase incident should auto-resolve.
	rep.Apps[0].Phase = "running"
	rep.Apps[0].Message = ""
	rep.Apps[0].HTTPMetrics = nil
	raw2, _ := json.Marshal(rep)
	w2 := h.Request(http.MethodPost, dropapi.AgentReportRoute, nodeToken, string(raw2))
	if w2.Code != http.StatusOK {
		t.Fatalf("recovery report failed: %d %s", w2.Code, w2.Body)
	}
	resolved := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"kind": "app_phase", "status": "resolved"}))
	if len(resolved.Incidents) != 1 {
		t.Fatalf("expected app_phase incident auto-resolved, got %+v", resolved.Incidents)
	}
}

func TestSupportAndIncidentOpsAfterAppDeleted(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	ownerTok := h.Token(h.Owner())
	_, aliceTok := h.User("alice@example.test", "developer")

	appID := newApp(t, h, aliceTok, "ephemeral-app")
	appRec, err := h.App.FindRecordById("apps", appID)
	if err != nil {
		t.Fatalf("find app: %v", err)
	}
	slug := appRec.GetString("slug")

	// Open a support ticket linked to the app.
	ticket := decodeMap[dropapi.SupportTicketResult](t, h.MustOp(aliceTok, "support.create", map[string]any{
		"kind":    "bug",
		"app":     appID,
		"subject": "App bug before deletion",
		"body":    "Something broke before I deleted this app.",
	})).Ticket
	if ticket.App != appID {
		t.Fatalf("expected ticket.app=%q, got %q", appID, ticket.App)
	}

	// Register a node and trigger an app-linked incident.
	nodeRes := h.MustOp(ownerTok, "node.create", map[string]any{"name": "node-del", "host_id": "host-del-1"})
	authW := h.Request(http.MethodPost, dropapi.NodeAuthRoute, "", `{"identity":"node-del","password":`+jsonString(nodeRes["password"].(string))+`}`)
	if authW.Code != http.StatusOK {
		t.Fatalf("node auth failed: %d %s", authW.Code, authW.Body)
	}
	var authBody struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(authW.Body.Bytes(), &authBody)
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": appID, "node": "node-del"})
	rep := dropapi.Report{
		Schema:           dropapi.ReportSchema,
		HostID:           "host-del-1",
		AgentVersion:     "0.43.1",
		DesiredSeq:       1,
		AcceptedRevision: "drop-1-abcdef123456",
		Nibrunner: &dropapi.HostReport{
			State:       "ready",
			ReportedAt:  time.Now().UTC().Format(time.RFC3339),
			Capacity:    map[string]any{"vcpuCount": 4, "memoryMib": 8192, "cacheBytes": 100 << 30},
			Allocatable: map[string]any{"vcpuCount": 4, "memoryMib": 8192, "cacheBytes": 100 << 30},
		},
		Apps: []dropapi.AppReport{{
			AppID:        "d-" + appID,
			DeploymentID: "d-" + appID + "-dep-1",
			Phase:        "failed",
			Message:      "exit status 1",
		}},
	}
	raw, _ := json.Marshal(rep)
	if w := h.Request(http.MethodPost, dropapi.AgentReportRoute, authBody.Token, string(raw)); w.Code != http.StatusOK {
		t.Fatalf("node report failed: %d %s", w.Code, w.Body)
	}
	incList := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"kind": "app_phase", "status": "open"}))
	if len(incList.Incidents) != 1 {
		t.Fatalf("expected 1 open app_phase incident, got %d", len(incList.Incidents))
	}
	incID := incList.Incidents[0].ID

	// Unplace and permanently delete the app (remove its apps row).
	h.MustOp(ownerTok, "placement.clear", map[string]any{"app": appID})
	h.MustOp(aliceTok, "app.delete", map[string]any{"app": appID, "confirm_slug": slug})
	// Simulate completed deletion teardown removing the apps row.
	if _, err := h.App.DB().NewQuery("DELETE FROM apps WHERE id={:id}").Bind(map[string]any{"id": appID}).Execute(); err != nil {
		t.Fatalf("delete app row: %v", err)
	}

	// Replying to and closing/reopening the support ticket must succeed even though its app is gone.
	replyRes := decodeMap[dropapi.SupportReplyResult](t, h.MustOp(aliceTok, "support.reply", map[string]any{
		"ticket": ticket.ID,
		"body":   "I deleted the app, closing this ticket.",
	}))
	if replyRes.Message.ID == "" {
		t.Fatalf("expected reply message id, got %+v", replyRes)
	}
	closed := decodeMap[dropapi.SupportTicketResult](t, h.MustOp(aliceTok, "support.update", map[string]any{
		"ticket":       ticket.ID,
		"status":       "closed",
		"notify_email": false,
	}))
	if closed.Ticket.Status != "closed" || closed.Ticket.NotifyEmail {
		t.Fatalf("expected closed ticket with notify_email=false, got %+v", closed.Ticket)
	}

	// Updating the incident linked to the deleted app must also succeed.
	incRes := decodeMap[dropapi.IncidentResult](t, h.MustOp(ownerTok, "incident.update", map[string]any{
		"incident": incID,
		"status":   "resolved",
	}))
	if incRes.Incident.Status != "resolved" {
		t.Fatalf("expected resolved incident, got %+v", incRes.Incident)
	}
}

func TestHTTPMetricsCursorPersistsAcrossRestart(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	ownerTok := h.Token(h.Owner())
	_, aliceTok := h.User("alice-cursor@example.test", "developer")

	nodeRes := h.MustOp(ownerTok, "node.create", map[string]any{"name": "node-cur", "host_id": "host-cur-1"})
	authW := h.Request(http.MethodPost, dropapi.NodeAuthRoute, "", `{"identity":"node-cur","password":`+jsonString(nodeRes["password"].(string))+`}`)
	if authW.Code != http.StatusOK {
		t.Fatalf("node auth failed: %d %s", authW.Code, authW.Body)
	}
	var authBody struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(authW.Body.Bytes(), &authBody)
	nodeToken := authBody.Token

	appID := newApp(t, h, aliceTok, "cursor-app")
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": appID, "node": "node-cur"})
	depID := "d-" + appID + "-dep-1"

	send := func(seq, total, s5, s502 int64) {
		t.Helper()
		rep := dropapi.Report{
			Schema:           dropapi.ReportSchema,
			HostID:           "host-cur-1",
			AgentVersion:     "0.43.2",
			DesiredSeq:       1,
			AcceptedRevision: "drop-1-abcdef123456",
			Nibrunner: &dropapi.HostReport{
				State:       "ready",
				ReportedAt:  time.Now().UTC().Format(time.RFC3339),
				Capacity:    map[string]any{"vcpuCount": 4, "memoryMib": 8192, "cacheBytes": 100 << 30},
				Allocatable: map[string]any{"vcpuCount": 4, "memoryMib": 8192, "cacheBytes": 100 << 30},
			},
			Apps: []dropapi.AppReport{{
				AppID:        "d-" + appID,
				DeploymentID: depID,
				Phase:        "running",
				HTTPMetrics: &dropapi.AppHTTPMetrics{
					DeploymentID:      depID,
					Seq:               seq,
					Total:             total,
					Status5xx:         s5,
					Status502_503_504: s502,
				},
			}},
		}
		raw, _ := json.Marshal(rep)
		if w := h.Request(http.MethodPost, dropapi.AgentReportRoute, nodeToken, string(raw)); w.Code != http.StatusOK {
			t.Fatalf("node report failed: %d %s", w.Code, w.Body)
		}
	}

	// First report opens the incident and persists the cursor.
	send(1, 10, 7, 7)
	incList := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"kind": "app_http_5xx", "status": "open"}))
	if len(incList.Incidents) != 1 || incList.Incidents[0].Count != 1 || incList.Summary.RecentHTTP5xx != 7 {
		t.Fatalf("unexpected initial incident state: %+v", incList)
	}
	incID := incList.Incidents[0].ID

	// Resolve the incident and simulate a control-plane restart (empty in-memory cursor cache).
	h.MustOp(ownerTok, "incident.update", map[string]any{"incident": incID, "status": "resolved"})
	h.App.Store().Remove("dropHTTPMetricsState")

	// Re-sending the exact same cumulative report must NOT double-count or reopen the incident.
	send(1, 10, 7, 7)
	afterRestart := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"kind": "app_http_5xx", "status": "open"}))
	if len(afterRestart.Incidents) != 0 || afterRestart.Summary.RecentHTTP5xx != 7 {
		t.Fatalf("restart double-counted metrics or reopened incident: %+v", afterRestart)
	}

	// Genuine new 5xx errors after restart must count only the delta (+2).
	send(2, 12, 9, 9)
	afterNew := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"kind": "app_http_5xx", "status": "open"}))
	if len(afterNew.Incidents) != 1 || afterNew.Summary.RecentHTTP5xx != 9 {
		t.Fatalf("expected delta +2 (total 9) and 1 open incident, got %+v", afterNew)
	}
	if gotDelta, _ := afterNew.Incidents[0].Detail["delta_5xx"].(float64); gotDelta != 2 {
		t.Fatalf("expected delta_5xx=2, got %+v", afterNew.Incidents[0].Detail)
	}
}

func TestSuspendedOwnerAppStoppedStatusAndNoHTTP5xxIncident(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	ownerTok := h.Token(h.Owner())
	alice, aliceTok := h.User("alice-susp@example.test", "user")
	_, bobTok := h.User("bob-other@example.test", "user")

	nodeRes := h.MustOp(ownerTok, "node.create", map[string]any{"name": "node-susp", "host_id": "host-susp-1"})
	authW := h.Request(http.MethodPost, dropapi.NodeAuthRoute, "", `{"identity":"node-susp","password":`+jsonString(nodeRes["password"].(string))+`}`)
	if authW.Code != http.StatusOK {
		t.Fatalf("node auth failed: %d %s", authW.Code, authW.Body)
	}
	var authBody struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(authW.Body.Bytes(), &authBody)
	nodeToken := authBody.Token

	appID := newApp(t, h, aliceTok, "susp-app")
	seedRelease(t, h, aliceTok, appID, []byte("bin-v1"), true)
	appRec, err := h.App.FindRecordById("apps", appID)
	if err != nil {
		t.Fatalf("find app: %v", err)
	}
	appSlug := appRec.GetString("slug")
	dep1 := fmt.Sprintf("d-%s-dep-%d", appID, appRec.GetInt("deployment_seq"))
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": appID, "node": "node-susp"})

	send := func(dep, phase string, m *dropapi.AppHTTPMetrics) {
		t.Helper()
		rep := dropapi.Report{
			Schema:           dropapi.ReportSchema,
			HostID:           "host-susp-1",
			AgentVersion:     "0.43.2",
			DesiredSeq:       1,
			AcceptedRevision: "drop-1-abcdef123456",
			Nibrunner: &dropapi.HostReport{
				State:       "ready",
				ReportedAt:  time.Now().UTC().Format(time.RFC3339),
				Capacity:    map[string]any{"vcpuCount": 4, "memoryMib": 8192, "cacheBytes": 100 << 30},
				Allocatable: map[string]any{"vcpuCount": 4, "memoryMib": 8192, "cacheBytes": 100 << 30},
			},
			Apps: []dropapi.AppReport{{
				AppID:        "d-" + appID,
				DeploymentID: dep,
				Phase:        phase,
				HTTPMetrics:  m,
			}},
		}
		raw, _ := json.Marshal(rep)
		if w := h.Request(http.MethodPost, dropapi.AgentReportRoute, nodeToken, string(raw)); w.Code != http.StatusOK {
			t.Fatalf("node report failed: %d %s", w.Code, w.Body)
		}
	}

	send(dep1, "running", &dropapi.AppHTTPMetrics{DeploymentID: dep1, Seq: 1, Total: 5, Status5xx: 2, Status502_503_504: 2})

	// Admin must be able to filter incidents and fetch diagnostics for another user's app by slug or ID.
	bySlug := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"app": appSlug, "status": "open"}))
	if len(bySlug.Incidents) != 1 || bySlug.Incidents[0].App != appID {
		t.Fatalf("expected admin incident.list by slug to return 1 incident, got %+v", bySlug)
	}
	diagRes := h.MustOp(ownerTok, "support.diagnostics", map[string]any{"app": appSlug})
	diagObj, _ := diagRes["diagnostics"].(map[string]any)
	appDiag, _ := diagObj["app"].(map[string]any)
	if appDiag["slug"] != appSlug {
		t.Fatalf("expected admin support.diagnostics by slug to include app, got %+v", diagRes)
	}
	// Another non-admin user must still get 404.
	wantError(t, h.Op(bobTok, "support.diagnostics", map[string]any{"app": appSlug}), http.StatusNotFound, dropapi.CodeNotFound)

	// Suspend the owner and bump deployment_seq (simulating catalog.upgrade_app while suspended).
	h.MustOp(ownerTok, "user.set", map[string]any{"user": alice.Id, "suspended": true})
	appRec, _ = h.App.FindRecordById("apps", appID)
	appRec.Set("deployment_seq", appRec.GetInt("deployment_seq")+1)
	if err := h.App.Save(appRec); err != nil {
		t.Fatalf("bump deployment_seq: %v", err)
	}

	// Node reports old dep-1 as deploying/stopped with 503 metrics: incident must auto-resolve,
	// metrics must not accumulate, and app.status must show stopped (not deploying).
	send(dep1, "deploying", &dropapi.AppHTTPMetrics{DeploymentID: dep1, Seq: 2, Total: 12, Status5xx: 9, Status502_503_504: 9})

	openInc := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"app": appID, "status": "open"}))
	if len(openInc.Incidents) != 0 {
		t.Fatalf("expected open app_http_5xx auto-resolved for suspended owner, got %+v", openInc.Incidents)
	}
	if openInc.Summary.RecentHTTP5xx != 2 {
		t.Fatalf("expected suspended 503s ignored (RecentHTTP5xx still 2), got %d", openInc.Summary.RecentHTTP5xx)
	}

	st := decodeMap[dropapi.Status](t, h.MustOp(ownerTok, "app.status", map[string]any{"app": appID}))
	if st.Phase != dropapi.PhaseStopped || st.Message != "Stopped because the owner account is suspended." {
		t.Fatalf("expected phase=stopped with suspension message, got phase=%q message=%q", st.Phase, st.Message)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
