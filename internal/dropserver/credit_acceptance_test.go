package dropserver_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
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
	cfg := map[string]any{"pack": 500, "cap": 500, "starting": 0, "overdraft_limit": 500, "euro_micros_per_credit": 10000}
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
	cfg := map[string]any{"pack": 500, "cap": 10000, "starting": 0, "overdraft_limit": 5, "euro_micros_per_credit": 10000}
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
	if !ok || num(mc["balance"]) != 0 || num(mc["available"]) != 50_000_000 || num(mc["overdraft_limit"]) != 50 {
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
	cfg := map[string]any{"pack": 500, "cap": 10000, "starting": 0, "overdraft_limit": 1, "euro_micros_per_credit": 10000}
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

func TestBillingConfigurePartialOverdraftUpdate(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	admin := h.Token(h.Owner())
	_, user := h.User("partial-cfg@example.test", "user")

	wantError(t, h.Op(user, "billing.configure", map[string]any{"overdraft_limit": 200}), 403, "forbidden")
	wantError(t, h.Op(admin, "billing.configure", map[string]any{}), 400, "invalid_input")
	wantError(t, h.Op(admin, "billing.configure", map[string]any{"overdraft_limit": -1}), 400, "invalid_input")

	updated := h.MustOp(admin, "billing.configure", map[string]any{"overdraft_limit": 175})
	if num(updated["overdraft_limit"]) != 175 || num(updated["pack"]) != 500 || num(updated["cap"]) != 10000 || num(updated["euro_micros_per_credit"]) != 10000 {
		t.Fatalf("partial billing.configure = %+v", updated)
	}
	// Verify an audit event with before/after settings was recorded.
	events := h.MustOp(admin, "event.list", map[string]any{"all": true, "limit": 5})["events"].([]any)
	if len(events) == 0 || events[0].(map[string]any)["action"] != "billing.configure" {
		t.Fatalf("expected billing.configure audit event, got %+v", events)
	}
}

func TestSoftAppCreationLimits(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "probe.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			func() {
				defer c.Close()
				r := bufio.NewReader(c)
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				var digest string
				var size int64
				if _, err := fmt.Sscan(line, &digest, &size); err != nil {
					return
				}
				if _, err := io.CopyN(io.Discard, r, size); err != nil {
					return
				}
				_, _ = io.WriteString(c, `{"outcome":"success","manifest":{"schema":"drop.manifest/v1","app":"demo","version":"1.0.0","http_port":8080,"health":"tcp","minimum":{"memory_mib":256,"cpu_quarters":1,"disk_mib":1024}}}`)
			}()
		}
	}()
	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: sock})
	admin := h.Token(h.Owner())
	node := h.MustOp(admin, "node.create", map[string]any{"name": "limits-node", "host_id": hostA})
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "limits-node", "pool": "shared"})
	_, nodeToken := h.NodeLogin("limits-node", node["password"].(string))
	ready := reportOf(hostA)
	ready["nibrunner"].(map[string]any)["capacity"].(map[string]any)["vcpuCount"] = 16
	ready["nibrunner"].(map[string]any)["capacity"].(map[string]any)["memoryMib"] = 32768
	ready["nibrunner"].(map[string]any)["capacity"].(map[string]any)["cacheBytes"] = 200 * 1024 * 1024 * 1024
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["vcpuCount"] = 16
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["memoryMib"] = 32768
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["cacheBytes"] = 200 * 1024 * 1024 * 1024
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)["cpuQuarterQuota"] = true
	if code, body := report(t, h, nodeToken, ready); code != 200 {
		t.Fatal(body)
	}
	release := droptest.ELF(4096, 77)
	publishSimple := func() {
		t.Helper()
		link := h.MustOp(admin, "catalog.upload", map[string]any{
			"product":    "demo",
			"version":    "1.0.0",
			"commit_url": "https://github.com/example/demo/commit/" + strings.Repeat("1", 40),
		})
		res := h.Upload(link["path"].(string), release)
		if res.Code != 200 {
			t.Fatalf("catalog upload: %d %s", res.Code, res.Body)
		}
		var out struct {
			SHA256 string `json:"sha256"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		h.MustOp(admin, "catalog.publish", map[string]any{"sha256": out.SHA256, "prefix": "demo"})
	}
	publishSimple()

	// Default global limits are 2 unfunded / 10 funded.
	accountsView := h.MustOp(admin, "billing.accounts", nil)
	settings := accountsView["settings"].(map[string]any)
	if num(settings["default_unfunded_app_limit"]) != 2 || num(settings["default_funded_app_limit"]) != 10 {
		t.Fatalf("initial default app limits = %+v, want 2/10", settings)
	}

	// New user alice inherits (2, 10) personal limits.
	aliceRec, alice := h.User("alice-limits@example.test", "user")
	meCredits := h.MustOp(alice, "me", nil)["credits"].(map[string]any)
	if num(meCredits["apps_count"]) != 0 || num(meCredits["app_limit"]) != 2 || num(meCredits["unfunded_app_limit"]) != 2 || num(meCredits["funded_app_limit"]) != 10 {
		t.Fatalf("alice initial me.credits = %+v", meCredits)
	}

	// Unfunded alice creates 2 apps; 3rd is refused with 409 app_limit_reached + top-up guidance.
	h.MustOp(alice, "catalog.install", map[string]any{"product": "demo", "name": "App 1"})
	h.MustOp(alice, "catalog.install", map[string]any{"product": "demo", "name": "App 2"})
	meCredits = h.MustOp(alice, "me", nil)["credits"].(map[string]any)
	if meCredits["app_limit_reached"] != true || meCredits["app_limit_next_step"] != "add_credits" || meCredits["min_top_up_label"] != "€5.00" {
		t.Fatalf("alice at-limit me.credits = %+v", meCredits)
	}
	creditsState := h.MustOp(alice, "billing.get", nil)["state"].(map[string]any)
	if creditsState["app_limit_reached"] != true || creditsState["app_limit_next_step"] != "add_credits" || creditsState["app_limit_message"] != meCredits["app_limit_message"] {
		t.Fatalf("billing.get state drifted from me.credits: state=%+v me=%+v", creditsState, meCredits)
	}
	errThird := h.Op(alice, "catalog.install", map[string]any{"product": "demo", "name": "App 3"})
	wantError(t, errThird, 409, dropapi.CodeAppLimitReached)
	if !strings.Contains(errThird.Raw, "€5.00") {
		t.Fatalf("expected top-up guidance (€5.00) in error body, got %s", errThird.Raw)
	}
	if !strings.Contains(errThird.Raw, meCredits["app_limit_message"].(string)) {
		t.Fatalf("expected 409 error to match me.credits.app_limit_message (%q), got %s", meCredits["app_limit_message"], errThird.Raw)
	}

	// Buying credits unlocks funded_app_limit (10). Alice creates 3 more apps (total 5).
	if res := h.Op(alice, "billing.buy", nil, "alice-topup-1"); res.Status != 200 {
		t.Fatalf("billing.buy failed: %d %s", res.Status, res.Raw)
	}
	meCredits = h.MustOp(alice, "me", nil)["credits"].(map[string]any)
	if num(meCredits["apps_count"]) != 2 || num(meCredits["app_limit"]) != 10 || meCredits["app_limit_reached"] == true {
		t.Fatalf("alice funded me.credits = %+v, want apps_count=2 app_limit=10 app_limit_reached=false", meCredits)
	}
	var appIDs []string
	for _, name := range []string{"App 3", "App 4", "App 5"} {
		res := h.MustOp(alice, "catalog.install", map[string]any{"product": "demo", "name": name})
		appIDs = append(appIDs, res["app"].(map[string]any)["id"].(string))
	}

	// Alice's balance drops into negative overdraft (-10 credits, still above -50 floor):
	// all 5 existing apps remain untouched (not stopped), but creating a 6th is blocked.
	if res := h.Op(admin, "billing.adjust", map[string]any{
		"account":             aliceRec.Id,
		"target_microcredits": -10 * 1_000_000,
	}, "alice-into-overdraft"); res.Status != 200 {
		t.Fatalf("billing.adjust failed: %d %s", res.Status, res.Raw)
	}
	for _, id := range appIDs {
		if st := appRecord(t, h, id).GetString("desired_state"); st == "stopped" {
			t.Fatalf("existing app %s was stopped when balance dropped negative, want untouched", id)
		}
	}
	wantError(t, h.Op(alice, "catalog.install", map[string]any{"product": "demo", "name": "App 6"}), 409, dropapi.CodeAppLimitReached)

	// AWS-style soft limits: changing defaults via billing.configure affects NEW users only.
	wantError(t, h.Op(alice, "billing.configure", map[string]any{"default_unfunded_app_limit": 5}), 403, dropapi.CodeForbidden)
	wantError(t, h.Op(admin, "billing.configure", map[string]any{"default_unfunded_app_limit": 12, "default_funded_app_limit": 10}), 400, dropapi.CodeInvalidInput)
	updatedSettings := h.MustOp(admin, "billing.configure", map[string]any{
		"default_unfunded_app_limit": 3,
		"default_funded_app_limit":   15,
	})
	if num(updatedSettings["default_unfunded_app_limit"]) != 3 || num(updatedSettings["default_funded_app_limit"]) != 15 {
		t.Fatalf("updated defaults = %+v, want 3/15", updatedSettings)
	}
	// Existing alice still has personal limits (2, 10).
	aliceCreditsAfter := h.MustOp(alice, "me", nil)["credits"].(map[string]any)
	if num(aliceCreditsAfter["unfunded_app_limit"]) != 2 || num(aliceCreditsAfter["funded_app_limit"]) != 10 {
		t.Fatalf("existing user limits changed after default update: %+v", aliceCreditsAfter)
	}
	// Newly created bob inherits (3, 15) and can create 3 unfunded apps (4th blocked).
	_, bob := h.User("bob-limits@example.test", "user")
	bobCredits := h.MustOp(bob, "me", nil)["credits"].(map[string]any)
	if num(bobCredits["unfunded_app_limit"]) != 3 || num(bobCredits["funded_app_limit"]) != 15 {
		t.Fatalf("new user bob did not inherit updated defaults: %+v", bobCredits)
	}
	for i := 1; i <= 3; i++ {
		h.MustOp(bob, "catalog.install", map[string]any{"product": "demo", "name": fmt.Sprintf("Bob %d", i)})
	}
	wantError(t, h.Op(bob, "catalog.install", map[string]any{"product": "demo", "name": "Bob 4"}), 409, dropapi.CodeAppLimitReached)

	// Admin raises alice's personal limits via user.set -> alice can now create a 6th app even in overdraft.
	wantError(t, h.Op(alice, "user.set", map[string]any{"user": aliceRec.Id, "unfunded_app_limit": 6}), 403, dropapi.CodeForbidden)
	wantError(t, h.Op(admin, "user.set", map[string]any{"user": h.Owner().Id, "unfunded_app_limit": 6}), 400, dropapi.CodeInvalidInput)
	wantError(t, h.Op(admin, "user.set", map[string]any{"user": aliceRec.Id, "unfunded_app_limit": 12, "funded_app_limit": 10}), 400, dropapi.CodeInvalidInput)
	setRes := h.MustOp(admin, "user.set", map[string]any{
		"user":               aliceRec.Email(),
		"unfunded_app_limit": 6,
		"funded_app_limit":   20,
	})["user"].(map[string]any)
	if num(setRes["unfunded_app_limit"]) != 6 || num(setRes["funded_app_limit"]) != 20 {
		t.Fatalf("user.set personal limits = %+v, want 6/20", setRes)
	}
	// Directory exposes alice's custom personal limits.
	dirUsers := h.MustOp(admin, "user.directory", map[string]any{"search": "alice-limits"})["users"].([]any)
	if len(dirUsers) != 1 || num(dirUsers[0].(map[string]any)["unfunded_app_limit"]) != 6 || num(dirUsers[0].(map[string]any)["funded_app_limit"]) != 20 {
		t.Fatalf("user.directory personal limits = %+v", dirUsers)
	}
	// Alice can now create her 6th app (5 < 6), and a 7th is blocked.
	h.MustOp(alice, "catalog.install", map[string]any{"product": "demo", "name": "App 6"})
	wantError(t, h.Op(alice, "catalog.install", map[string]any{"product": "demo", "name": "App 7"}), 409, dropapi.CodeAppLimitReached)
}

func TestBillingGetLedgerPaging(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	aliceRec, alice := h.User("ledger-alice@example.test", "user")
	bobRec, bob := h.User("ledger-bob@example.test", "user")

	const totalAlice = 125
	const totalBob = 15
	baseTime := int64(1797000000)
	for i := 0; i < totalAlice; i++ {
		if _, err := h.App.DB().Insert("drop_credit_ledger", dbx.Params{
			"owner":   aliceRec.Id,
			"app":     "app-alice",
			"kind":    "compute",
			"source":  fmt.Sprintf("paging-alice-%03d", i),
			"delta":   int64(-1000),
			"created": baseTime + int64(i)*3600,
		}).Execute(); err != nil {
			t.Fatalf("seed alice entry %d: %v", i, err)
		}
	}
	for i := 0; i < totalBob; i++ {
		if _, err := h.App.DB().Insert("drop_credit_ledger", dbx.Params{
			"owner":   bobRec.Id,
			"app":     "app-bob",
			"kind":    "compute",
			"source":  fmt.Sprintf("paging-bob-%03d", i),
			"delta":   int64(-2000),
			"created": baseTime + int64(i)*3600,
		}).Execute(); err != nil {
			t.Fatalf("seed bob entry %d: %v", i, err)
		}
	}

	entryIDs := func(view map[string]any) []int64 {
		raw := view["entries"].([]any)
		ids := make([]int64, len(raw))
		for i, item := range raw {
			ids[i] = int64(num(item.(map[string]any)["id"]))
		}
		return ids
	}

	// Default returns 100 entries with has_more: true.
	page1 := h.MustOp(alice, "billing.get", nil)
	ids1 := entryIDs(page1)
	if len(ids1) != 100 || page1["has_more"] != true {
		t.Fatalf("default billing.get: len=%d has_more=%v, want 100/true", len(ids1), page1["has_more"])
	}

	// limit=500 returns all 125 entries with has_more: false.
	allView := h.MustOp(alice, "billing.get", map[string]any{"limit": 500})
	allIDs := entryIDs(allView)
	if len(allIDs) != totalAlice || allView["has_more"] != false {
		t.Fatalf("limit=500: len=%d has_more=%v, want %d/false", len(allIDs), allView["has_more"], totalAlice)
	}
	for i := 1; i < len(allIDs); i++ {
		if allIDs[i] >= allIDs[i-1] {
			t.Fatalf("entries not strictly descending by id at %d: %d >= %d", i, allIDs[i], allIDs[i-1])
		}
	}

	// limit=101 succeeds (above old 100 cap).
	v101 := h.MustOp(alice, "billing.get", map[string]any{"limit": 101})
	if len(entryIDs(v101)) != 101 || v101["has_more"] != true {
		t.Fatalf("limit=101: len=%d has_more=%v, want 101/true", len(entryIDs(v101)), v101["has_more"])
	}

	// offset=100 returns the remaining 25 older entries with has_more: false.
	page2 := h.MustOp(alice, "billing.get", map[string]any{"offset": 100})
	ids2 := entryIDs(page2)
	if len(ids2) != 25 || page2["has_more"] != false {
		t.Fatalf("offset=100: len=%d has_more=%v, want 25/false", len(ids2), page2["has_more"])
	}
	for i, id := range ids2 {
		if id != allIDs[100+i] {
			t.Fatalf("offset=100 mismatch at %d: got %d want %d", i, id, allIDs[100+i])
		}
	}

	// limit=50, offset=50 returns exact middle slice.
	mid := h.MustOp(alice, "billing.get", map[string]any{"limit": 50, "offset": 50})
	midIDs := entryIDs(mid)
	if len(midIDs) != 50 || mid["has_more"] != true {
		t.Fatalf("limit=50 offset=50: len=%d has_more=%v, want 50/true", len(midIDs), mid["has_more"])
	}
	for i, id := range midIDs {
		if id != allIDs[50+i] {
			t.Fatalf("limit=50 offset=50 mismatch at %d: got %d want %d", i, id, allIDs[50+i])
		}
	}

	// Existing cursor pagination with before still returns identical older entries.
	byBefore := h.MustOp(alice, "billing.get", map[string]any{"before": ids1[len(ids1)-1]})
	beforeIDs := entryIDs(byBefore)
	if len(beforeIDs) != 25 || byBefore["has_more"] != false {
		t.Fatalf("before cursor: len=%d has_more=%v, want 25/false", len(beforeIDs), byBefore["has_more"])
	}
	for i, id := range beforeIDs {
		if id != ids2[i] {
			t.Fatalf("before vs offset mismatch at %d: got %d want %d", i, id, ids2[i])
		}
	}

	// Validation bounds for limit, offset, and before.
	wantError(t, h.Op(alice, "billing.get", map[string]any{"limit": 501}), 400, dropapi.CodeInvalidInput)
	wantError(t, h.Op(alice, "billing.get", map[string]any{"limit": -1}), 400, dropapi.CodeInvalidInput)
	wantError(t, h.Op(alice, "billing.get", map[string]any{"offset": -1}), 400, dropapi.CodeInvalidInput)
	wantError(t, h.Op(alice, "billing.get", map[string]any{"offset": 10001}), 400, dropapi.CodeInvalidInput)
	wantError(t, h.Op(alice, "billing.get", map[string]any{"before": -1}), 400, dropapi.CodeInvalidInput)

	// Tenant isolation: bob paging with offset sees only bob's own entries.
	bobPage := h.MustOp(bob, "billing.get", map[string]any{"offset": 10})
	if got := bobPage["entries"].([]any); len(got) != 5 || bobPage["has_more"] != false {
		t.Fatalf("bob offset=10: len=%d has_more=%v, want 5/false", len(got), bobPage["has_more"])
	} else {
		for _, item := range got {
			if item.(map[string]any)["app"] != "app-bob" {
				t.Fatalf("bob received non-bob entry: %+v", item)
			}
		}
	}
	wantError(t, h.Op(bob, "billing.get", map[string]any{"account": aliceRec.Id, "offset": 10}), 404, dropapi.CodeNotFound)
}
