package dropserver_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dnsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/render"
)

func decodeView(t *testing.T, r droptest.OpResult) dropapi.CustomDomainView {
	t.Helper()
	b, err := json.Marshal(r.Result)
	if err != nil {
		t.Fatal(err)
	}
	var view dropapi.CustomDomainView
	if err := json.Unmarshal(b, &view); err != nil {
		t.Fatal(err)
	}
	return view
}

func TestCustomDomainLifecycleBillingGraceAndProtocol(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	dropserver.SetClockForTest(h.App, func() time.Time { return now })

	fakeCF := dnsx.NewFakeCustomHostnames(false) // starts pending, activates via SetStatus
	s := dropserver.ServicesOfForTest(h.App)
	s.AppDomain = "bigconfig.online"
	s.CustomHostnames = fakeCF
	s.LookupCNAME = func(_ context.Context, host string) (string, error) {
		switch host {
		case "links.creator.example":
			return "bigconfig.online.", nil
		case "_acme-challenge.links.creator.example":
			return "links.creator.example.dev0000000000000.dcv.cloudflare.com.", nil
		default:
			return "", nil
		}
	}
	dropserver.SetServices(h.App, s)

	ownerTok := h.Token(h.Owner())
	userA, tokA := h.User("creator-a@example.test", "developer")
	_, tokB := h.User("creator-b@example.test", "user")

	// Give user A €5.00 (500 credits = 500_000_000 microcredits).
	if r := h.Op(ownerTok, "billing.adjust", map[string]any{
		"account": userA.Id, "microcredits": int64(500_000_000),
	}, "topup-a-1"); r.Status != http.StatusOK {
		t.Fatalf("billing.adjust = %d %s", r.Status, r.Raw)
	}

	// Register an active shared node before creating the dev app so it places automatically.
	_, _, nodeTok := h.Node("node-cd", "host-cd")
	reportBody, _ := json.Marshal(dropapi.Report{
		Schema:       dropapi.ReportSchema,
		HostID:       "host-cd",
		AgentVersion: "0.36.0",
		Nibrunner: &dropapi.HostReport{
			State:       "ready",
			Versions:    map[string]any{dropapi.CustomPublicIngress: true, "cpuWeight": true},
			Capacity:    map[string]any{"vcpu": 8, "memoryMib": 16384},
			Allocatable: map[string]any{"vcpu": 8, "memoryMib": 16384},
		},
		Apps: []dropapi.AppReport{},
	})
	if w := h.Request(http.MethodPost, "/api/drop/agent/report", nodeTok, string(reportBody)); w.Code != http.StatusOK {
		t.Fatalf("agent report = %d %s", w.Code, w.Body.String())
	}
	if pr := h.Op(ownerTok, "node.set_pool", map[string]any{"node": "node-cd", "pool": "shared"}); pr.Status != http.StatusOK {
		t.Fatalf("node.set_pool = %d %s", pr.Status, pr.Raw)
	}

	appID := newDevApp(t, h, tokA, "dev-my-links")
	// Attach a release and placement on node-cd so desired.json renders the app.
	relCol, _ := h.App.FindCollectionByNameOrId("releases")
	relRec := core.NewRecord(relCol)
	sha := strings.Repeat("a", 64)
	relRec.Set("app", appID)
	relRec.Set("owner", userA.Id)
	relRec.Set("sha256", sha)
	relRec.Set("s3_key", "releases/"+sha)
	relRec.Set("size_bytes", 1024)
	if err := h.App.Save(relRec); err != nil {
		t.Fatal(err)
	}
	appRec, _ := h.App.FindRecordById("apps", appID)
	appRec.Set("developer_private", false)
	appRec.Set("hostname", appRec.GetString("slug")+".bigconfig.online")
	appRec.Set("current_release", relRec.Id)
	if err := h.App.Save(appRec); err != nil {
		t.Fatal(err)
	}
	if _, err := h.App.DB().NewQuery(`INSERT OR IGNORE INTO placements(id,app,node) VALUES('plcd00000000001',{:a},(SELECT id FROM nodes WHERE name='node-cd'))`).
		Bind(dbx.Params{"a": appID}).Execute(); err != nil {
		t.Fatal(err)
	}

	// 0. Unfunded user (overdraft OR micro-balance < 1 prepaid day = 4 credits) cannot attach a custom domain.
	for _, bal := range []int64{-3_240_000, 0, 1_000_000, 3_999_999} {
		if _, err := h.App.DB().NewQuery(`UPDATE drop_credit_accounts SET balance={:b}, blocked=0 WHERE owner={:o}`).
			Bind(dbx.Params{"b": bal, "o": userA.Id}).Execute(); err != nil {
			t.Fatal(err)
		}
		if r := h.Op(tokA, "custom_domain.set", map[string]any{"app": appID, "hostname": "links.creator.example"}); r.Status != http.StatusConflict {
			t.Fatalf("balance=%d custom_domain.set = %d %s, want 409", bal, r.Status, r.Raw)
		}
	}
	if _, err := h.App.DB().NewQuery(`UPDATE drop_credit_accounts SET balance=500000000, blocked=0 WHERE owner={:o}`).
		Bind(dbx.Params{"o": userA.Id}).Execute(); err != nil {
		t.Fatal(err)
	}

	// 1. Platform domain is rejected.
	if r := h.Op(tokA, "custom_domain.set", map[string]any{"app": appID, "hostname": "foo.bigconfig.online"}); r.Status != http.StatusBadRequest {
		t.Fatalf("platform hostname = %d %s, want 400", r.Status, r.Raw)
	}

	// 2. Attach subdomain custom domain -> pending with DCV txt + 2 records + Day 1 prepaid immediately!
	r := h.Op(tokA, "custom_domain.set", map[string]any{"app": appID, "hostname": "Links.Creator.Example."})
	if r.Status != http.StatusOK {
		t.Fatalf("custom_domain.set = %d %s", r.Status, r.Raw)
	}
	view := decodeView(t, r)
	if view.Domain == nil || view.Domain.Hostname != "links.creator.example" || view.Domain.State != "pending" || view.Domain.DCVMethod != "txt" {
		t.Fatalf("unexpected set view: %+v", view.Domain)
	}
	if view.Domain.BilledThrough != now.Unix()+86400 {
		t.Fatalf("expected Day 1 prepaid billed_through=%d, got %d", now.Unix()+86400, view.Domain.BilledThrough)
	}
	if len(view.Domain.RequiredRecords) != 2 || view.DailyMicrocredits != 4_000_000 || view.Domain.DailyMicrocredits != 4_000_000 {
		t.Fatalf("unexpected records/pricing: %+v", view)
	}
	var day1Billed int64
	if err := h.App.DB().NewQuery(`SELECT COALESCE(-SUM(delta),0) FROM drop_credit_ledger WHERE owner={:o} AND kind='custom_domain'`).
		Bind(dbx.Params{"o": userA.Id}).Row(&day1Billed); err != nil {
		t.Fatal(err)
	}
	if day1Billed != 4_000_000 {
		t.Fatalf("Day 1 prepaid billing = %d microcredits, want 4000000", day1Billed)
	}

	// 3. Isolation: User B gets 404 on get/check/delete for User A's app.
	for _, op := range []string{"custom_domain.get", "custom_domain.check", "custom_domain.delete"} {
		if iso := h.Op(tokB, op, map[string]any{"app": appID}); iso.Status != http.StatusNotFound {
			t.Fatalf("isolation %s for userB = %d, want 404", op, iso.Status)
		}
	}

	// 4. Simulate Cloudflare activating hostname -> check activates it and verifies DNS.
	cfID := dropserver.FindCustomDomainCloudflareIDForTest(h.App, appID)
	if cfID == "" {
		t.Fatal("missing cloudflare id")
	}
	wantOrigin := appRec.GetString("slug") + ".bigconfig.online"
	if got := fakeCF.Hostnames[cfID].CustomOriginServer; got != wantOrigin {
		t.Fatalf("custom_origin_server = %q, want %q", got, wantOrigin)
	}
	fakeCF.SetStatus(cfID, "active", "active")
	r = h.Op(tokA, "custom_domain.check", map[string]any{"app": appID})
	if r.Status != http.StatusOK {
		t.Fatalf("custom_domain.check = %d %s", r.Status, r.Raw)
	}
	view = decodeView(t, r)
	if view.Domain == nil || view.Domain.State != "active" || view.Domain.ActivatedAt != now.Unix() {
		t.Fatalf("expected active domain, got %+v", view.Domain)
	}
	for _, rec := range view.Domain.RequiredRecords {
		if rec.Verified == nil || !*rec.Verified {
			t.Fatalf("expected DNS verified for %+v", rec)
		}
	}

	// 5. Verify agent desired document + render emit kind:"custom" and DROP_CUSTOM_DOMAIN.
	dw := h.Request(http.MethodGet, "/api/drop/agent/desired", nodeTok, "")
	if dw.Code != http.StatusOK {
		t.Fatalf("agent desired = %d %s", dw.Code, dw.Body.String())
	}
	var desiredDoc dropapi.Desired
	if err := json.Unmarshal(dw.Body.Bytes(), &desiredDoc); err != nil {
		t.Fatal(err)
	}
	if len(desiredDoc.Apps) != 1 {
		t.Fatalf("desired apps = %d, want 1; doc=%s", len(desiredDoc.Apps), dw.Body.String())
	}
	if desiredDoc.Apps[0].CustomDomain != "links.creator.example" {
		t.Fatalf("desired CustomDomain = %q, want links.creator.example", desiredDoc.Apps[0].CustomDomain)
	}
	out, err := render.Render(render.Input{
		HostID:     "host-cd",
		DesiredSeq: desiredDoc.DesiredSeq,
		Apps:       []render.App{desiredDoc.Apps[0].App},
		Limits:     render.Limits{AllowedHostSuffix: ".bigconfig.online", SSMPrefix: "/drop", CPUWeight: true},
	})
	if err != nil || len(out.Rejected) != 0 {
		t.Fatalf("render failed: err=%v rejected=%v", err, out.Rejected)
	}
	if !strings.Contains(string(out.Document), `"DROP_CUSTOM_DOMAIN": "links.creator.example"`) {
		t.Fatalf("expected DROP_CUSTOM_DOMAIN in rendered desired.json: %s", string(out.Document))
	}

	// 6. Changing euro_micros_per_credit does NOT affect daily credit pricing.
	//    Advance 1 day -> Day 2 prepaid is charged (exact integer: 2 * 4 credits = 8,000,000).
	h.MustOp(ownerTok, "billing.configure", map[string]any{"euro_micros_per_credit": 20_000})
	now = now.Add(24 * time.Hour)
	if err := dropserver.MaintainCustomDomainsForTest(context.Background(), h.App, now); err != nil {
		t.Fatal(err)
	}
	var billed int64
	if err := h.App.DB().NewQuery(`SELECT COALESCE(-SUM(delta),0) FROM drop_credit_ledger WHERE owner={:o} AND kind='custom_domain'`).
		Bind(dbx.Params{"o": userA.Id}).Row(&billed); err != nil {
		t.Fatal(err)
	}
	if billed != 8_000_000 {
		t.Fatalf("2-day prepaid billing = %d microcredits, want 8000000", billed)
	}

	// 7. Credits drop below 1 day during already-prepaid Day 2 -> stays active until Day 2 ends,
	//    then pauses & deletes from Cloudflare immediately at renewal (now >= billed_through).
	if _, err := h.App.DB().NewQuery(`UPDATE drop_credit_accounts SET balance=1000000, blocked=0 WHERE owner={:o}`).
		Bind(dbx.Params{"o": userA.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	now = now.Add(12 * time.Hour)
	if err := dropserver.MaintainCustomDomainsForTest(context.Background(), h.App, now); err != nil {
		t.Fatal(err)
	}
	if r = h.Op(tokA, "custom_domain.get", map[string]any{"app": appID}); decodeView(t, r).Domain.State != "active" {
		t.Fatalf("expected domain still active during already-prepaid day, got %s", r.Raw)
	}

	now = now.Add(12 * time.Hour) // End of Day 2 prepaid window -> Day 3 renewal fails -> paused!
	if err := dropserver.MaintainCustomDomainsForTest(context.Background(), h.App, now); err != nil {
		t.Fatal(err)
	}
	r = h.Op(tokA, "custom_domain.get", map[string]any{"app": appID})
	if r.Status != http.StatusOK {
		t.Fatalf("custom_domain.get = %d %s", r.Status, r.Raw)
	}
	view = decodeView(t, r)
	if view.Domain == nil || view.Domain.State != "paused" || view.Domain.GraceUntil != now.Unix()+30*86400 {
		t.Fatalf("expected paused domain with 30-day retention, got %+v", view.Domain)
	}
	if dropserver.FindCustomDomainCloudflareIDForTest(h.App, appID) != "" {
		t.Fatal("expected cloudflare_id cleared immediately on pause")
	}
	if len(fakeCF.Deleted) != 1 {
		t.Fatalf("expected Cloudflare delete immediately on pause, deleted=%v", fakeCF.Deleted)
	}
	// Desired document should no longer expose CustomDomain while paused.
	dw = h.Request(http.MethodGet, "/api/drop/agent/desired", nodeTok, "")
	if dw.Code != http.StatusOK {
		t.Fatalf("agent desired while paused = %d %s", dw.Code, dw.Body.String())
	}
	var pausedDesired dropapi.Desired
	if err := json.Unmarshal(dw.Body.Bytes(), &pausedDesired); err != nil {
		t.Fatal(err)
	}
	if len(pausedDesired.Apps) != 1 || pausedDesired.Apps[0].CustomDomain != "" {
		t.Fatalf("expected empty CustomDomain while paused, got %+v", pausedDesired.Apps)
	}

	// 8. Advance 5 days while paused, then top up credits -> auto-resumes on Cloudflare,
	//    prepaying 1 fresh day (and NEVER back-billing the 5 paused days!).
	now = now.Add(5 * 24 * time.Hour)
	if _, err := h.App.DB().NewQuery(`UPDATE drop_credit_accounts SET balance=200000000, blocked=0 WHERE owner={:o}`).
		Bind(dbx.Params{"o": userA.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	if err := dropserver.MaintainCustomDomainsForTest(context.Background(), h.App, now); err != nil {
		t.Fatal(err)
	}
	newCFID := dropserver.FindCustomDomainCloudflareIDForTest(h.App, appID)
	if newCFID == "" || newCFID == cfID {
		t.Fatalf("expected new cloudflare hostname after auto-resume, got %q (old %q)", newCFID, cfID)
	}
	fakeCF.SetStatus(newCFID, "active", "active")
	if err := dropserver.MaintainCustomDomainsForTest(context.Background(), h.App, now); err != nil {
		t.Fatal(err)
	}
	r = h.Op(tokA, "custom_domain.get", map[string]any{"app": appID})
	view = decodeView(t, r)
	if view.Domain == nil || view.Domain.State != "active" || view.Domain.GraceUntil != 0 || view.Domain.BilledThrough != now.Unix()+86400 {
		t.Fatalf("expected active domain with fresh 24h prepaid after auto-resume, got %+v", view.Domain)
	}
	var billedAfterResume int64
	if err := h.App.DB().NewQuery(`SELECT COALESCE(-SUM(delta),0) FROM drop_credit_ledger WHERE owner={:o} AND kind='custom_domain'`).
		Bind(dbx.Params{"o": userA.Id}).Row(&billedAfterResume); err != nil {
		t.Fatal(err)
	}
	// Total = 3 prepaid days (exact: 3 * 4 credits = 12,000,000).
	if billedAfterResume != 12_000_000 {
		t.Fatalf("expected exactly 3 prepaid days billed (no paused days), got %d, want 12000000", billedAfterResume)
	}

	// 9. Drop to 0 credits and advance 24h (end of prepaid window) -> pauses immediately;
	//    after 30 days without top-up, reservation expires.
	if _, err := h.App.DB().NewQuery(`UPDATE drop_credit_accounts SET balance=0, blocked=0 WHERE owner={:o}`).
		Bind(dbx.Params{"o": userA.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	now = now.Add(24 * time.Hour)
	if err := dropserver.MaintainCustomDomainsForTest(context.Background(), h.App, now); err != nil {
		t.Fatal(err)
	}
	if len(fakeCF.Deleted) != 2 {
		t.Fatalf("expected second Cloudflare delete on second pause, deleted=%v", fakeCF.Deleted)
	}
	now = now.Add(29 * 24 * time.Hour)
	if err := dropserver.MaintainCustomDomainsForTest(context.Background(), h.App, now); err != nil {
		t.Fatal(err)
	}
	r = h.Op(tokA, "custom_domain.get", map[string]any{"app": appID})
	if view = decodeView(t, r); view.Domain == nil || view.Domain.State != "paused" {
		t.Fatalf("expected paused reservation still kept at day 29, got %+v", view.Domain)
	}
	now = now.Add(24 * time.Hour)
	if err := dropserver.MaintainCustomDomainsForTest(context.Background(), h.App, now); err != nil {
		t.Fatal(err)
	}
	r = h.Op(tokA, "custom_domain.get", map[string]any{"app": appID})
	if view = decodeView(t, r); view.Domain != nil {
		t.Fatalf("expected paused reservation expired after 30 days, got %+v", view.Domain)
	}
}

func TestCustomDomainLeakProtections(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	dropserver.SetClockForTest(h.App, func() time.Time { return now })

	fakeCF := dnsx.NewFakeCustomHostnames(false)
	s := dropserver.ServicesOfForTest(h.App)
	s.AppDomain = "bigconfig.online"
	s.CustomHostnames = fakeCF
	dropserver.SetServices(h.App, s)

	ownerTok := h.Token(h.Owner())
	userA, tokA := h.User("leak-check@example.test", "developer")
	if r := h.Op(ownerTok, "billing.adjust", map[string]any{
		"account": userA.Id, "microcredits": int64(500_000_000),
	}, "topup-leak"); r.Status != http.StatusOK {
		t.Fatalf("billing.adjust = %d %s", r.Status, r.Raw)
	}

	// A. Failed custom hostname is deleted from Cloudflare immediately (zero provider cost).
	appFailed := newDevApp(t, h, tokA, "dev-cd-failed")
	if r := h.Op(tokA, "custom_domain.set", map[string]any{"app": appFailed, "hostname": "fail.creator.example"}); r.Status != http.StatusOK {
		t.Fatalf("set failed domain = %d %s", r.Status, r.Raw)
	}
	cfFailed := dropserver.FindCustomDomainCloudflareIDForTest(h.App, appFailed)
	fakeCF.SetStatus(cfFailed, "blocked", "validation_timed_out", "blocked by edge")
	if err := dropserver.MaintainCustomDomainsForTest(context.Background(), h.App, now); err != nil {
		t.Fatal(err)
	}
	if dropserver.FindCustomDomainCloudflareIDForTest(h.App, appFailed) != "" {
		t.Fatal("expected cloudflare_id cleared when hostname fails")
	}
	if len(fakeCF.Deleted) != 1 || fakeCF.Deleted[0] != cfFailed {
		t.Fatalf("expected failed hostname deleted from Cloudflare, deleted=%v", fakeCF.Deleted)
	}
	if v := decodeView(t, h.Op(tokA, "custom_domain.get", map[string]any{"app": appFailed})); v.Domain == nil || v.Domain.State != "failed" {
		t.Fatalf("expected failed state preserved for user UI, got %+v", v.Domain)
	}

	// B. Failed Cloudflare DELETE on custom_domain.delete is retried by maintainCustomDomains (no orphans).
	appRetry := newDevApp(t, h, tokA, "dev-cd-retry")
	if r := h.Op(tokA, "custom_domain.set", map[string]any{"app": appRetry, "hostname": "retry.creator.example"}); r.Status != http.StatusOK {
		t.Fatalf("set retry domain = %d %s", r.Status, r.Raw)
	}
	cfRetry := dropserver.FindCustomDomainCloudflareIDForTest(h.App, appRetry)
	fakeCF.Fail = errors.New("temporary cloudflare 502")
	if r := h.Op(tokA, "custom_domain.delete", map[string]any{"app": appRetry}); r.Status != http.StatusOK {
		t.Fatalf("delete during CF outage = %d %s", r.Status, r.Raw)
	}
	if _, stillExists := fakeCF.Hostnames[cfRetry]; !stillExists {
		t.Fatal("expected hostname still on CF while outage active")
	}
	// Once outage clears, maintenance pass retries and removes both CF hostname and deleting row.
	fakeCF.Fail = nil
	if err := dropserver.MaintainCustomDomainsForTest(context.Background(), h.App, now); err != nil {
		t.Fatal(err)
	}
	if _, stillExists := fakeCF.Hostnames[cfRetry]; stillExists {
		t.Fatal("expected orphan CF hostname cleaned up on maintenance retry")
	}
	var leftover int
	if err := h.App.DB().NewQuery(`SELECT COUNT(*) FROM drop_custom_domains WHERE app={:a}`).
		Bind(dbx.Params{"a": appRetry}).Row(&leftover); err != nil {
		t.Fatal(err)
	}
	if leftover != 0 {
		t.Fatalf("expected deleting row removed after CF retry, count=%d", leftover)
	}

	// C. Archiving an app immediately pauses and deletes its custom domain from Cloudflare.
	appArch := newDevApp(t, h, tokA, "dev-cd-archive")
	if r := h.Op(tokA, "custom_domain.set", map[string]any{"app": appArch, "hostname": "arch.creator.example"}); r.Status != http.StatusOK {
		t.Fatalf("set archive domain = %d %s", r.Status, r.Raw)
	}
	cfArch := dropserver.FindCustomDomainCloudflareIDForTest(h.App, appArch)
	if r := h.Op(tokA, "app.archive", map[string]any{"app": appArch}); r.Status != http.StatusOK {
		t.Fatalf("app.archive = %d %s", r.Status, r.Raw)
	}
	if _, stillExists := fakeCF.Hostnames[cfArch]; stillExists {
		t.Fatal("expected CF hostname deleted immediately on app.archive")
	}
	if dropserver.FindCustomDomainCloudflareIDForTest(h.App, appArch) != "" {
		t.Fatal("expected cloudflare_id cleared on app.archive")
	}
}

func TestCustomDomainManageURLAndNoGuestToken(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	fakeCF := dnsx.NewFakeCustomHostnames(true)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := dropserver.NewGuestIdentityIssuer(h.App, "https://drop.example.test", "k-test", rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	s := dropserver.ServicesOfForTest(h.App)
	s.AppDomain = "bigconfig.online"
	s.CustomHostnames = fakeCF
	s.GuestIdentity = issuer
	dropserver.SetServices(h.App, s)

	ownerTok := h.Token(h.Owner())
	userA, tokA := h.User("guest-manage@example.test", "developer")

	_, _, nodeTok := h.Node("node-gman", "host-gman")
	reportBody, _ := json.Marshal(dropapi.Report{
		Schema:       dropapi.ReportSchema,
		HostID:       "host-gman",
		AgentVersion: "0.36.0",
		Nibrunner: &dropapi.HostReport{
			State:       "ready",
			Versions:    map[string]any{dropapi.CustomPublicIngress: true, "cpuWeight": true},
			Capacity:    map[string]any{"vcpu": 8, "memoryMib": 16384},
			Allocatable: map[string]any{"vcpu": 8, "memoryMib": 16384},
		},
		Apps: []dropapi.AppReport{},
	})
	if w := h.Request(http.MethodPost, "/api/drop/agent/report", nodeTok, string(reportBody)); w.Code != http.StatusOK {
		t.Fatalf("agent report = %d %s", w.Code, w.Body.String())
	}
	if pr := h.Op(ownerTok, "node.set_pool", map[string]any{"node": "node-gman", "pool": "shared"}); pr.Status != http.StatusOK {
		t.Fatalf("node.set_pool = %d %s", pr.Status, pr.Raw)
	}

	appID := newDevApp(t, h, tokA, "dev-guest-man")
	relCol, _ := h.App.FindCollectionByNameOrId("releases")
	relRec := core.NewRecord(relCol)
	sha := strings.Repeat("b", 64)
	relRec.Set("app", appID)
	relRec.Set("owner", userA.Id)
	relRec.Set("sha256", sha)
	relRec.Set("s3_key", "releases/"+sha)
	relRec.Set("size_bytes", 1024)
	if err := h.App.Save(relRec); err != nil {
		t.Fatal(err)
	}
	appRec, _ := h.App.FindRecordById("apps", appID)
	appRec.Set("developer_private", false)
	appRec.Set("hostname", appRec.GetString("slug")+".bigconfig.online")
	appRec.Set("current_release", relRec.Id)
	appRec.Set("desired_state", "running")
	if err := h.App.Save(appRec); err != nil {
		t.Fatal(err)
	}
	if _, err := h.App.DB().NewQuery(`INSERT OR IGNORE INTO placements(id,app,node) VALUES('plgm00000000001',{:a},(SELECT id FROM nodes WHERE name='node-gman'))`).
		Bind(dbx.Params{"a": appID}).Execute(); err != nil {
		t.Fatal(err)
	}

	// Older node without appManageUrl capability must NOT receive appManageUrl (strict agent decoder compatibility).
	wOld := h.Request(http.MethodGet, dropapi.AgentDesiredRoute, nodeTok, "")
	if wOld.Code != http.StatusOK {
		t.Fatalf("agent desired (old node) = %d %s", wOld.Code, wOld.Body.String())
	}
	var desiredOld dropapi.Desired
	if err := json.Unmarshal(wOld.Body.Bytes(), &desiredOld); err != nil {
		t.Fatal(err)
	}
	if len(desiredOld.Apps) != 1 || desiredOld.Apps[0].AppManageURL != "" {
		t.Fatalf("expected empty AppManageURL for older node, got %+v", desiredOld.Apps)
	}

	// Once the node advertises appManageUrl capability, desired includes DROP_APP_MANAGE_URL without any capability token.
	reportWithCap, _ := json.Marshal(dropapi.Report{
		Schema:       dropapi.ReportSchema,
		HostID:       "host-gman",
		AgentVersion: "0.36.0",
		Nibrunner: &dropapi.HostReport{
			State:       "ready",
			Versions:    map[string]any{dropapi.CustomPublicIngress: true, dropapi.AppManageURLCapability: true, "cpuWeight": true},
			Capacity:    map[string]any{"vcpu": 8, "memoryMib": 16384},
			Allocatable: map[string]any{"vcpu": 8, "memoryMib": 16384},
		},
		Apps: []dropapi.AppReport{},
	})
	if wr := h.Request(http.MethodPost, "/api/drop/agent/report", nodeTok, string(reportWithCap)); wr.Code != http.StatusOK {
		t.Fatalf("agent report with cap = %d %s", wr.Code, wr.Body.String())
	}

	w := h.Request(http.MethodGet, dropapi.AgentDesiredRoute, nodeTok, "")
	if w.Code != http.StatusOK {
		t.Fatalf("agent desired = %d %s", w.Code, w.Body.String())
	}
	var desired dropapi.Desired
	if err := json.Unmarshal(w.Body.Bytes(), &desired); err != nil {
		t.Fatal(err)
	}
	if len(desired.Apps) != 1 {
		t.Fatalf("expected 1 desired app, got %d", len(desired.Apps))
	}
	wantManageURL := "https://drop.example.test/#/apps/" + appID + "?section=custom-domain"
	if desired.Apps[0].AppManageURL != wantManageURL {
		t.Fatalf("AppManageURL = %q, want %q", desired.Apps[0].AppManageURL, wantManageURL)
	}

	out, err := render.Render(render.Input{
		HostID:     "host-gman",
		DesiredSeq: desired.DesiredSeq,
		Apps:       []render.App{desired.Apps[0].App},
		Limits:     render.Limits{AllowedHostSuffix: ".bigconfig.online", SSMPrefix: "/drop", CPUWeight: true},
	})
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	doc := string(out.Document)
	if !strings.Contains(doc, `"DROP_APP_MANAGE_URL": "`+wantManageURL+`"`) {
		t.Fatalf("expected DROP_APP_MANAGE_URL in rendered desired.json")
	}
	if strings.Contains(doc, "DROP_CUSTOM_DOMAIN_API_TOKEN") || strings.Contains(doc, "DROP_CUSTOM_DOMAIN_API_URL") {
		t.Fatalf("rendered desired.json must not contain guest custom domain API credentials")
	}

	// Guest custom domain API route must not exist on the public router.
	r := httptest.NewRequest(http.MethodPost, "https://"+droptest.Domain+"/api/drop/guest/custom-domain", strings.NewReader(`{"action":"get"}`))
	r.Host = droptest.Domain
	r.RemoteAddr = "198.51.100.42:40000"
	r.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.Server.Public().ServeHTTP(rec, r)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST /api/drop/guest/custom-domain = %d, want 404", rec.Code)
	}
}

func TestCustomDomainUXMetadataProviderDetectionAndApexCheck(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	fakeCF := dnsx.NewFakeCustomHostnames(false)
	s := dropserver.ServicesOfForTest(h.App)
	s.AppDomain = "bigconfig.online"
	s.CustomDomainCNAMETarget = "cname.bigconfig.online"
	s.CustomHostnames = fakeCF
	s.LookupNS = func(_ context.Context, domain string) ([]string, error) {
		if domain == "brand.it" {
			return []string{"dns.technorail.com.", "dns2.technorail.com."}, nil
		}
		if domain == "cfbrand.com" {
			return []string{"emma.ns.cloudflare.com.", "noah.ns.cloudflare.com."}, nil
		}
		return nil, nil
	}
	s.LookupCNAME = func(_ context.Context, host string) (string, error) {
		// Simulate CNAME flattening on apex: no CNAME returned.
		return host + ".", nil
	}
	s.LookupIP = func(_ context.Context, host string) ([]string, error) {
		switch host {
		case "cfbrand.com", "cname.bigconfig.online":
			return []string{"104.21.10.1"}, nil
		default:
			return nil, nil
		}
	}
	dropserver.SetServices(h.App, s)

	ownerTok := h.Token(h.Owner())
	userA, tokA := h.User("ux-test@example.test", "developer")
	if r := h.Op(ownerTok, "billing.adjust", map[string]any{
		"account": userA.Id, "microcredits": int64(500_000_000),
	}, "topup-ux-1"); r.Status != http.StatusOK {
		t.Fatalf("billing.adjust = %d %s", r.Status, r.Raw)
	}
	appID := newDevApp(t, h, tokA, "dev-ux-links")

	// 1. Pasting a full URL cleans to hostname, computes relative_name, and detects Aruba DNS.
	r := h.Op(tokA, "custom_domain.set", map[string]any{"app": appID, "hostname": "https://Go.Brand.it/some/path?x=1"})
	if r.Status != http.StatusOK {
		t.Fatalf("custom_domain.set URL = %d %s", r.Status, r.Raw)
	}
	view := decodeView(t, r)
	if view.Domain == nil || view.Domain.Hostname != "go.brand.it" || view.Domain.ApexDomain != "brand.it" || view.Domain.IsApex {
		t.Fatalf("unexpected cleaned subdomain: %+v", view.Domain)
	}
	if view.Domain.DNSProvider == nil || view.Domain.DNSProvider.ID != "aruba" || view.Domain.DNSProvider.Name != "Aruba" {
		t.Fatalf("expected Aruba provider detection, got %+v", view.Domain.DNSProvider)
	}
	if len(view.Domain.RequiredRecords) != 2 || view.Domain.RequiredRecords[0].RelativeName != "go" || view.Domain.RequiredRecords[1].RelativeName != "_acme-challenge.go" {
		t.Fatalf("unexpected relative names: %+v", view.Domain.RequiredRecords)
	}

	// 2. Apex domain on Cloudflare: relative_name == "@", proxy_note present, flattened IP verifies!
	if dr := h.Op(tokA, "custom_domain.delete", map[string]any{"app": appID}); dr.Status != http.StatusOK {
		t.Fatalf("delete = %d %s", dr.Status, dr.Raw)
	}
	r2 := h.Op(tokA, "custom_domain.set", map[string]any{"app": appID, "hostname": "https://cfbrand.com/"})
	if r2.Status != http.StatusOK {
		t.Fatalf("apex set = %d %s", r2.Status, r2.Raw)
	}
	v2 := decodeView(t, r2)
	if v2.Domain == nil || !v2.Domain.IsApex || v2.Domain.DCVMethod != "http" || len(v2.Domain.RequiredRecords) != 1 || v2.Domain.RequiredRecords[0].RelativeName != "@" {
		t.Fatalf("unexpected apex detail: %+v", v2.Domain)
	}
	if v2.Domain.DNSProvider == nil || v2.Domain.DNSProvider.ID != "cloudflare" || v2.Domain.DNSProvider.ProxyNote == "" {
		t.Fatalf("expected Cloudflare proxy note, got %+v", v2.Domain.DNSProvider)
	}
	chk := h.Op(tokA, "custom_domain.check", map[string]any{"app": appID})
	if chk.Status != http.StatusOK {
		t.Fatalf("apex check = %d %s", chk.Status, chk.Raw)
	}
	v3 := decodeView(t, chk)
	if v3.Domain.RequiredRecords[0].Verified == nil || !*v3.Domain.RequiredRecords[0].Verified {
		t.Fatalf("expected flattened apex IP to verify, got %+v", v3.Domain.RequiredRecords[0])
	}

	// 3. Deleting a custom domain does NOT refund its prepaid day, and re-enabling
	//    after updating custom_domain_daily_microcredits charges the new daily credit tariff upfront.
	var billedBeforeDelete int64
	if err := h.App.DB().NewQuery(`SELECT COALESCE(-SUM(delta),0) FROM drop_credit_ledger WHERE owner={:o} AND kind='custom_domain'`).
		Bind(dbx.Params{"o": userA.Id}).Row(&billedBeforeDelete); err != nil {
		t.Fatal(err)
	}
	if billedBeforeDelete != 8_000_000 { // 2 domains enabled (go.brand.it + cfbrand.com) = 2 * 4 credits
		t.Fatalf("billed before delete = %d, want 8000000", billedBeforeDelete)
	}
	if dr := h.Op(tokA, "custom_domain.delete", map[string]any{"app": appID}); dr.Status != http.StatusOK {
		t.Fatalf("delete = %d %s", dr.Status, dr.Raw)
	}
	var billedAfterDelete int64
	if err := h.App.DB().NewQuery(`SELECT COALESCE(-SUM(delta),0) FROM drop_credit_ledger WHERE owner={:o} AND kind='custom_domain'`).
		Bind(dbx.Params{"o": userA.Id}).Row(&billedAfterDelete); err != nil {
		t.Fatal(err)
	}
	if billedAfterDelete != billedBeforeDelete {
		t.Fatalf("deleting custom domain must not refund prepaid day: before=%d after=%d", billedBeforeDelete, billedAfterDelete)
	}
	h.MustOp(ownerTok, "billing.configure", map[string]any{"custom_domain_daily_microcredits": 6_000_000})
	r3 := h.Op(tokA, "custom_domain.set", map[string]any{"app": appID, "hostname": "https://cfbrand.com/"})
	if r3.Status != http.StatusOK {
		t.Fatalf("re-set after tariff change = %d %s", r3.Status, r3.Raw)
	}
	v4 := decodeView(t, r3)
	if v4.DailyMicrocredits != 6_000_000 || v4.Domain.DailyMicrocredits != 6_000_000 {
		t.Fatalf("expected updated 6-credit/day tariff, got %+v", v4)
	}
	var billedAfterReset int64
	if err := h.App.DB().NewQuery(`SELECT COALESCE(-SUM(delta),0) FROM drop_credit_ledger WHERE owner={:o} AND kind='custom_domain'`).
		Bind(dbx.Params{"o": userA.Id}).Row(&billedAfterReset); err != nil {
		t.Fatal(err)
	}
	if billedAfterReset != 14_000_000 {
		t.Fatalf("billed after re-enable at 6 credits/day = %d, want 14000000", billedAfterReset)
	}
}
