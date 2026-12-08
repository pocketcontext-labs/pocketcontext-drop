package dropserver_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/leakscan"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/polarx"
)

func testPolarConfig() *polarx.Config {
	cfg := &polarx.Config{
		Environment:    polarx.EnvironmentSandbox,
		APIBaseURL:     polarx.SandboxAPIBaseURL,
		AccessToken:    "polar_oat_test_sentinel_token_xyz987",
		WebhookSecret:  "whsec_" + base64.StdEncoding.EncodeToString([]byte("polar-webhook-secret-sentinel-abc123")),
		ProductID5EUR:  "prod_sandbox_5eur",
		ProductID15EUR: "prod_sandbox_15eur",
		ProductID50EUR: "prod_sandbox_50eur",
	}
	if err := cfg.Validate(); err != nil {
		panic(err)
	}
	return cfg
}

func sendPolarWebhook(t *testing.T, h *droptest.Hosted, secret, webhookID string, ts time.Time, payload any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "https://"+droptest.Domain+dropapi.PolarWebhookRoute, bytes.NewReader(raw))
	req.TLS = nil
	req.Host = droptest.Domain
	req.RemoteAddr = "127.0.0.1:41234"
	req.Header.Set("Content-Type", "application/json")
	if secret != "" {
		for k, vals := range polarx.SignWebhook(webhookID, ts, raw, secret) {
			for _, v := range vals {
				req.Header.Add(k, v)
			}
		}
	}
	w := httptest.NewRecorder()
	h.Server.Public().ServeHTTP(w, req)
	return w
}

func TestPolarCheckoutAuthAndValidation(t *testing.T) {
	// Without Polar configured, checkout returns 503 and simulated billing.buy still works in test/fake-aws mode.
	unconfigured := droptest.NewHosted(t, droptest.Options{})
	_, uncfgTok := unconfigured.User("uncfg@example.test", "user")
	wantError(t, unconfigured.Op(uncfgTok, "billing.checkout", map[string]any{"pack": "5eur"}), http.StatusServiceUnavailable, "billing_unavailable")
	// Legacy REST route /api/billing/checkout is closed (404).
	if w := unconfigured.Request("POST", "/api/billing/checkout", uncfgTok, `{"pack":"5eur"}`); w.Code != http.StatusNotFound {
		t.Fatalf("legacy /api/billing/checkout status=%d, want 404", w.Code)
	}
	w := unconfigured.Request("POST", dropapi.PolarWebhookRoute, "", `{}`)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured webhook status=%d body=%s", w.Code, w.Body.String())
	}

	cfg := testPolarConfig()
	h := droptest.NewHosted(t, droptest.Options{Polar: cfg})
	alice, aliceTok := h.User("alice@example.test", "user")
	_, bobTok := h.User("bob@example.test", "developer")
	adminTok := h.Token(h.Owner())
	_, _, nodeTok := h.Node("polar-node", hostA)

	// Anonymous -> 401; node -> 403; admin -> 403.
	if res := h.Op("", "billing.checkout", map[string]any{"pack": "5eur"}); res.Status != http.StatusUnauthorized {
		t.Fatalf("anonymous checkout=%d, want 401", res.Status)
	}
	if res := h.Op(nodeTok, "billing.checkout", map[string]any{"pack": "5eur"}); res.Status != http.StatusForbidden {
		t.Fatalf("node checkout=%d, want 403", res.Status)
	}
	wantError(t, h.Op(adminTok, "billing.checkout", map[string]any{"pack": "5eur"}), http.StatusForbidden, "forbidden")

	// Simulated billing.buy is refused when Polar billing is configured.
	wantError(t, h.Op(aliceTok, "billing.buy", nil, "sim-blocked"), http.StatusConflict, "polar_billing_enabled")

	// billing.get exposes configured Polar billing packs (without product IDs or secrets).
	view := h.MustOp(aliceTok, "billing.get", nil)
	billing, ok := view["billing"].(map[string]any)
	if !ok || billing["provider"] != "polar" || billing["environment"] != "sandbox" {
		t.Fatalf("billing.get billing metadata: %+v", view["billing"])
	}
	packs := billing["packs"].([]any)
	if len(packs) != 3 {
		t.Fatalf("expected 3 Polar packs in billing.get, got %+v", packs)
	}
	if _, leaked := packs[0].(map[string]any)["product_id"]; leaked {
		t.Fatalf("billing.get should not expose Polar product_id: %+v", packs[0])
	}

	// Private billing tables stay off the records API.
	for _, col := range []string{"credit_transactions", "drop_polar_checkouts", "drop_credit_lots", "drop_credit_lot_cursor", "drop_billing_withdrawals"} {
		if w := h.Request("GET", "/api/collections/"+col+"/records", aliceTok, ""); w.Code != http.StatusNotFound {
			t.Fatalf("records API %s status=%d, want 404", col, w.Code)
		}
	}

	// Default pack (empty JSON) -> 5eur (500 cents).
	res := h.MustOp(aliceTok, "billing.checkout", map[string]any{})
	if res["pack"] != "5eur" || num(res["amount_cents"]) != 500 || res["currency"] != "eur" || res["checkout_url"] == "" {
		t.Fatalf("unexpected checkout response: %+v", res)
	}
	if len(h.PolarClient.Requests) != 1 {
		t.Fatalf("polar requests=%d, want 1", len(h.PolarClient.Requests))
	}
	req := h.PolarClient.Requests[0]
	if req.ProductID != cfg.ProductID5EUR || req.ExternalCustomerID != alice.Id || req.Metadata["user_id"] != alice.Id {
		t.Fatalf("polar checkout request mismatch: %+v", req)
	}

	// Explicit 15eur and 50eur packs succeed for developers too.
	for _, tc := range []struct {
		pack  string
		cents int
	}{{"15eur", 1500}, {"50eur", 5000}} {
		out := h.MustOp(bobTok, "billing.checkout", map[string]any{"pack": tc.pack})
		if num(out["amount_cents"]) != tc.cents {
			t.Fatalf("pack %s amount_cents=%v, want %d", tc.pack, out["amount_cents"], tc.cents)
		}
	}

	// Invalid pack and cross-origin success_url are rejected.
	wantError(t, h.Op(aliceTok, "billing.checkout", map[string]any{"pack": "99eur"}), http.StatusBadRequest, "invalid_input")
	wantError(t, h.Op(aliceTok, "billing.checkout", map[string]any{"pack": "5eur", "success_url": "https://evil.example/steal"}), http.StatusBadRequest, "invalid_input")
	wantError(t, h.Op(aliceTok, "billing.checkout", map[string]any{"pack": "5eur", "success_url": "https://user@" + droptest.Domain + "/#/credits"}), http.StatusBadRequest, "invalid_input")
	h.MustOp(aliceTok, "billing.checkout", map[string]any{"pack": "5eur", "success_url": "https://" + droptest.Domain + "/#/credits"})

	// Balance cap enforcement.
	h.MustOp(adminTok, "billing.configure", map[string]any{
		"pack": 500, "cap": 1000, "starting": 0, "overdraft_limit": 500,
		"euro_micros_per_credit": 10000, "markup_ppm": 1250000, "eur_per_usd_ppm": 1000000,
	})
	wantError(t, h.Op(aliceTok, "billing.checkout", map[string]any{"pack": "15eur"}), http.StatusConflict, "credit_cap")

	// Suspending revokes existing tokens (401); even a freshly minted token for a suspended user is refused (403).
	h.MustOp(adminTok, "user.set", map[string]any{"user": alice.Id, "suspended": true})
	if res := h.Op(aliceTok, "billing.checkout", map[string]any{"pack": "5eur"}); res.Status != http.StatusUnauthorized {
		t.Fatalf("revoked token after suspension=%d, want 401", res.Status)
	}
	reloadedAlice, err := h.App.FindRecordById("users", alice.Id)
	if err != nil {
		t.Fatal(err)
	}
	if res := h.Op(h.Token(reloadedAlice), "billing.checkout", map[string]any{"pack": "5eur"}); res.Status != http.StatusForbidden {
		t.Fatalf("suspended checkout=%d, want 403", res.Status)
	}
}

func TestPolarWebhookOrderPaidIdempotentAndResumesHeldApps(t *testing.T) {
	cfg := testPolarConfig()
	h := droptest.NewHosted(t, droptest.Options{Polar: cfg})
	now := time.Unix(1765000000, 0).UTC()
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	user, userTok := h.User("payer@example.test", "developer")
	adminTok := h.Token(h.Owner())
	node, _, _ := h.Node("polar-resume-node", hostA)

	// Set a small overdraft limit and push the account into blocked state with a held app.
	h.MustOp(adminTok, "billing.configure", map[string]any{
		"pack": 500, "cap": 10000, "starting": 0, "overdraft_limit": 100,
		"euro_micros_per_credit": 10000, "markup_ppm": 1250000, "eur_per_usd_ppm": 1000000,
	})
	appID := deployedApp(t, h, userTok, "held-by-od", 1)
	h.MustOp(adminTok, "placement.set", map[string]any{"app": appID, "node": node})
	if res := h.Op(adminTok, "billing.adjust", map[string]any{"account": user.Id, "microcredits": -100_000_000}, "hit-floor"); res.Status != 200 {
		t.Fatalf("billing.adjust hit-floor: %+v", res)
	}

	if appRecord(t, h, appID).GetString("desired_state") != "stopped" {
		t.Fatalf("expected app to be stopped on overdraft hold")
	}

	paidPayload := map[string]any{
		"type": "order.paid",
		"data": map[string]any{
			"id":                   "ord_paid_001",
			"checkout_id":          "chk_test_1",
			"status":               "paid",
			"paid":                 true,
			"currency":             "eur",
			"subtotal_amount":      500,
			"net_amount":           500,
			"tax_amount":           95,
			"total_amount":         595,
			"product_id":           cfg.ProductID5EUR,
			"external_customer_id": user.Id,
			"customer":             map[string]any{"id": "cust_1", "external_id": user.Id, "email": user.Email()},
			"metadata":             map[string]any{"user_id": user.Id, "pack": "5eur"},
		},
	}

	// Missing signature -> 401.
	if w := sendPolarWebhook(t, h, "", "msg_nosig", now, paidPayload); w.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned webhook=%d, want 401", w.Code)
	}
	// Wrong secret -> 401.
	if w := sendPolarWebhook(t, h, "whsec_d3JvbmdzZWNyZXQ=", "msg_bad", now, paidPayload); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret webhook=%d, want 401", w.Code)
	}
	// Expired timestamp -> 401.
	if w := sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_old", now.Add(-10*time.Minute), paidPayload); w.Code != http.StatusUnauthorized {
		t.Fatalf("expired webhook=%d, want 401", w.Code)
	}

	// Valid order.paid credits 500 cents (+500_000_000 microcredits), taking balance from -100 to +400 credits and resuming the held app.
	w := sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_paid_1", now, paidPayload)
	if w.Code != http.StatusOK {
		t.Fatalf("order.paid=%d body=%s", w.Code, w.Body.String())
	}
	view := h.MustOp(userTok, "billing.get", nil)
	state := view["state"].(map[string]any)
	if num(state["balance"]) != 400_000_000 || state["blocked"] == true {
		t.Fatalf("wallet after order.paid: %+v", state)
	}
	if appRecord(t, h, appID).GetString("desired_state") == "stopped" {
		t.Fatalf("expected held app to resume after Polar payment unblocked wallet")
	}

	// Retry with a different webhook-id must be strictly idempotent (no double credit).
	w2 := sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_paid_1_retry", now, paidPayload)
	if w2.Code != http.StatusOK {
		t.Fatalf("order.paid retry=%d body=%s", w2.Code, w2.Body.String())
	}
	var retryResp map[string]any
	_ = json.Unmarshal(w2.Body.Bytes(), &retryResp)
	if retryResp["duplicate"] != true {
		t.Fatalf("expected duplicate=true on retry, got %+v", retryResp)
	}
	if num(h.MustOp(userTok, "billing.get", nil)["state"].(map[string]any)["balance"]) != 400_000_000 {
		t.Fatalf("retry double-credited wallet")
	}

	// Verify append-only triggers on credit_transactions.
	if _, err := h.App.DB().NewQuery("UPDATE credit_transactions SET amount_cents=999").Execute(); err == nil {
		t.Fatal("UPDATE on credit_transactions succeeded; expected append-only trigger abort")
	}
	if _, err := h.App.DB().NewQuery("DELETE FROM credit_transactions").Execute(); err == nil {
		t.Fatal("DELETE on credit_transactions succeeded; expected append-only trigger abort")
	}

	// Unhandled event types return 200 ignored.
	wIgnored := sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_ign", now, map[string]any{"type": "checkout.created", "data": map[string]any{"id": "chk_1"}})
	if wIgnored.Code != http.StatusOK {
		t.Fatalf("ignored event=%d body=%s", wIgnored.Code, wIgnored.Body.String())
	}
}

func TestPolarWebhookOrderRefundedDeductsFlagsDisputedAndEnforcesOverdraft(t *testing.T) {
	cfg := testPolarConfig()
	h := droptest.NewHosted(t, droptest.Options{Polar: cfg})
	now := time.Unix(1765001000, 0).UTC()
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	user, userTok := h.User("refunder@example.test", "developer")
	adminTok := h.Token(h.Owner())
	node, _, _ := h.Node("polar-refund-node", hostA)

	h.MustOp(adminTok, "billing.configure", map[string]any{
		"pack": 500, "cap": 10000, "starting": 0, "overdraft_limit": 100,
		"euro_micros_per_credit": 10000, "markup_ppm": 1250000, "eur_per_usd_ppm": 1000000,
	})
	appID := deployedApp(t, h, userTok, "refund-app", 1)
	h.MustOp(adminTok, "placement.set", map[string]any{"app": appID, "node": node})

	// 1. Credit €5 pack via order.paid -> balance = +500 credits.
	w := sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_r_paid", now, map[string]any{
		"type": "order.paid",
		"data": map[string]any{
			"id":              "ord_ref_001",
			"status":          "paid",
			"currency":        "eur",
			"net_amount":      500,
			"tax_amount":      0,
			"total_amount":    500,
			"product_id":      cfg.ProductID5EUR,
			"customer":        map[string]any{"id": "cust_r", "external_id": user.Id},
			"metadata":        map[string]any{"user_id": user.Id},
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("order.paid=%d body=%s", w.Code, w.Body.String())
	}

	// User spends €3.50 (350 credits), leaving +150 credits.
	if res := h.Op(adminTok, "billing.adjust", map[string]any{"account": user.Id, "microcredits": -350_000_000}, "spend-350"); res.Status != 200 {
		t.Fatalf("billing.adjust spend-350: %+v", res)
	}

	// 2. Partial refund of €1.00 (100 cents) -> balance drops to +50 credits, not disputed, not blocked.
	partialPayload := map[string]any{
		"type": "order.refunded",
		"data": map[string]any{
			"id":              "ord_ref_001",
			"status":          "partially_refunded",
			"currency":        "eur",
			"net_amount":      500,
			"refunded_amount": 100,
			"product_id":      cfg.ProductID5EUR,
		},
	}
	w = sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_r_part1", now, partialPayload)
	if w.Code != http.StatusOK {
		t.Fatalf("partial refund=%d body=%s", w.Code, w.Body.String())
	}
	var r1 map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &r1)
	if num(r1["refunded_cents"]) != 100 || r1["disputed"] != false {
		t.Fatalf("partial refund resp: %+v", r1)
	}
	// Duplicate retry of partial refund is idempotent.
	wDup := sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_r_part1_dup", now, partialPayload)
	var rDup map[string]any
	_ = json.Unmarshal(wDup.Body.Bytes(), &rDup)
	if rDup["duplicate"] != true {
		t.Fatalf("expected duplicate=true on partial refund retry, got %+v", rDup)
	}

	// 3. Full refund (cumulative refunded_amount=500) -> incremental deduction is 400 cents,
	// balance drops from +50 to -350 credits (<= -100 overdraft_limit): disputed=1, blocked=1, app stopped!
	w = sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_r_full", now, map[string]any{
		"type": "order.refunded",
		"data": map[string]any{
			"id":              "ord_ref_001",
			"status":          "refunded",
			"currency":        "eur",
			"net_amount":      500,
			"refunded_amount": 500,
			"product_id":      cfg.ProductID5EUR,
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("full refund=%d body=%s", w.Code, w.Body.String())
	}
	var r2 map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &r2)
	if num(r2["refunded_cents"]) != 400 || r2["disputed"] != true {
		t.Fatalf("full refund resp: %+v", r2)
	}

	state := h.MustOp(userTok, "billing.get", nil)["state"].(map[string]any)
	if num(state["balance"]) != -350_000_000 || state["blocked"] != true {
		t.Fatalf("wallet after full refund: %+v", state)
	}
	if appRecord(t, h, appID).GetString("desired_state") != "stopped" {
		t.Fatalf("expected app to be stopped after refund breached overdraft floor")
	}

	var disputedCount int
	if err := h.App.DB().NewQuery("SELECT COUNT(*) FROM credit_transactions WHERE order_id={:o} AND disputed=1").
		Bind(dbx.Params{"o": "ord_ref_001"}).Row(&disputedCount); err != nil || disputedCount != 1 {
		t.Fatalf("disputed count=%d err=%v, want 1", disputedCount, err)
	}
}

func TestPolarSecretsNeverLeak(t *testing.T) {
	cfg := testPolarConfig()
	fake := polarx.NewFakeClient()
	h := droptest.NewHosted(t, droptest.Options{Polar: cfg, PolarClient: fake})
	now := time.Unix(1765002000, 0).UTC()
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	user, userTok := h.User("leakcheck@example.test", "user")

	// Normal checkout + upstream error + webhook success + webhook bad signature.
	w1 := h.Request("POST", dropapi.Route, userTok, `{"op":"billing.checkout","input":{"pack":"5eur"}}`)
	fake.Err = errors.New("upstream error")
	w2 := h.Request("POST", dropapi.Route, userTok, `{"op":"billing.checkout","input":{"pack":"5eur"}}`)
	fake.Err = nil

	w3 := sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_leak_1", now, map[string]any{
		"type": "order.paid",
		"data": map[string]any{
			"id":           "ord_leak_1",
			"status":       "paid",
			"currency":     "eur",
			"net_amount":   500,
			"total_amount": 500,
			"product_id":   cfg.ProductID5EUR,
			"metadata":     map[string]any{"user_id": user.Id},
		},
	})
	w4 := sendPolarWebhook(t, h, "whsec_aW52YWxpZA==", "msg_leak_2", now, map[string]any{"type": "order.paid"})

	sentinels := []leakscan.Sentinel{
		{Label: "POLAR_ACCESS_TOKEN", Value: cfg.AccessToken},
		{Label: "POLAR_WEBHOOK_SECRET", Value: cfg.WebhookSecret},
	}
	leakscan.Require(t, sentinels,
		leakscan.DB("db", h.App.DB()),
		leakscan.Bytes("checkout_ok", w1.Body.Bytes()),
		leakscan.Bytes("checkout_err", w2.Body.Bytes()),
		leakscan.Bytes("webhook_ok", w3.Body.Bytes()),
		leakscan.Bytes("webhook_err", w4.Body.Bytes()),
	)
}

func TestPolarCreditsExpireAfterThreeYearsEndOfYearFIFO(t *testing.T) {
	cfg := testPolarConfig()
	h := droptest.NewHosted(t, droptest.Options{Polar: cfg})
	day0 := time.Date(2026, time.June, 15, 12, 0, 0, 0, time.UTC)
	now := day0
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	user, userTok := h.User("expiry-fifo@example.test", "user")
	adminTok := h.Token(h.Owner())

	pay := func(orderID, productID string, cents int64) {
		t.Helper()
		w := sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_"+orderID, now, map[string]any{
			"type": "order.paid",
			"data": map[string]any{
				"id":           orderID,
				"status":       "paid",
				"currency":     "eur",
				"net_amount":   cents,
				"total_amount": cents,
				"product_id":   productID,
				"customer":     map[string]any{"id": "cust_exp", "external_id": user.Id},
				"metadata":     map[string]any{"user_id": user.Id},
			},
		})
		if w.Code != http.StatusOK {
			t.Fatalf("order.paid %s: %d %s", orderID, w.Code, w.Body.String())
		}
	}

	// 2026-06-15: buy €5 pack -> valid through 2029-12-31, expires 2030-01-01 00:00:00 UTC (§ 195, § 199 BGB).
	pay("ord_exp_1", cfg.ProductID5EUR, 500)

	// 2026-09-23: spend €3 (300 credits) -> €2 remains on Lot 1.
	now = day0.Add(100 * 24 * time.Hour)
	if res := h.Op(adminTok, "billing.adjust", map[string]any{"account": user.Id, "microcredits": -300_000_000}, "spend-day100"); res.Status != 200 {
		t.Fatalf("spend-day100: %+v", res)
	}

	// 2027-02-01: buy €15 pack -> valid through 2030-12-31, expires 2031-01-01 00:00:00 UTC. Total balance = €17.
	now = time.Date(2027, time.February, 1, 10, 0, 0, 0, time.UTC)
	pay("ord_exp_2", cfg.ProductID15EUR, 1500)

	// 2029-12-31 23:59:59 UTC: nothing expired yet; next expiry is 2030-01-01 00:00:00 UTC for €2.
	now = time.Date(2029, time.December, 31, 23, 59, 59, 0, time.UTC)
	view := h.MustOp(userTok, "billing.get", nil)
	state := view["state"].(map[string]any)
	wantExp1 := time.Date(2030, time.January, 1, 0, 0, 0, 0, time.UTC).Unix()
	if num(state["balance"]) != 1_700_000_000 || int64(num(state["next_expiry_at"])) != wantExp1 || num(state["next_expiry_microcredits"]) != 200_000_000 {
		t.Fatalf("2029-12-31 state: %+v", state)
	}

	// 2030-01-01 00:00:00 UTC: only the unspent €2 from Lot 1 expires; Lot 2 (€15) stays intact.
	now = time.Date(2030, time.January, 1, 0, 0, 0, 0, time.UTC)
	view = h.MustOp(userTok, "billing.get", nil)
	state = view["state"].(map[string]any)
	wantExp2 := time.Date(2031, time.January, 1, 0, 0, 0, 0, time.UTC).Unix()
	if num(state["balance"]) != 1_500_000_000 || int64(num(state["next_expiry_at"])) != wantExp2 || num(state["next_expiry_microcredits"]) != 1_500_000_000 {
		t.Fatalf("2030-01-01 state: %+v", state)
	}

	// Re-sweeping in 2030 is strictly idempotent.
	now = time.Date(2030, time.January, 2, 0, 0, 0, 0, time.UTC)
	if err := dropserver.ExpireAllCredits(h.App, now.Unix()); err != nil {
		t.Fatalf("ExpireAllCredits 2030-01-02: %v", err)
	}
	if num(h.MustOp(userTok, "billing.get", nil)["state"].(map[string]any)["balance"]) != 1_500_000_000 {
		t.Fatalf("idempotent re-sweep changed balance")
	}

	// 2031-01-01 00:00:00 UTC: Lot 2 expires, balance becomes 0 (never negative).
	now = time.Date(2031, time.January, 1, 0, 0, 0, 0, time.UTC)
	view = h.MustOp(userTok, "billing.get", nil)
	state = view["state"].(map[string]any)
	if num(state["balance"]) != 0 || state["next_expiry_at"] != nil {
		t.Fatalf("2031-01-01 state: %+v", state)
	}
}

func TestCreditExpiryPreservesAdjustmentsOverdraftPayoffAndRefunds(t *testing.T) {
	cfg := testPolarConfig()
	h := droptest.NewHosted(t, droptest.Options{Polar: cfg})
	day0 := time.Date(2026, time.May, 10, 12, 0, 0, 0, time.UTC)
	now := day0
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	user, userTok := h.User("expiry-edge@example.test", "user")
	adminTok := h.Token(h.Owner())

	// Allow a €5 overdraft for this -€1.00 payoff scenario.
	if res := h.Op(adminTok, "billing.configure", map[string]any{
		"pack": 500, "cap": 10000, "starting": 0, "overdraft_limit": 500,
		"euro_micros_per_credit": 10000, "markup_ppm": 1250000, "eur_per_usd_ppm": 1000000,
	}); res.Status != 200 {
		t.Fatalf("configure overdraft: %+v", res)
	}
	// Start in -€1.00 overdraft.
	if res := h.Op(adminTok, "billing.adjust", map[string]any{"account": user.Id, "microcredits": -100_000_000}, "od-100"); res.Status != 200 {
		t.Fatalf("od-100: %+v", res)
	}

	// 2026-05-10: buy €5 pack -> €1 pays off overdraft, so balance = +€4 and expiring lot remaining = €4.
	w := sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_edge_1", now, map[string]any{
		"type": "order.paid",
		"data": map[string]any{
			"id":           "ord_edge_1",
			"status":       "paid",
			"currency":     "eur",
			"net_amount":   500,
			"total_amount": 500,
			"product_id":   cfg.ProductID5EUR,
			"customer":     map[string]any{"id": "cust_edge", "external_id": user.Id},
			"metadata":     map[string]any{"user_id": user.Id},
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("order.paid: %d %s", w.Code, w.Body.String())
	}

	// +10 days: admin adds a non-expiring +€1.00 adjustment -> balance = +€5.
	now = day0.Add(10 * 24 * time.Hour)
	if res := h.Op(adminTok, "billing.adjust", map[string]any{"account": user.Id, "microcredits": 100_000_000}, "perm-grant"); res.Status != 200 {
		t.Fatalf("perm-grant: %+v", res)
	}

	// +30 days: €1.50 partial refund on ord_edge_1 -> deducts from ord_edge_1's lot (leaving €2.50 expiring + €1.00 permanent = €3.50).
	now = day0.Add(30 * 24 * time.Hour)
	w = sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_edge_ref", now, map[string]any{
		"type": "order.refunded",
		"data": map[string]any{
			"id":              "ord_edge_1",
			"status":          "partially_refunded",
			"currency":        "eur",
			"net_amount":      500,
			"refunded_amount": 150,
			"product_id":      cfg.ProductID5EUR,
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("partial refund: %d %s", w.Code, w.Body.String())
	}

	// 2030-01-01 00:00:00 UTC: only the remaining €2.50 from ord_edge_1 expires; the €1.00 permanent adjustment remains!
	now = time.Date(2030, time.January, 1, 0, 0, 0, 0, time.UTC)
	view := h.MustOp(userTok, "billing.get", nil)
	state := view["state"].(map[string]any)
	if num(state["balance"]) != 100_000_000 {
		t.Fatalf("2030-01-01 balance=%v, want 100000000 (€1.00 permanent grant preserved)", state["balance"])
	}
}

func TestPolarTaxInclusiveFullAndPartialRefund(t *testing.T) {
	cfg := testPolarConfig()
	h := droptest.NewHosted(t, droptest.Options{Polar: cfg})
	now := time.Unix(1765200000, 0).UTC()
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	user, userTok := h.User("tax-incl@example.test", "user")

	// Tax-inclusive €5.00 pack (net 420 + 80 VAT = 500 total) credits 500 cents.
	w := sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_ti_paid", now, map[string]any{
		"type": "order.paid",
		"data": map[string]any{
			"id":           "ord_ti_1",
			"status":       "paid",
			"currency":     "eur",
			"net_amount":   420,
			"tax_amount":   80,
			"total_amount": 500,
			"product_id":   cfg.ProductID5EUR,
			"customer":     map[string]any{"id": "cust_ti", "external_id": user.Id},
			"metadata":     map[string]any{"user_id": user.Id},
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("order.paid: %d %s", w.Code, w.Body.String())
	}

	// 50% partial refund (refunded_amount=210 of 420 net) deducts 250 cents (half of 500).
	w = sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_ti_part", now, map[string]any{
		"type": "order.refunded",
		"data": map[string]any{
			"id":              "ord_ti_1",
			"status":          "partially_refunded",
			"currency":        "eur",
			"net_amount":      420,
			"refunded_amount": 210,
			"product_id":      cfg.ProductID5EUR,
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("partial refund: %d %s", w.Code, w.Body.String())
	}
	if bal := num(h.MustOp(userTok, "billing.get", nil)["state"].(map[string]any)["balance"]); bal != 250_000_000 {
		t.Fatalf("balance after 50%% tax-inclusive refund=%d, want 250000000", bal)
	}

	// Remaining full refund (status=refunded, refunded_amount=420) claws back the remaining 250 cents -> balance 0.
	w = sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_ti_full", now, map[string]any{
		"type": "order.refunded",
		"data": map[string]any{
			"id":              "ord_ti_1",
			"status":          "refunded",
			"currency":        "eur",
			"net_amount":      420,
			"refunded_amount": 420,
			"product_id":      cfg.ProductID5EUR,
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("full refund: %d %s", w.Code, w.Body.String())
	}
	if bal := num(h.MustOp(userTok, "billing.get", nil)["state"].(map[string]any)["balance"]); bal != 0 {
		t.Fatalf("balance after full tax-inclusive refund=%d, want 0", bal)
	}
}

func TestGermanB2CStatutoryWithdrawalAndPortal(t *testing.T) {
	cfg := testPolarConfig()
	fake := polarx.NewFakeClient()
	const portalTokenSentinel = "polar_cst_sentinel_never_store_in_db"
	fake.PortalHook = func(_ polarx.CustomerSessionRequest) (polarx.CustomerSessionResponse, error) {
		return polarx.CustomerSessionResponse{
			CustomerPortalURL: "https://sandbox.polar.sh/org/portal?token=" + portalTokenSentinel,
		}, nil
	}
	h := droptest.NewHosted(t, droptest.Options{Polar: cfg, PolarClient: fake})
	day0 := time.Date(2026, time.December, 5, 10, 0, 0, 0, time.UTC)
	now := day0
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	var sentSubjects []string
	var sentBodies []string
	h.App.OnMailerSend().Bind(&hook.Handler[*core.MailerEvent]{
		Id:       "captureWithdrawalMail",
		Priority: -200,
		Func: func(e *core.MailerEvent) error {
			sentSubjects = append(sentSubjects, e.Message.Subject)
			sentBodies = append(sentBodies, e.Message.Text)
			return nil
		},
	})

	alice, aliceTok := h.User("de-alice@example.test", "user")
	_, bobTok := h.User("de-bob@example.test", "user")
	adminTok := h.Token(h.Owner())

	payTaxInclusive := func(orderID string) {
		t.Helper()
		w := sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_"+orderID, now, map[string]any{
			"type": "order.paid",
			"data": map[string]any{
				"id":           orderID,
				"status":       "paid",
				"currency":     "eur",
				"net_amount":   420,
				"tax_amount":   80,
				"total_amount": 500,
				"product_id":   cfg.ProductID5EUR,
				"customer":     map[string]any{"id": "cust_de", "external_id": alice.Id},
				"metadata":     map[string]any{"user_id": alice.Id},
			},
		})
		if w.Code != http.StatusOK {
			t.Fatalf("order.paid %s: %d %s", orderID, w.Code, w.Body.String())
		}
	}

	// Order 1: completely unused €5 tax-inclusive pack.
	payTaxInclusive("ord_de_full")

	// Confirm billing.get exposes the withdrawable order.
	view := h.MustOp(aliceTok, "billing.get", nil)
	orders := view["orders"].([]any)
	if len(orders) != 1 {
		t.Fatalf("orders=%v, want 1", orders)
	}
	ord := orders[0].(map[string]any)
	if ord["withdrawable"] != true || num(ord["refundable_cents"]) != 500 {
		t.Fatalf("order view=%+v", ord)
	}

	// Isolation and validation checks.
	wantError(t, h.Op(bobTok, "billing.withdraw", map[string]any{"order_id": "ord_de_full", "confirm": true}), http.StatusNotFound, "not_found")
	wantError(t, h.Op(adminTok, "billing.withdraw", map[string]any{"order_id": "ord_de_full", "confirm": true}), http.StatusForbidden, "forbidden")
	wantError(t, h.Op(adminTok, "billing.portal", nil), http.StatusForbidden, "forbidden")
	wantError(t, h.Op(aliceTok, "billing.withdraw", map[string]any{"order_id": "ord_de_full", "confirm": false}), http.StatusBadRequest, "invalid_input")

	// Submit statutory withdrawal within 14 days.
	wd := h.MustOp(aliceTok, "billing.withdraw", map[string]any{"order_id": "ord_de_full", "confirm": true})
	if num(wd["refunded_cents"]) != 500 || wd["confirmation_email_sent"] != true {
		t.Fatalf("withdrawal result=%+v", wd)
	}
	if len(fake.RefundRequests) != 1 || fake.RefundRequests[0].Amount != 420 || fake.RefundRequests[0].OrderID != "ord_de_full" {
		t.Fatalf("polar refund request=%+v, want amount=420 for tax-inclusive €5 order", fake.RefundRequests)
	}
	if len(sentSubjects) != 1 || !bytes.Contains([]byte(sentBodies[0]), []byte("ord_de_full")) {
		t.Fatalf("expected § 356a Abs. 4 BGB confirmation email, got subjects=%v bodies=%v", sentSubjects, sentBodies)
	}

	// Duplicate withdrawal is refused immediately.
	wantError(t, h.Op(aliceTok, "billing.withdraw", map[string]any{"order_id": "ord_de_full", "confirm": true}), http.StatusConflict, "withdrawal_already_requested")

	// Balance is immediately held at 0 before the Polar webhook even arrives (prevents spend-while-withdrawing).
	if bal := num(h.MustOp(aliceTok, "billing.get", nil)["state"].(map[string]any)["balance"]); bal != 0 {
		t.Fatalf("balance immediately after withdrawal=%d, want 0", bal)
	}

	// Settle the Polar order.refunded webhook for Order 1; balance must stay 0 (no double-deduction).
	w := sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_ref_de_full", now, map[string]any{
		"type": "order.refunded",
		"data": map[string]any{
			"id":              "ord_de_full",
			"status":          "refunded",
			"currency":        "eur",
			"net_amount":      420,
			"refunded_amount": 420,
			"product_id":      cfg.ProductID5EUR,
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("order.refunded: %d %s", w.Code, w.Body.String())
	}
	if bal := num(h.MustOp(aliceTok, "billing.get", nil)["state"].(map[string]any)["balance"]); bal != 0 {
		t.Fatalf("balance after order.refunded webhook=%d, want 0 (no double-deduction)", bal)
	}

	// Order 2: partially consumed €5 pack (€2.50 spent) -> proportional refund (€2.50 => Polar net 210 cents).
	payTaxInclusive("ord_de_partial")
	if res := h.Op(adminTok, "billing.adjust", map[string]any{"account": alice.Id, "microcredits": -250_000_000}, "use-half"); res.Status != 200 {
		t.Fatalf("use-half: %+v", res)
	}
	wd2 := h.MustOp(aliceTok, "billing.withdraw", map[string]any{"order_id": "ord_de_partial", "confirm": true})
	if num(wd2["refunded_cents"]) != 250 || len(fake.RefundRequests) != 2 || fake.RefundRequests[1].Amount != 210 {
		t.Fatalf("proportional withdrawal=%+v reqs=%+v", wd2, fake.RefundRequests)
	}
	if bal := num(h.MustOp(aliceTok, "billing.get", nil)["state"].(map[string]any)["balance"]); bal != 0 {
		t.Fatalf("balance after partial withdrawal=%d, want 0", bal)
	}

	// Order 3: definitive 4xx Polar rejection releases the pre-held balance cleanly.
	payTaxInclusive("ord_de_fail")
	fake.RefundErr = &polarx.APIError{Label: "refund", StatusCode: http.StatusForbidden}
	if res := h.Op(aliceTok, "billing.withdraw", map[string]any{"order_id": "ord_de_fail", "confirm": true}); res.Status != http.StatusBadGateway {
		t.Fatalf("polar 4xx withdrawal status=%d, want 502", res.Status)
	}
	fake.RefundErr = nil
	if bal := num(h.MustOp(aliceTok, "billing.get", nil)["state"].(map[string]any)["balance"]); bal != 500_000_000 {
		t.Fatalf("balance after definitive 4xx withdrawal release=%d, want 500000000", bal)
	}

	// Order 3b: ambiguous network/timeout error keeps the hold as 'uncertain' (no double-spend).
	payTaxInclusive("ord_de_timeout")
	fake.RefundErr = errors.New("polar temporary outage")
	if res := h.Op(aliceTok, "billing.withdraw", map[string]any{"order_id": "ord_de_timeout", "confirm": true}); res.Status != http.StatusBadGateway {
		t.Fatalf("polar outage withdrawal status=%d, want 502", res.Status)
	}
	fake.RefundErr = nil
	var uncertainStatus string
	_ = h.App.DB().NewQuery("SELECT status FROM drop_billing_withdrawals WHERE order_id='ord_de_timeout'").Row(&uncertainStatus)
	if uncertainStatus != "uncertain" {
		t.Fatalf("expected uncertain withdrawal status on network error, got %q", uncertainStatus)
	}
	if bal := num(h.MustOp(aliceTok, "billing.get", nil)["state"].(map[string]any)["balance"]); bal != 500_000_000 {
		t.Fatalf("balance after uncertain withdrawal hold=%d, want 500000000", bal)
	}

	// Order 4: after 14 days, withdrawal window is expired.
	payTaxInclusive("ord_de_late")
	now = day0.Add(15 * 24 * time.Hour)
	wantError(t, h.Op(aliceTok, "billing.withdraw", map[string]any{"order_id": "ord_de_late", "confirm": true}), http.StatusConflict, "withdrawal_window_expired")

	// Customer portal returns URL, and its customer session token never leaks into the database.
	portal := h.MustOp(aliceTok, "billing.portal", nil)
	if portal["portal_url"] != "https://sandbox.polar.sh/org/portal?token="+portalTokenSentinel {
		t.Fatalf("portal=%+v", portal)
	}
	leakscan.Require(t, []leakscan.Sentinel{
		{Label: "POLAR_PORTAL_TOKEN", Value: portalTokenSentinel},
		{Label: "POLAR_ACCESS_TOKEN", Value: cfg.AccessToken},
		{Label: "POLAR_WEBHOOK_SECRET", Value: cfg.WebhookSecret},
	}, leakscan.DB("db", h.App.DB()))
}

func TestAdminCreditsDirectoryScaleFiltersOrderSearchAndExpirySum(t *testing.T) {
	cfg := testPolarConfig()
	h := droptest.NewHosted(t, droptest.Options{Polar: cfg})
	now := time.Date(2026, time.December, 5, 10, 0, 0, 0, time.UTC)
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	alice, aliceTok := h.User("scale-alice@example.test", "user")
	bob, _ := h.User("scale-bob@example.test", "developer")
	carol, _ := h.User("scale-carol@example.test", "user")
	adminTok := h.Token(h.Owner())

	// Alice makes two €5 purchases in the same year -> both expire 2030-01-01, so next_expiry_microcredits sums both (1,000,000,000).
	for _, oid := range []string{"ord_scale_a1", "ord_scale_a2"} {
		w := sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_"+oid, now, map[string]any{
			"type": "order.paid",
			"data": map[string]any{
				"id":           oid,
				"status":       "paid",
				"currency":     "eur",
				"net_amount":   500,
				"total_amount": 500,
				"product_id":   cfg.ProductID5EUR,
				"customer":     map[string]any{"id": "cust_a", "external_id": alice.Id},
				"metadata":     map[string]any{"user_id": alice.Id},
			},
		})
		if w.Code != http.StatusOK {
			t.Fatalf("order.paid %s: %d %s", oid, w.Code, w.Body.String())
		}
	}
	aliceView := h.MustOp(aliceTok, "billing.get", map[string]any{"orders_limit": 1, "orders_offset": 0})
	if num(aliceView["state"].(map[string]any)["next_expiry_microcredits"]) != 1_000_000_000 {
		t.Fatalf("expected summed next_expiry_microcredits=1000000000 for two same-year lots, got %+v", aliceView["state"])
	}
	if num(aliceView["orders_total"]) != 2 || aliceView["orders_has_more"] != true || len(aliceView["orders"].([]any)) != 1 {
		t.Fatalf("orders pagination page 1: total=%v has_more=%v len=%d", aliceView["orders_total"], aliceView["orders_has_more"], len(aliceView["orders"].([]any)))
	}

	// Bob goes into overdraft and gets blocked at the default -50 credit (-€0.50) floor.
	if res := h.Op(adminTok, "billing.adjust", map[string]any{"account": bob.Id, "microcredits": -50_000_000}, "bob-block"); res.Status != 200 {
		t.Fatalf("bob-block: %+v", res)
	}
	// Carol buys €5, spends €0.40, then gets refunded -> balance -€0.40 (disputed=1, in overdraft, above -€0.50 block floor).
	w := sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_scale_c1", now, map[string]any{
		"type": "order.paid",
		"data": map[string]any{
			"id": "ord_scale_carol_unique", "status": "paid", "currency": "eur",
			"net_amount": 500, "total_amount": 500, "product_id": cfg.ProductID5EUR,
			"customer": map[string]any{"id": "cust_c", "external_id": carol.Id},
			"metadata": map[string]any{"user_id": carol.Id},
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("carol paid: %d", w.Code)
	}
	if res := h.Op(adminTok, "billing.adjust", map[string]any{"account": carol.Id, "microcredits": -40_000_000}, "carol-spend"); res.Status != 200 {
		t.Fatalf("carol-spend: %+v", res)
	}
	w = sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_scale_c1_ref", now, map[string]any{
		"type": "order.refunded",
		"data": map[string]any{
			"id": "ord_scale_carol_unique", "status": "refunded", "currency": "eur",
			"net_amount": 500, "refunded_amount": 500, "product_id": cfg.ProductID5EUR,
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("carol refund: %d", w.Code)
	}

	// Fleet summary counts & status filters.
	all := h.MustOp(adminTok, "billing.accounts", map[string]any{"limit": 10})
	sum := all["summary"].(map[string]any)
	if num(all["total"]) != 3 || num(sum["total_accounts"]) != 3 || num(sum["blocked_accounts"]) != 1 || num(sum["overdraft_accounts"]) != 2 || num(sum["disputed_accounts"]) != 1 {
		t.Fatalf("fleet summary=%+v total=%v", sum, all["total"])
	}
	blocked := h.MustOp(adminTok, "billing.accounts", map[string]any{"status": "blocked"})
	if num(blocked["total"]) != 1 || blocked["accounts"].([]any)[0].(map[string]any)["id"] != bob.Id {
		t.Fatalf("blocked filter=%+v", blocked)
	}
	disputed := h.MustOp(adminTok, "billing.accounts", map[string]any{"status": "disputed"})
	if num(disputed["total"]) != 1 || disputed["accounts"].([]any)[0].(map[string]any)["id"] != carol.Id {
		t.Fatalf("disputed filter=%+v", disputed)
	}
	byOrder := h.MustOp(adminTok, "billing.accounts", map[string]any{"search": "ord_scale_carol_unique"})
	if num(byOrder["total"]) != 1 || byOrder["accounts"].([]any)[0].(map[string]any)["id"] != carol.Id {
		t.Fatalf("order ID search=%+v", byOrder)
	}
	byPurchases := h.MustOp(adminTok, "billing.accounts", map[string]any{"sort": "purchases_desc"})
	if byPurchases["accounts"].([]any)[0].(map[string]any)["id"] != alice.Id {
		t.Fatalf("purchases_desc sort=%+v", byPurchases)
	}

	// user.directory returns fleet summary, supports sorting and negative-credit filtering.
	dir := h.MustOp(adminTok, "user.directory", map[string]any{"sort": "credits_asc", "limit": 25})
	dirSum := dir["summary"].(map[string]any)
	if num(dir["total"]) != 3 || num(dirSum["active"]) != 3 {
		t.Fatalf("user.directory summary=%+v total=%v", dirSum, dir["total"])
	}
	dirRows := dir["users"].([]any)
	if dirRows[0].(map[string]any)["account"] != bob.Id {
		t.Fatalf("expected lowest-credit user bob first, got %+v", dirRows[0])
	}
	dirNeg := h.MustOp(adminTok, "user.directory", map[string]any{"credits": "negative"})
	if num(dirNeg["total"]) != 2 {
		t.Fatalf("expected 2 users in overdraft (bob + carol), got %+v", dirNeg)
	}
}

func TestBillingHardeningFailClosedOverflowAndUnpaidWebhook(t *testing.T) {
	// 1. Simulated billing.buy fails closed (503) unless AllowSimulatedCredits is enabled.
	hClosed := droptest.NewHosted(t, droptest.Options{})
	dropserver.SetServices(hClosed.App, dropserver.Services{
		Releases:              hClosed.Releases,
		Secrets:               hClosed.Secrets,
		AppDomain:             droptest.AppDomain,
		AllowSimulatedCredits: false,
	})
	userC, userCTok := hClosed.User("closed-buy@example.test", "user")
	adminCTok := hClosed.Token(hClosed.Owner())
	wantError(t, hClosed.Op(userCTok, "billing.buy", nil, "closed-1"), http.StatusServiceUnavailable, "billing_unavailable")

	// 2. billing.adjust rejects int64 overflow deltas cleanly.
	if res := hClosed.Op(adminCTok, "billing.adjust", map[string]any{"account": userC.Id, "microcredits": int64(9_000_000_000_000_000_000)}, "overflow-pos"); res.Status != http.StatusConflict {
		t.Fatalf("positive overflow adjust status=%d body=%s, want 409", res.Status, res.Raw)
	}
	if res := hClosed.Op(adminCTok, "billing.adjust", map[string]any{"account": userC.Id, "microcredits": int64(-9_000_000_000_000_000_000)}, "overflow-neg"); res.Status != http.StatusBadRequest {
		t.Fatalf("negative overflow adjust status=%d body=%s, want 400", res.Status, res.Raw)
	}

	// 3. Polar order.paid refuses unpaid or zero-amount payloads without crediting.
	cfg := testPolarConfig()
	h := droptest.NewHosted(t, droptest.Options{Polar: cfg})
	now := time.Unix(1765300000, 0).UTC()
	dropserver.SetAgentClock(h.App, func() time.Time { return now })
	alice, aliceTok := h.User("unpaid-check@example.test", "user")

	for _, tc := range []struct {
		name    string
		payload map[string]any
	}{
		{"unpaid_status", map[string]any{
			"type": "order.paid",
			"data": map[string]any{
				"id": "ord_unpaid_1", "status": "pending", "paid": false,
				"currency": "eur", "net_amount": 500, "total_amount": 500,
				"product_id": cfg.ProductID5EUR, "metadata": map[string]any{"user_id": alice.Id},
			},
		}},
		{"zero_total_amount", map[string]any{
			"type": "order.paid",
			"data": map[string]any{
				"id": "ord_zero_1", "status": "paid", "paid": true,
				"currency": "eur", "net_amount": 0, "total_amount": 0,
				"product_id": cfg.ProductID5EUR, "metadata": map[string]any{"user_id": alice.Id},
			},
		}},
	} {
		w := sendPolarWebhook(t, h, cfg.WebhookSecret, "msg_"+tc.name, now, tc.payload)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s status=%d body=%s, want 400", tc.name, w.Code, w.Body.String())
		}
		if bal := num(h.MustOp(aliceTok, "billing.get", nil)["state"].(map[string]any)["balance"]); bal != 0 {
			t.Fatalf("%s credited balance=%d, want 0", tc.name, bal)
		}
	}
}

func TestPolarReconcileMissedWebhooks(t *testing.T) {
	cfg := testPolarConfig()
	fake := polarx.NewFakeClient()
	h := droptest.NewHosted(t, droptest.Options{Polar: cfg, PolarClient: fake})
	now := time.Date(2026, time.December, 8, 12, 0, 0, 0, time.UTC)
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	adminTok := h.Token(h.Owner())
	alice, aliceTok := h.User("reconcile-alice@example.test", "user")

	// Non-admin cannot call billing.reconcile_polar.
	wantError(t, h.Op(aliceTok, "billing.reconcile_polar", nil), http.StatusForbidden, "forbidden")

	fake.Orders = []polarx.OrderData{
		{
			ID:          "ord_missed_1",
			Status:      "paid",
			Paid:        true,
			Currency:    "eur",
			NetAmount:   420,
			TaxAmount:   80,
			TotalAmount: 500,
			ProductID:   cfg.ProductID5EUR,
			Customer:    &polarx.OrderCustomer{ID: "cust_1", ExternalID: alice.Id},
			Metadata:    map[string]any{"user_id": alice.Id},
		},
		{
			ID:             "ord_missed_partial_refund",
			Status:         "partially_refunded",
			Paid:           true,
			Currency:       "eur",
			NetAmount:      420,
			TaxAmount:      80,
			TotalAmount:    500,
			RefundedAmount: 210, // 50% of net -> 250 cents refunded -> +250 cents net
			ProductID:      cfg.ProductID5EUR,
			Customer:       &polarx.OrderCustomer{ID: "cust_1", ExternalID: alice.Id},
			Metadata:       map[string]any{"user_id": alice.Id},
		},
		{
			ID:          "ord_unpaid_skip",
			Status:      "pending",
			Paid:        false,
			Currency:    "eur",
			TotalAmount: 500,
			ProductID:   cfg.ProductID5EUR,
			Metadata:    map[string]any{"user_id": alice.Id},
		},
		{
			ID:          "ord_other_product_skip",
			Status:      "paid",
			Paid:        true,
			Currency:    "eur",
			TotalAmount: 500,
			ProductID:   "prod_unrecognized",
			Metadata:    map[string]any{"user_id": alice.Id},
		},
	}

	// First pass credits both paid orders and applies the missed 50% refund cleanly.
	res := h.MustOp(adminTok, "billing.reconcile_polar", map[string]any{"limit": 50})
	if num(res["scanned"]) != 4 || num(res["credited"]) != 2 || num(res["refunded"]) != 1 || num(res["skipped"]) != 2 || num(res["errors"]) != 0 {
		t.Fatalf("unexpected first reconcile result: %+v", res)
	}
	// Balance should be 500 credits + 250 credits = 750 credits (750_000_000 microcredits).
	if bal := num(h.MustOp(aliceTok, "billing.get", nil)["state"].(map[string]any)["balance"]); bal != 750_000_000 {
		t.Fatalf("balance after reconcile=%d, want 750000000", bal)
	}

	// Second pass is 100% idempotent (0 credited, 0 refunded, 2 duplicates).
	res2 := h.MustOp(adminTok, "billing.reconcile_polar", map[string]any{"limit": 50})
	if num(res2["credited"]) != 0 || num(res2["refunded"]) != 0 || num(res2["duplicates"]) != 2 || num(res2["skipped"]) != 2 {
		t.Fatalf("expected idempotent second reconcile, got %+v", res2)
	}
	if bal := num(h.MustOp(aliceTok, "billing.get", nil)["state"].(map[string]any)["balance"]); bal != 750_000_000 {
		t.Fatalf("balance after second reconcile=%d, want 750000000", bal)
	}

	// Single-order reconcile by order_id works for a newly missed order.
	fake.Orders = append(fake.Orders, polarx.OrderData{
		ID:          "ord_single_1",
		Status:      "paid",
		Paid:        true,
		Currency:    "eur",
		NetAmount:   420,
		TaxAmount:   80,
		TotalAmount: 500,
		ProductID:   cfg.ProductID5EUR,
		Metadata:    map[string]any{"user_id": alice.Id},
	})
	res3 := h.MustOp(adminTok, "billing.reconcile_polar", map[string]any{"order_id": "ord_single_1"})
	if num(res3["scanned"]) != 1 || num(res3["credited"]) != 1 {
		t.Fatalf("unexpected single-order reconcile: %+v", res3)
	}
	if bal := num(h.MustOp(aliceTok, "billing.get", nil)["state"].(map[string]any)["balance"]); bal != 1_250_000_000 {
		t.Fatalf("balance after single reconcile=%d, want 1250000000", bal)
	}
}
