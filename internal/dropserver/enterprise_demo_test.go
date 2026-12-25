package dropserver_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func enterpriseDemoOptions() droptest.Options {
	return droptest.Options{
		EnterpriseDemo: dropserver.EnterpriseDemoConfig{
			Enabled:         true,
			JITDomains:      []string{"zalando.de", "zalando.com"},
			StartingCredits: 5000,
			AppLimit:        20,
			OrgName:         "Zalando",
		},
	}
}

func decodeOpResult(t *testing.T, res map[string]any, dst any) {
	t.Helper()
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
}

func TestEnterpriseDemoModeDisabledByDefault(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	ownerTok := h.Token(h.Owner())
	_, userTok := h.User("alice@zalando.de", "user")
	_, devTok := h.User("bob@zalando.de", "developer")

	w := h.Request(http.MethodGet, "/api/bundle/auth-mode", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("auth-mode: %d %s", w.Code, w.Body)
	}
	if w.Header().Get("X-Drop-Edition") != "" || w.Header().Get("X-Drop-Enterprise-Domains") != "" {
		t.Fatalf("unexpected enterprise headers when standard: %v", w.Header())
	}

	for name, tok := range map[string]string{"owner": ownerTok, "user": userTok, "developer": devTok} {
		var me dropapi.Me
		decodeOpResult(t, h.MustOp(tok, "me", nil), &me)
		if me.EnterpriseDemo != nil {
			t.Fatalf("%s: expected nil enterprise_demo when disabled, got %+v", name, me.EnterpriseDemo)
		}
		res := h.Op(tok, "demo.set_role", map[string]any{"role": "admin"})
		if res.Status != http.StatusForbidden {
			t.Fatalf("%s: demo.set_role when disabled = %d %s, want 403", name, res.Status, res.Raw)
		}
	}
}

func TestEnterpriseDemoJITSignInAndSilentRejection(t *testing.T) {
	h := droptest.NewHosted(t, enterpriseDemoOptions())

	// Even if waitlist_enabled is flipped to 0 in DB, Demo Mode must still
	// reject external domains silently.
	if _, err := h.App.DB().Update("drop_waitlist_settings", dbx.Params{"enabled": 0}, dbx.HashExp{"id": 1}).Execute(); err != nil {
		t.Fatal(err)
	}

	w := h.Request(http.MethodGet, "/api/bundle/auth-mode", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("auth-mode: %d %s", w.Code, w.Body)
	}
	if w.Header().Get("X-Drop-Edition") != "enterprise_demo" ||
		w.Header().Get("X-Drop-Enterprise-Domains") != "zalando.de,zalando.com" ||
		w.Header().Get("X-Drop-Enterprise-Org") != "Zalando" {
		t.Fatalf("unexpected auth-mode edition headers: %v", w.Header())
	}

	// Waitlist signup is disabled; check_access does not leak admission status.
	for _, addr := range []string{"alice@zalando.de", "outsider@gmail.com"} {
		cw := h.Request(http.MethodPost, "/api/drop/waitlist/request", "", `{"email":"`+addr+`","check_access":true,"login_flow":true}`)
		if cw.Code != http.StatusOK {
			t.Fatalf("check_access %s: %d %s", addr, cw.Code, cw.Body)
		}
		var out map[string]bool
		if err := json.Unmarshal(cw.Body.Bytes(), &out); err != nil || !out["admitted"] || out["needs_consent"] {
			t.Fatalf("check_access %s: unexpected body %s", addr, cw.Body)
		}
	}
	if sw := h.Request(http.MethodPost, "/api/drop/waitlist/request", "", `{"email":"outsider@gmail.com","terms_version":"2026-11-26-waitlist"}`); sw.Code != http.StatusForbidden {
		t.Fatalf("waitlist signup in demo mode = %d %s, want 403", sw.Code, sw.Body)
	}

	// External domain is rejected silently by AllowSignIn and request-otp.
	if allowed, err := dropserver.AllowSignIn(h.App, "outsider@gmail.com"); err != nil || allowed {
		t.Fatalf("AllowSignIn(outsider@gmail.com) = %v, %v; want false, nil", allowed, err)
	}
	h.RequestOTP("outsider@gmail.com")
	h.NoMail()
	if _, err := h.App.FindAuthRecordByEmail("users", "outsider@gmail.com"); err == nil {
		t.Fatal("external account was created")
	}

	// Corporate JIT domain signs in seamlessly with a 6-digit code (no invite,
	// no beta terms header required) and starts as developer with 5000 credits
	// and app limit 20.
	if allowed, err := dropserver.AllowSignIn(h.App, "Alice@Zalando.DE"); err != nil || !allowed {
		t.Fatalf("AllowSignIn(Alice@Zalando.DE) = %v, %v; want true, nil", allowed, err)
	}
	aliceToken := h.SignIn("alice@zalando.de").Token
	var aliceMe dropapi.Me
	decodeOpResult(t, h.MustOp(aliceToken, "me", nil), &aliceMe)
	if aliceMe.Role != dropapi.RoleDeveloper || aliceMe.Admin || aliceMe.Owner {
		t.Fatalf("JIT me role = %+v, want developer non-admin non-owner", aliceMe)
	}
	if aliceMe.EnterpriseDemo == nil || !aliceMe.EnterpriseDemo.Enabled || !aliceMe.EnterpriseDemo.CanSwitchRole || aliceMe.EnterpriseDemo.DemoAdmin {
		t.Fatalf("JIT enterprise_demo = %+v", aliceMe.EnterpriseDemo)
	}
	if aliceMe.Edition != dropapi.EditionEnterpriseDemo || aliceMe.OrgName != "Zalando" || aliceMe.BillingMode != dropapi.BillingModeMetered {
		t.Fatalf("JIT edition/org/billing = %+v", aliceMe)
	}
	if aliceMe.Credits == nil || aliceMe.Credits.Balance != 0 || aliceMe.Credits.OverdraftLimit != 0 || aliceMe.Credits.Blocked || aliceMe.Credits.UnfundedAppLimit != 20 || aliceMe.Credits.FundedAppLimit != 20 {
		t.Fatalf("JIT credits = %+v, want metered zero-balance unblocked and limit 20", aliceMe.Credits)
	}

	// Owner stays untouchable and cannot use demo.set_role.
	ownerToken := h.Token(h.Owner())
	var ownerMe dropapi.Me
	decodeOpResult(t, h.MustOp(ownerToken, "me", nil), &ownerMe)
	if !ownerMe.Owner || !ownerMe.Admin || ownerMe.EnterpriseDemo == nil || ownerMe.EnterpriseDemo.CanSwitchRole || ownerMe.EnterpriseDemo.DemoAdmin {
		t.Fatalf("owner me = %+v", ownerMe)
	}
	if res := h.Op(ownerToken, "demo.set_role", map[string]any{"role": "developer"}); res.Status != http.StatusForbidden {
		t.Fatalf("owner demo.set_role = %d %s, want 403", res.Status, res.Raw)
	}
}

func TestEnterpriseDemoRoleSwitchingPreservesAppsWalletAndSession(t *testing.T) {
	h := droptest.NewHosted(t, enterpriseDemoOptions())
	ownerTok := h.Token(h.Owner())

	// Register one active node in shared pool as owner.
	var createdNode dropapi.NodeSecret
	decodeOpResult(t, h.MustOp(ownerTok, "node.create", map[string]any{"name": "demo-node", "host_id": "demo-host-1"}), &createdNode)
	h.MustOp(ownerTok, "node.set_pool", map[string]any{"node": createdNode.Node.ID, "pool": "shared"})

	// Two corporate colleagues sign in via JIT.
	aliceTok := h.SignIn("alice@zalando.de").Token
	bobTok := h.SignIn("bob@zalando.com").Token
	aliceRec, err := h.App.FindAuthRecordByEmail("users", "alice@zalando.de")
	if err != nil {
		t.Fatal(err)
	}
	bobRec, err := h.App.FindAuthRecordByEmail("users", "bob@zalando.com")
	if err != nil {
		t.Fatal(err)
	}

	// Seed one existing app for Alice and one for Bob.
	aliceAppID := newApp(t, h, aliceTok, "alice-demo-app")
	bobAppID := newApp(t, h, bobTok, "bob-demo-app")

	// Alice switches developer -> admin WITHOUT losing her session token.
	var sw dropapi.DemoSetRoleResult
	decodeOpResult(t, h.MustOp(aliceTok, "demo.set_role", map[string]any{"role": "admin"}), &sw)
	if sw.Role != dropapi.RoleAdmin || sw.PreviousRole != dropapi.RoleDeveloper || !sw.Me.Admin || sw.Me.Owner || sw.Me.EnterpriseDemo == nil || !sw.Me.EnterpriseDemo.DemoAdmin {
		t.Fatalf("switch to admin result = %+v", sw)
	}

	// Same token works immediately as admin.
	var meAdmin dropapi.Me
	decodeOpResult(t, h.MustOp(aliceTok, "me", nil), &meAdmin)
	if meAdmin.Role != dropapi.RoleAdmin || !meAdmin.Admin || meAdmin.Credits != nil {
		t.Fatalf("me while admin = %+v", meAdmin)
	}

	// Admin invariant holds: while in admin view, Alice cannot create new apps.
	if res := h.Op(aliceTok, "developer.build_upload", map[string]any{}); res.Status != http.StatusForbidden {
		t.Fatalf("developer.build_upload while admin = %d %s, want 403", res.Status, res.Raw)
	}
	if res := h.Op(aliceTok, "catalog.install", map[string]any{"product": "crew", "name": "Nope"}); res.Status != http.StatusForbidden {
		t.Fatalf("catalog.install while admin = %d %s, want 403", res.Status, res.Raw)
	}

	// Alice in admin view sees BOTH her own app and Bob's app in app.directory,
	// can suspend/resume Bob's app, place her own existing app, and inspect/adjust
	// both Bob's and her own demo credit accounts.
	var dir dropapi.AppDirectoryResult
	decodeOpResult(t, h.MustOp(aliceTok, "app.directory", map[string]any{}), &dir)
	if dir.Total != 2 {
		t.Fatalf("app.directory total = %d, want 2", dir.Total)
	}
	h.MustOp(aliceTok, "app.suspend", map[string]any{"app": bobAppID, "suspended": true, "reason": "demo governance"})
	h.MustOp(aliceTok, "app.suspend", map[string]any{"app": bobAppID, "suspended": false})
	h.MustOp(aliceTok, "placement.set", map[string]any{"app": aliceAppID, "node": createdNode.Node.ID})

	var acctPage struct {
		Accounts []struct {
			ID      string `json:"id"`
			Email   string `json:"email"`
			Balance int64  `json:"balance"`
		} `json:"accounts"`
		Total int `json:"total"`
	}
	decodeOpResult(t, h.MustOp(aliceTok, "billing.accounts", map[string]any{}), &acctPage)
	if acctPage.Total != 2 {
		t.Fatalf("billing.accounts total while Alice is demo_admin = %d, want 2 (%+v)", acctPage.Total, acctPage.Accounts)
	}
	// Inspecting Alice's own metered usage by account ID succeeds even while she's in admin view.
	var aliceLedger struct {
		Account     string `json:"account"`
		BillingMode string `json:"billing_mode"`
		State       struct {
			Balance    int64 `json:"balance"`
			Usage30d   int64 `json:"usage_30d"`
			UsageTotal int64 `json:"usage_total"`
			Blocked    bool  `json:"blocked"`
		} `json:"state"`
	}
	decodeOpResult(t, h.MustOp(aliceTok, "billing.get", map[string]any{"account": aliceRec.Id}), &aliceLedger)
	if aliceLedger.BillingMode != "metered" || aliceLedger.State.Blocked || aliceLedger.State.UsageTotal != 0 {
		t.Fatalf("alice metered usage while admin = %+v", aliceLedger)
	}
	// Balance adjustments are disabled in metered Enterprise mode.
	if res := h.Op(aliceTok, "billing.adjust", map[string]any{"account": bobRec.Id, "microcredits": 250 * 1_000_000}, "demo-adj-1"); res.Status != http.StatusConflict {
		t.Fatalf("demo_admin billing.adjust in metered mode = %d %s, want 409", res.Status, res.Raw)
	}

	// Switch admin -> user: same session token, apps and metered state immediately back.
	decodeOpResult(t, h.MustOp(aliceTok, "demo.set_role", map[string]any{"role": "user"}), &sw)
	if sw.Role != dropapi.RoleUser || sw.Me.Admin || sw.Me.BillingMode != dropapi.BillingModeMetered || sw.Me.Credits == nil || sw.Me.Credits.Blocked {
		t.Fatalf("switch to user = %+v", sw)
	}
	var appsList dropapi.AppList
	decodeOpResult(t, h.MustOp(aliceTok, "app.list", map[string]any{}), &appsList)
	if len(appsList.Apps) != 1 || appsList.Apps[0].ID != aliceAppID {
		t.Fatalf("alice apps after returning to user = %+v", appsList.Apps)
	}
	if res := h.Op(aliceTok, "app.directory", map[string]any{}); res.Status != http.StatusForbidden {
		t.Fatalf("app.directory after switching back to user = %d, want 403", res.Status)
	}
	// Billing buy/checkout/portal disabled in metered mode.
	for _, opName := range []string{"billing.buy", "billing.checkout", "billing.portal"} {
		if res := h.Op(aliceTok, opName, map[string]any{}); res.Status != http.StatusConflict {
			t.Fatalf("%s in metered mode = %d %s, want 409", opName, res.Status, res.Raw)
		}
	}

	// Switch user -> developer: same session token, full developer capabilities restored.
	decodeOpResult(t, h.MustOp(aliceTok, "demo.set_role", map[string]any{"role": "developer"}), &sw)
	if sw.Role != dropapi.RoleDeveloper || sw.Me.Credits == nil || sw.Me.Credits.AppLimit != 20 {
		t.Fatalf("switch back to developer = %+v", sw)
	}
	if res := h.Op(aliceTok, "developer.build_upload", map[string]any{}); res.Status != http.StatusOK {
		t.Fatalf("developer.build_upload after returning to developer = %d %s", res.Status, res.Raw)
	}

	// Bob's session remained untouched throughout.
	var bobMe dropapi.Me
	decodeOpResult(t, h.MustOp(bobTok, "me", nil), &bobMe)
	if bobMe.Credits == nil || bobMe.BillingMode != dropapi.BillingModeMetered || bobMe.Credits.Blocked {
		t.Fatalf("bob me = %+v, want unblocked metered", bobMe)
	}

	// Explicitly invited corporate admin switching to developer gets metered app limits automatically.
	h.MustOp(ownerTok, "invite.create", map[string]any{"email": "admin-invite@zalando.de", "role": "admin"})
	invAdminTok := h.SignIn("admin-invite@zalando.de").Token
	decodeOpResult(t, h.MustOp(invAdminTok, "demo.set_role", map[string]any{"role": "developer"}), &sw)
	if sw.Me.Credits == nil || sw.Me.Credits.AppLimit != 20 || sw.Me.Credits.Blocked {
		t.Fatalf("invited corporate admin switched to developer credits = %+v, want limit 20 unblocked", sw.Me.Credits)
	}
}

func TestEnterpriseDemoAdminGuardrailsAndOwnerProtection(t *testing.T) {
	h := droptest.NewHosted(t, enterpriseDemoOptions())
	ownerTok := h.Token(h.Owner())
	var node dropapi.NodeSecret
	decodeOpResult(t, h.MustOp(ownerTok, "node.create", map[string]any{"name": "prod-node", "host_id": "prod-host-1"}), &node)

	aliceTok := h.SignIn("alice@zalando.de").Token
	bobTok := h.SignIn("bob@zalando.de").Token
	h.MustOp(aliceTok, "demo.set_role", map[string]any{"role": "admin"})
	h.MustOp(bobTok, "demo.set_role", map[string]any{"role": "admin"})
	bobRec, _ := h.App.FindAuthRecordByEmail("users", "bob@zalando.de")

	// Every infrastructure/credential/global-config op is blocked for demo_admin.
	blockedCalls := []struct {
		op    string
		input map[string]any
	}{
		{"node.create", map[string]any{"name": "rogue", "host_id": "rogue-1"}},
		{"node.delete", map[string]any{"node": node.Node.ID, "confirm_name": "prod-node"}},
		{"node.evacuate", map[string]any{"node": node.Node.ID, "dry_run": true}},
		{"node.rotate_secret", map[string]any{"node": node.Node.ID}},
		{"node.set_state", map[string]any{"node": node.Node.ID, "state": "disabled"}},
		{"node.set_pool", map[string]any{"node": node.Node.ID, "pool": ""}},
		{"platform_credential.list", map[string]any{}},
		{"platform_credential.set", map[string]any{"name": "dns", "dns": map[string]any{"zone_id": "0123456789abcdef0123456789abcdef", "token": "tok"}}},
		{"platform_credential.delete", map[string]any{"name": "dns"}},
		{"waitlist.configure", map[string]any{"enabled": false}},
		{"wake.token", map[string]any{}},
		{"wake_webhook.set", map[string]any{"enabled": true, "url": "https://evil.example.test/hook"}},
		{"wake_webhook.test", map[string]any{}},
		{"billing.reconcile_polar", map[string]any{}},
		{"billing.configure", map[string]any{"overdraft_limit": 0}},
		{"usage.collect", map[string]any{}},
	}
	for _, tc := range blockedCalls {
		res := h.Op(aliceTok, tc.op, tc.input)
		if res.Status != http.StatusForbidden {
			t.Errorf("demo_admin %s = %d %s, want 403", tc.op, res.Status, res.Raw)
		}
	}

	// Read-only node.list stays allowed for demo_admin.
	if res := h.Op(aliceTok, "node.list", map[string]any{}); res.Status != http.StatusOK {
		t.Fatalf("demo_admin node.list = %d %s, want 200", res.Status, res.Raw)
	}

	// Owner is untouchable; demo_admin also cannot suspend another admin.
	if res := h.Op(aliceTok, "user.set", map[string]any{"user": h.Owner().Id, "suspended": true}); res.Status != http.StatusForbidden {
		t.Fatalf("demo_admin suspend owner = %d %s, want 403", res.Status, res.Raw)
	}
	if res := h.Op(aliceTok, "user.set", map[string]any{"user": h.Owner().Id, "role": "user"}); res.Status != http.StatusForbidden {
		t.Fatalf("demo_admin demote owner = %d %s, want 403", res.Status, res.Raw)
	}
	if res := h.Op(aliceTok, "user.set", map[string]any{"user": bobRec.Id, "suspended": true}); res.Status != http.StatusForbidden {
		t.Fatalf("demo_admin suspend other admin = %d %s, want 403", res.Status, res.Raw)
	}

	// demo_admin cannot invite external domains, but can invite corporate domain addresses.
	if res := h.Op(aliceTok, "invite.create", map[string]any{"email": "outsider@gmail.com", "role": "developer"}); res.Status != http.StatusForbidden {
		t.Fatalf("demo_admin invite external = %d %s, want 403", res.Status, res.Raw)
	}
	if res := h.Op(aliceTok, "invite.create", map[string]any{"email": "carol@zalando.com", "role": "developer"}); res.Status != http.StatusOK {
		t.Fatalf("demo_admin invite corporate = %d %s, want 200", res.Status, res.Raw)
	}

	// Real DROP_OWNER_EMAIL retains full infrastructure permissions.
	for _, tc := range []struct {
		op    string
		input map[string]any
	}{
		{"node.set_pool", map[string]any{"node": node.Node.ID, "pool": "shared"}},
		{"platform_credential.list", map[string]any{}},
		{"waitlist.configure", map[string]any{"enabled": true}},
		{"billing.configure", map[string]any{"overdraft_limit": 50}},
		{"invite.create", map[string]any{"email": "vip-guest@partner.example", "role": "developer"}},
	} {
		if res := h.Op(ownerTok, tc.op, tc.input); res.Status != http.StatusOK {
			t.Errorf("owner %s = %d %s, want 200", tc.op, res.Status, res.Raw)
		}
	}
}

func TestMeteredBillingModeStandalone(t *testing.T) {
	// Production post-contract Drop Enterprise: edition=enterprise, metered by default,
	// optional corporate JIT domains starting as user, no demo badge or role switcher.
	h := droptest.NewHosted(t, droptest.Options{
		Edition: dropapi.EditionEnterprise,
		EnterpriseDemo: dropserver.EnterpriseDemoConfig{
			OrgName:    "Zalando",
			JITDomains: []string{"enterprise.example"},
			AppLimit:   20,
		},
	})
	ownerTok := h.Token(h.Owner())
	w := h.Request(http.MethodGet, "/api/bundle/auth-mode", "", "")
	if w.Header().Get("X-Drop-Edition") != "enterprise" ||
		w.Header().Get("X-Drop-Enterprise-Org") != "Zalando" ||
		w.Header().Get("X-Drop-Enterprise-Domains") != "enterprise.example" {
		t.Fatalf("enterprise auth-mode headers = %v", w.Header())
	}
	// JIT corporate employee starts as user (not developer), has no role switcher.
	jitTok := h.SignIn("carol@enterprise.example").Token
	var carolMe dropapi.Me
	decodeOpResult(t, h.MustOp(jitTok, "me", nil), &carolMe)
	if carolMe.Edition != dropapi.EditionEnterprise || carolMe.OrgName != "Zalando" || carolMe.Role != dropapi.RoleUser || carolMe.EnterpriseDemo != nil {
		t.Fatalf("enterprise JIT me = %+v", carolMe)
	}
	if res := h.Op(jitTok, "demo.set_role", map[string]any{"role": "admin"}); res.Status != http.StatusForbidden {
		t.Fatalf("demo.set_role in production enterprise = %d %s, want 403", res.Status, res.Raw)
	}
	aliceRec, aliceTok := h.User("alice@enterprise.example", "developer")

	var aliceMe dropapi.Me
	decodeOpResult(t, h.MustOp(aliceTok, "me", nil), &aliceMe)
	if aliceMe.Edition != dropapi.EditionEnterprise || aliceMe.BillingMode != dropapi.BillingModeMetered || aliceMe.EnterpriseDemo != nil {
		t.Fatalf("enterprise standalone me = %+v", aliceMe)
	}
	if aliceMe.Credits == nil || aliceMe.Credits.Blocked || aliceMe.Credits.OverdraftLimit != 0 {
		t.Fatalf("metered standalone credits = %+v", aliceMe.Credits)
	}

	// Simulate heavy consumption well beyond prepaid overdraft floor (-200 credits)
	// plus an old synthetic adjustment row.
	appID := newApp(t, h, aliceTok, "enterprise-app")
	now := int64(1_800_000_000)
	if _, err := h.App.DB().NewQuery(`INSERT INTO drop_credit_ledger(owner, app, kind, source, delta, created) VALUES
		({:o}, {:a}, 'compute', 'metered:compute:1', -120000000, {:t}),
		({:o}, {:a}, 's3', 'metered:s3:1', -80000000, {:t}),
		({:o}, '', 'adjustment', 'legacy:adj', 50000000, {:t})`).
		Bind(dbx.Params{"o": aliceRec.Id, "a": appID, "t": now}).Execute(); err != nil {
		t.Fatal(err)
	}

	// Account must stay unblocked (no pause, no overdraft hold) even after consuming 200 credits.
	var ledger struct {
		BillingMode string `json:"billing_mode"`
		State       struct {
			Blocked    bool  `json:"blocked"`
			Usage30d   int64 `json:"usage_30d"`
			UsageTotal int64 `json:"usage_total"`
		} `json:"state"`
		Entries []struct {
			Kind  string `json:"kind"`
			Delta int64  `json:"delta"`
		} `json:"entries"`
	}
	decodeOpResult(t, h.MustOp(aliceTok, "billing.get", map[string]any{}), &ledger)
	if ledger.BillingMode != "metered" || ledger.State.Blocked {
		t.Fatalf("metered billing.get state = %+v", ledger)
	}
	if ledger.State.UsageTotal != 200_000_000 {
		t.Fatalf("metered usage_total = %d, want 200_000_000", ledger.State.UsageTotal)
	}
	for _, e := range ledger.Entries {
		if e.Kind == "adjustment" {
			t.Fatalf("metered ledger should hide non-consumption entry: %+v", e)
		}
	}

	// Creating another app succeeds despite negative raw balance (no "Add credits" gate).
	_ = newApp(t, h, aliceTok, "enterprise-app-2")

	// Prepaid-only operations fail closed with 409 metered_billing.
	for _, opName := range []string{"billing.buy", "billing.checkout", "billing.portal"} {
		if res := h.Op(aliceTok, opName, map[string]any{}); res.Status != http.StatusConflict {
			t.Fatalf("%s in metered mode = %d %s, want 409", opName, res.Status, res.Raw)
		}
	}
	if res := h.Op(ownerTok, "billing.adjust", map[string]any{"account": aliceRec.Id, "microcredits": 1000000}, "m-adj-1"); res.Status != http.StatusConflict {
		t.Fatalf("billing.adjust in metered mode = %d %s, want 409", res.Status, res.Raw)
	}
	if res := h.Op(ownerTok, "billing.reconcile_polar", map[string]any{}); res.Status != http.StatusConflict {
		t.Fatalf("billing.reconcile_polar in metered mode = %d %s, want 409", res.Status, res.Raw)
	}

	// Admin fleet usage view reports total usage and sorts by usage_30d_desc.
	var fleetPage struct {
		BillingMode string `json:"billing_mode"`
		Summary     struct {
			TotalAccounts int   `json:"total_accounts"`
			TotalApps     int   `json:"total_apps"`
			UsageTotal    int64 `json:"usage_total"`
		} `json:"summary"`
		Accounts []struct {
			ID         string `json:"id"`
			UsageTotal int64  `json:"usage_total"`
		} `json:"accounts"`
	}
	decodeOpResult(t, h.MustOp(ownerTok, "billing.accounts", map[string]any{"sort": "usage_30d_desc"}), &fleetPage)
	if fleetPage.BillingMode != "metered" || fleetPage.Summary.UsageTotal != 200_000_000 || fleetPage.Summary.TotalApps != 2 {
		t.Fatalf("metered billing.accounts summary = %+v", fleetPage)
	}
	if len(fleetPage.Accounts) != 2 || fleetPage.Accounts[0].ID != aliceRec.Id || fleetPage.Accounts[0].UsageTotal != 200_000_000 {
		t.Fatalf("metered billing.accounts rows = %+v", fleetPage.Accounts)
	}
}
