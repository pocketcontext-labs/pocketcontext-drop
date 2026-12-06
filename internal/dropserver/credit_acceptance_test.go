package dropserver_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func TestCreditPurchases(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	first, token := h.User("balance@example.test", "user")
	_, other := h.User("separate@example.test", "user")
	owner := h.Token(h.Owner())
	wantError(t, h.Op(other, "billing.get", map[string]any{"account": first.Id}), 404, "not_found")
	wantError(t, h.Op(other, "billing.accounts", nil), 403, "forbidden")
	cfg := map[string]any{"pack": 500, "cap": 500, "starting": 0, "overdraft_limit": 500, "euro_micros_per_credit": 10000, "markup_ppm": 1250000, "eur_per_usd_ppm": 1000000}
	h.MustOp(owner, "billing.configure", cfg)
	var wg sync.WaitGroup
	results := make([]droptest.OpResult, 2)
	for i := range results {
		wg.Go(func() { results[i] = h.Op(token, "billing.buy", nil, fmt.Sprintf("pack-%d", i)) })
	}
	wg.Wait()
	winner := 0
	if results[1].Status == 200 {
		winner = 1
	}
	if results[winner].Status != 200 || results[1-winner].Error["code"] != "credit_cap" {
		t.Fatalf("simultaneous purchases: %+v", results)
	}
	replay := h.Op(token, "billing.buy", nil, fmt.Sprintf("pack-%d", winner))
	if !replay.Replayed || num(replay.Result["balance"]) != 500_000_000 {
		t.Fatalf("replay: %+v", replay)
	}
	accounts := h.MustOp(owner, "billing.accounts", map[string]any{"search": "BALANCE@", "limit": 1})
	if accounts["has_more"] != false || len(accounts["accounts"].([]any)) != 1 || accounts["accounts"].([]any)[0].(map[string]any)["id"] != first.Id {
		t.Fatalf("credit account search: %v", accounts)
	}
	view := h.MustOp(token, "billing.get", nil)
	if len(view["entries"].([]any)) != 1 || len(h.MustOp(other, "billing.get", nil)["entries"].([]any)) != 0 {
		t.Fatal("ledger isolation or replay")
	}
}

func TestNegativeBalanceAndOverdraftSuspension(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	account, token := h.User("overdraft@example.test", "developer")
	admin := h.Token(h.Owner())
	node, _, agent := h.Node("overdraft-node", hostA)

	// Configure a small overdraft limit (5 credits) so the test can exercise
	// negative balances, floor enforcement, and automatic resume concisely.
	cfg := map[string]any{"pack": 500, "cap": 10000, "starting": 0, "overdraft_limit": 5, "euro_micros_per_credit": 10000, "markup_ppm": 1250000, "eur_per_usd_ppm": 1000000}
	h.MustOp(admin, "billing.configure", cfg)

	ids := []string{deployedApp(t, h, token, "od-one", 1), deployedApp(t, h, token, "od-two", 2)}
	h.MustOp(token, "app.set", map[string]any{"app": ids[1], "vcpu": 2})
	for _, id := range ids {
		h.MustOp(admin, "placement.set", map[string]any{"app": id, "node": node})
	}
	now := time.Now().UTC().Truncate(time.Second)
	dropserver.SetAgentClock(h.App, func() time.Time { return now })
	send := func(phases ...string) {
		t.Helper()
		rows := []map[string]any{}
		for i, p := range phases {
			r := appRecord(t, h, ids[i])
			nib := r.GetString("nib_app_id")
			rows = append(rows, appReport(nib, nib+"-dep-"+r.GetString("deployment_seq"), p))
		}
		body := reportOf(hostA, rows...)
		body["nibrunner"].(map[string]any)["reportedAt"] = now.Format(time.RFC3339)
		if status, res := report(t, h, agent, body); status != 200 {
			t.Fatalf("report %d %v", status, res)
		}
	}

	// Brand-new account with balance 0 has 5 credits available via overdraft.
	view := h.MustOp(token, "billing.get", nil)
	state := view["state"].(map[string]any)
	if num(state["balance"]) != 0 || num(state["available"]) != 5_000_000 || num(state["active_rate"]) != 3 {
		t.Fatalf("initial overdraft wallet: %+v", state)
	}

	// Run both apps (1x + 2x = 3 credits/hour) for 1 hour -> balance becomes -3 credits.
	send("running", "starting")
	now = now.Add(time.Hour)
	send("running", "running")
	send("running", "running") // duplicate timestamp ignored
	view = h.MustOp(token, "billing.get", nil)
	state = view["state"].(map[string]any)
	if num(state["balance"]) != -3_000_000 || num(state["available"]) != 2_000_000 || state["blocked"] == true {
		t.Fatalf("negative balance within overdraft: %+v", state)
	}
	if num(state["daily_cost"]) != 3_000_000 || num(state["awake_rate"]) != 3 {
		t.Fatalf("burn summary: %+v", state)
	}

	// Run another hour -> balance drops to -6 credits (past -5 floor); apps stop with holds.
	now = now.Add(time.Hour)
	send("running", "running")
	for _, id := range ids {
		if r := appRecord(t, h, id); r.GetBool("archived") || r.GetString("desired_state") != "stopped" {
			t.Fatal("overdraft exhaustion did not stop app in place", id)
		}
	}
	wantError(t, h.Op(token, "app.start", map[string]any{"app": ids[0]}), 409, "credits_required")
	// Admin cannot manually adjust further below the overdraft floor.
	wantError(t, h.Op(admin, "billing.adjust", map[string]any{"account": account.Id, "microcredits": -1_000_000}, "below-floor"), 400, "invalid_input")

	// Buying a pack clears holds and resumes apps without altering volumes/releases.
	if r := h.Op(token, "billing.buy", nil, "overdraft-top-up"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	for _, id := range ids {
		r := appRecord(t, h, id)
		if r.GetBool("archived") || r.GetString("desired_state") == "stopped" {
			t.Fatal("top-up did not resume held app", id)
		}
	}
	var holds int
	if err := h.App.DB().NewQuery("SELECT COUNT(*) FROM drop_credit_holds").Row(&holds); err != nil || holds != 0 {
		t.Fatalf("holds after top-up: %d, %v", holds, err)
	}

	// Admin can set a negative target balance down to -overdraft_limit.
	target := -2_000_000
	if r := h.Op(admin, "billing.adjust", map[string]any{"account": account.Id, "target_microcredits": target}, "neg-target"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	if got := num(h.MustOp(token, "billing.get", nil)["state"].(map[string]any)["balance"]); got != target {
		t.Fatalf("target balance = %d, want %d", got, target)
	}
}

func TestNewUserGetsS3Immediately(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{GuardedDB: true})
	services := dropserver.Services{Releases: h.Releases, Secrets: h.Secrets, AppDomain: droptest.AppDomain, CrewReplicaBucket: "crew-replica-fixture", AWSRegion: "eu-north-1"}
	dropserver.SetServices(h.App, services)
	h.Invite("new-user@example.test", "developer")
	token := h.SignIn("new-user@example.test").Token
	id := newCrewApp(t, h, token, "new-crew")
	seedRelease(t, h, token, id, droptest.ELF(4096, 1), true)
	node, _, agent := h.Node("s3-node", hostA)
	h.MustOp(h.Token(h.Owner()), "placement.set", map[string]any{"app": id, "node": node})

	// Without buying any credits, the new user's managed app immediately gets S3.
	d, _ := desired(t, h, agent)
	if len(d.Apps) != 1 {
		t.Fatalf("desired: %+v", d)
	}
	a := d.Apps[0]
	if a.LocalOnly || !a.ProxyOnly || a.CrewReplicaBucket != "crew-replica-fixture" || a.AWSRegion != "eu-north-1" {
		t.Fatalf("new user should get S3 immediately: %+v", a)
	}
	me := h.MustOp(token, "me", nil)
	mc, ok := me["credits"].(map[string]any)
	if !ok || num(mc["balance"]) != 0 || num(mc["available"]) != 500_000_000 || num(mc["overdraft_limit"]) != 500 {
		t.Fatalf("me.credits: %+v", me)
	}
}

func TestCreditS3Collection(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{Usage: true})
	user, token := h.User("s3-billing@example.test", "developer")
	id := createApp(t, h, user.Id, "s3-billing")
	nib := appRecord(t, h, id).GetString("nib_app_id")
	if r := h.Op(token, "billing.buy", nil, "pack"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	now := time.Now().UTC()
	h.Usage.PutObject(logKey(now, "charge"), []byte(gets(now, nib, 2, 0)))
	inv := droptest.UsageConfig.InventoryPrefix
	day := now.Format(time.DateOnly)
	data := inv + "data/00000000-0000-4000-8000-000000000001.csv.gz"
	manifest := fmt.Sprintf(`{"sourceBucket":"crew-replica-fixture","fileFormat":"CSV","fileSchema":"Bucket, Key, VersionId, IsLatest, IsDeleteMarker, Size, LastModifiedDate, StorageClass, IsMultipartUploaded","files":[{"key":%q,"size":1}]}`, data)
	h.Usage.PutObject(inv+day+"T01-00Z/manifest.json", []byte(manifest))
	h.Usage.PutObject(data, gz(t, fmt.Sprintf("\"b\",\"%s/db\",\"v1\",\"true\",\"false\",\"1073741824\",\"t\",\"STANDARD\",\"false\"\n", nib)))
	collect(t, h)
	collect(t, h)
	const expected = 500_000_000
	view := h.MustOp(token, "billing.get", nil)
	if n := num(view["state"].(map[string]any)["balance"]); n != expected {
		t.Fatalf("balance %d, want %d: %+v", n, expected, view)
	}
	if len(view["entries"].([]any)) != 1 {
		t.Fatal("usage monitoring changed the account ledger", view)
	}
}

func TestCreditHostCounterDelta(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, token := h.User("counter@example.test", "developer")
	node, _, agent := h.Node("counter-node", hostA)
	app := deployedApp(t, h, token, "counter-app", 1)
	h.MustOp(h.Token(h.Owner()), "placement.set", map[string]any{"app": app, "node": node})
	rec := appRecord(t, h, app)
	nib := rec.GetString("nib_app_id")
	at := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	dropserver.SetAgentClock(h.App, func() time.Time { return at })
	send := func(awake, billable int) {
		row := appReport(nib, nib+"-dep-"+rec.GetString("deployment_seq"), "sleeping")
		row["awakeCounter"] = map[string]any{"measuredSeconds": awake, "billableSeconds": billable}
		body := reportOf(hostA, row)
		body["nibrunner"].(map[string]any)["reportedAt"] = at.Format(time.RFC3339)
		if status, res := report(t, h, agent, body); status != 200 {
			t.Fatalf("report %d %v", status, res)
		}
	}
	send(20, 10)
	at = at.Add(time.Hour)
	send(300, 200)
	send(300, 200)
	view := h.MustOp(token, "billing.get", nil)
	expect := -(200 * 1_000_000 / 3600)
	if got := num(view["state"].(map[string]any)["balance"]); got != expect {
		t.Fatalf("balance %d, want %d", got, expect)
	}
}

func TestDeploymentRatesAndCounterBounds(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, token := h.User("rates@example.test", "developer")
	node, _, agent := h.Node("rates-node", hostA)
	if r := h.Op(token, "billing.buy", nil, "fund"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	app := deployedApp(t, h, token, "rate-app", 1)
	h.MustOp(h.Token(h.Owner()), "placement.set", map[string]any{"app": app, "node": node})
	at := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	dropserver.SetAgentClock(h.App, func() time.Time { return at })
	record := appRecord(t, h, app)
	nib := record.GetString("nib_app_id")
	old := nib + "-dep-" + record.GetString("deployment_seq")
	send := func(dep string, seconds int64) {
		row := appReport(nib, dep, "running")
		row["awakeCounter"] = map[string]any{"measuredSeconds": seconds, "billableSeconds": seconds}
		body := reportOf(hostA, row)
		body["nibrunner"].(map[string]any)["reportedAt"] = at.Format(time.RFC3339)
		if status, res := report(t, h, agent, body); status != 200 {
			t.Fatalf("report %d %v", status, res)
		}
	}
	send(old, 1800) // the first-ever report arrives after a network outage
	h.MustOp(token, "app.set", map[string]any{"app": app, "vcpu": 2})
	current := nib + "-dep-" + appRecord(t, h, app).GetString("deployment_seq")
	at = at.Add(time.Minute)
	send(current, 60)
	at = at.Add(time.Minute)
	send(old, 1860)
	send(old, 1860)
	at = at.Add(time.Hour)
	send(current, 1<<32) // implausible delta, ignored
	send(current, 120)
	// 1× for 1860 seconds, 2× for 120 seconds.
	expect := 500_000_000 - (1860+2*120)*1_000_000/3600
	got := h.MustOp(token, "billing.get", nil)
	if balance := num(got["state"].(map[string]any)["balance"]); balance != expect {
		t.Fatalf("balance %d want %d, %+v", balance, expect, got)
	}
}

func TestHourlyComputeFlushingAndEarlyOverdraftEnforcement(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, token := h.User("hourly@example.test", "developer")
	admin := h.Token(h.Owner())
	node, _, agent := h.Node("hourly-node", hostA)
	cfg := map[string]any{"pack": 500, "cap": 10000, "starting": 0, "overdraft_limit": 1, "euro_micros_per_credit": 10000, "markup_ppm": 1250000, "eur_per_usd_ppm": 1000000}
	h.MustOp(admin, "billing.configure", cfg)

	app := deployedApp(t, h, token, "hourly-app", 1)
	h.MustOp(token, "app.set", map[string]any{"app": app, "vcpu": 2})
	h.MustOp(admin, "placement.set", map[string]any{"app": app, "node": node})
	rec := appRecord(t, h, app)
	nib := rec.GetString("nib_app_id")
	dep := nib + "-dep-" + rec.GetString("deployment_seq")
	at := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	dropserver.SetAgentClock(h.App, func() time.Time { return at })
	send := func(phase string, seconds int64) {
		t.Helper()
		row := appReport(nib, dep, phase)
		row["awakeCounter"] = map[string]any{"measuredSeconds": seconds, "billableSeconds": seconds}
		body := reportOf(hostA, row)
		body["nibrunner"].(map[string]any)["reportedAt"] = at.Format(time.RFC3339)
		if status, res := report(t, h, agent, body); status != 200 {
			t.Fatalf("report %d %v", status, res)
		}
	}

	// First report establishes the baseline with 0 seconds.
	send("running", 0)
	// Mid-hour wake/sleep cycles update awake status in real time without writing ledger rows.
	at = at.Add(5 * time.Minute)
	send("sleeping", 300)
	view := h.MustOp(token, "billing.get", nil)
	if num(view["state"].(map[string]any)["awake_rate"]) != 0 || len(view["entries"].([]any)) != 0 {
		t.Fatalf("expected sleeping status with no mid-hour ledger row: %+v", view)
	}
	at = at.Add(10 * time.Minute)
	send("running", 300)
	if got := num(h.MustOp(token, "billing.get", nil)["state"].(map[string]any)["awake_rate"]); got != 2 {
		t.Fatalf("expected real-time awake rate 2, got %d", got)
	}
	at = at.Add(5 * time.Minute)
	send("sleeping", 600)
	if entries := h.MustOp(token, "billing.get", nil)["entries"].([]any); len(entries) != 0 {
		t.Fatalf("expected no ledger row before 1 hour, got %+v", entries)
	}

	// At 1 hour, a single ledger row flushes the exact 600s accumulated across both sessions.
	at = at.Add(40 * time.Minute)
	send("sleeping", 600)
	view = h.MustOp(token, "billing.get", nil)
	entries := view["entries"].([]any)
	expect := -(600 * 2 * 1_000_000 / 3600)
	if len(entries) != 1 || num(view["state"].(map[string]any)["balance"]) != expect {
		t.Fatalf("hourly flush entries=%d balance=%d want=%d", len(entries), num(view["state"].(map[string]any)["balance"]), expect)
	}

	// Approaching the 1-credit overdraft limit mid-hour flushes immediately and stops the app.
	at = at.Add(25 * time.Minute)
	send("running", 1800) // +1200s at 2x = 0.6667 credits -> total 1.0000 credit = overdraft limit!
	if appRecord(t, h, app).GetString("desired_state") != "stopped" {
		t.Fatal("expected immediate mid-hour flush and credit hold when hitting overdraft floor")
	}
	if bal := num(h.MustOp(token, "billing.get", nil)["state"].(map[string]any)["balance"]); bal != -1_000_000 {
		t.Fatalf("balance at overdraft floor = %d, want -1000000", bal)
	}
}
