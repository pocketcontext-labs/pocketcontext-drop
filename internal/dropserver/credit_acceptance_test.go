package dropserver_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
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
	wantError(t, h.Op(other, "credits.get", map[string]any{"account": first.Id}), 404, "not_found")
	wantError(t, h.Op(other, "credits.accounts", nil), 403, "forbidden")
	cfg := map[string]any{"pack": 500, "cap": 500, "starting": 0, "euro_micros_per_credit": 10000, "markup_ppm": 1250000, "eur_per_usd_ppm": 1000000}
	h.MustOp(owner, "credits.configure", cfg)
	var wg sync.WaitGroup
	results := make([]droptest.OpResult, 2)
	for i := range results {
		wg.Go(func() { results[i] = h.Op(token, "credits.buy", nil, fmt.Sprintf("pack-%d", i)) })
	}
	wg.Wait()
	winner := 0
	if results[1].Status == 200 {
		winner = 1
	}
	if results[winner].Status != 200 || results[1-winner].Error["code"] != "credit_cap" {
		t.Fatalf("simultaneous purchases: %+v", results)
	}
	replay := h.Op(token, "credits.buy", nil, fmt.Sprintf("pack-%d", winner))
	if !replay.Replayed || num(replay.Result["balance"]) != 500_000_000 {
		t.Fatalf("replay: %+v", replay)
	}
	accounts := h.MustOp(owner, "credits.accounts", map[string]any{"query": "BALANCE@", "limit": 1})
	if accounts["has_more"] != false || len(accounts["accounts"].([]any)) != 1 || accounts["accounts"].([]any)[0].(map[string]any)["id"] != first.Id {
		t.Fatalf("credit account search: %v", accounts)
	}
	view := h.MustOp(token, "credits.get", nil)
	if len(view["entries"].([]any)) != 1 || len(h.MustOp(other, "credits.get", nil)["entries"].([]any)) != 0 {
		t.Fatal("ledger isolation or replay")
	}
}

func TestSharedTrialAndPaidSuspension(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	account, token := h.User("trial@example.test", "developer")
	admin := h.Token(h.Owner())
	node, _, agent := h.Node("trial-node", hostA)
	ids := []string{deployedApp(t, h, token, "trial-one", 1), deployedApp(t, h, token, "trial-two", 2)}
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
	send("running", "starting")
	now = now.Add(29 * time.Minute)
	send("running", "running")
	send("running", "running")
	view := h.MustOp(token, "credits.get", nil)
	if got := num(view["state"].(map[string]any)["trial_seconds"]); got != 3480 {
		t.Fatalf("trial after reconnect and replay: %d", got)
	}
	now = now.Add(time.Minute)
	send("sleeping", "running")
	for _, id := range ids {
		if r := appRecord(t, h, id); r.GetBool("archived") || r.GetString("desired_state") != "stopped" {
			t.Fatal("expired buffer did not stop in place", id)
		}
	}
	wantError(t, h.Op(token, "app.start", map[string]any{"app": ids[0]}), 409, "credits_required")
	if r := h.Op(token, "credits.buy", nil, "trial-top-up"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	for _, id := range ids {
		r := appRecord(t, h, id)
		if r.GetBool("archived") || r.GetString("desired_state") == "stopped" {
			t.Fatal("top-up did not restore", id)
		}
	}
	if r := h.Op(admin, "credits.adjust", map[string]any{"account": account.Id, "microcredits": 1 - 500_000_000}, "small-balance"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	now = now.Add(time.Second)
	send("running", "sleeping")
	now = now.Add(time.Minute)
	send("running", "sleeping")
	view = h.MustOp(token, "credits.get", nil)
	left := num(view["state"].(map[string]any)["trial_seconds"])
	if left != 59 {
		t.Fatalf("buffer consumed %d seconds crossing zero, want 59", left)
	}
	if res := h.Op(token, "credits.buy", nil, "trial-top-up"); !res.Replayed {
		t.Fatal("expected purchase replay")
	}
	view = h.MustOp(token, "credits.get", nil)
	if num(view["state"].(map[string]any)["trial_seconds"]) != left {
		t.Fatal("replayed top-up reset buffer")
	}
	now = now.Add(time.Hour)
	send("running", "sleeping")
	for _, id := range ids {
		r := appRecord(t, h, id)
		if r.GetBool("archived") || r.GetString("desired_state") != "stopped" {
			t.Fatal("balance depletion did not suspend", id)
		}
	}
	if r := h.Op(token, "credits.buy", nil, "paid-top-up"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	for _, id := range ids {
		if appRecord(t, h, id).GetString("desired_state") == "stopped" {
			t.Fatal("paid app did not resume")
		}
	}
}

func TestCreditS3Collection(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{Usage: true})
	user, token := h.User("s3-billing@example.test", "developer")
	id := createApp(t, h, user.Id, "s3-billing")
	nib := appRecord(t, h, id).GetString("nib_app_id")
	if r := h.Op(token, "credits.buy", nil, "pack"); r.Status != 200 {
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
	view := h.MustOp(token, "credits.get", nil)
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
	day := time.Now().UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	at := day.Add(23*time.Hour + 30*time.Minute)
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
	view := h.MustOp(token, "credits.get", nil)
	if n := num(view["state"].(map[string]any)["trial_seconds"]); n != 200 {
		t.Fatalf("trial billed %d, want 200", n)
	}
	var measured, billable, sampled int
	err := h.App.DB().NewQuery("SELECT sum(measured),sum(billable),sum(sampled) FROM drop_credit_comparison").Row(&measured, &billable, &sampled)
	if err != nil || measured != 280 || billable != 190 || sampled != 0 {
		t.Fatalf("overlap: %d %d %d %v", measured, billable, sampled, err)
	}
	// Execute the documented 24-hour comparison query for both sides of
	// midnight. The interval spans 23:30..00:30, so each day receives half.
	doc, err := os.ReadFile(filepath.Join(droptest.Root(t), "docs", "agent-api.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(doc), "### Awake accounting")
	if !ok {
		t.Fatal("comparison manual missing")
	}
	_, code, ok := strings.Cut(section, "```sql\n")
	if !ok {
		t.Fatal("comparison query missing")
	}
	query, _, _ := strings.Cut(code, "```")
	query = strings.NewReplacer(":node", "{:node}", ":start", "{:start}").Replace(query)
	for _, start := range []int64{day.Unix(), day.Add(24 * time.Hour).Unix()} {
		var appID, dep string
		var phase1, host, billed float64
		var gap int
		if err := h.App.DB().NewQuery(query).Bind(dbx.Params{"node": node, "start": start}).Row(&appID, &dep, &phase1, &host, &billed, &gap); err != nil {
			t.Fatal(err)
		}
		if appID != app || phase1 != 0 || host != 140 || billed != 95 || gap != 3600 {
			t.Fatalf("window %d: %q %.2f %.2f %.2f gap %d", start, appID, phase1, host, billed, gap)
		}
	}
}

func TestExistingManagedCrewEntersTrial(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{GuardedDB: true})
	services := dropserver.Services{Releases: h.Releases, Secrets: h.Secrets, AppDomain: droptest.AppDomain, CrewReplicaBucket: "crew-replica-fixture", AWSRegion: "eu-north-1"}
	dropserver.SetServices(h.App, services)
	h.Invite("legacy-crew@example.test", "developer")
	token := h.SignIn("legacy-crew@example.test").Token
	id := newCrewApp(t, h, token, "existing-crew")
	seedRelease(t, h, token, id, droptest.ELF(4096, 1), true)
	node, _, agent := h.Node("legacy-node", hostA)
	h.MustOp(h.Token(h.Owner()), "placement.set", map[string]any{"app": id, "node": node})
	before := appRecord(t, h, id)
	// Recreate the pre-credit schema, preserving the deployed release, volume,
	// placement and email account, then run the real upgrade twice.
	db := h.App.DB()
	for _, trigger := range []string{"drop_credit_create", "drop_credit_execution_create", "drop_credit_execution_update"} {
		if _, err := db.NewQuery("DROP TRIGGER " + trigger).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"settings", "accounts", "ledger", "meter", "comparison", "local_deploy", "holds", "executions", "compute_carry"} {
		if _, err := db.NewQuery("DROP TABLE drop_credit_" + table).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.NewQuery("DELETE FROM _migrations WHERE file IN ('1820002400_credits.js','1820002911_grant_generations.js')").Execute(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := h.App.RunAppMigrations(); err != nil {
			t.Fatal(err)
		}
	}
	view := h.MustOp(token, "credits.get", nil)
	state := view["state"].(map[string]any)
	if num(state["balance"]) != 0 || state["paid"] != false || num(state["trial_seconds"]) != 0 || len(view["entries"].([]any)) != 0 {
		t.Fatalf("upgrade wallet: %v", view)
	}
	after := appRecord(t, h, id)
	for _, field := range []string{"volume_id", "current_release", "owner", "crew_enrollment", "desired_state"} {
		if before.GetString(field) != after.GetString(field) {
			t.Fatalf("upgrade changed %s", field)
		}
	}
	if after.GetInt("deployment_seq") != before.GetInt("deployment_seq")+1 {
		t.Fatal("upgrade must restart managed guest exactly once")
	}
	checkStorage := func(paid bool) {
		t.Helper()
		d, _ := desired(t, h, agent)
		if len(d.Apps) != 1 {
			t.Fatalf("desired: %+v", d)
		}
		a := d.Apps[0]
		if a.LocalOnly == paid || a.ProxyOnly != paid || (a.CrewReplicaBucket != "") != paid || (a.AWSRegion != "") != paid {
			t.Fatalf("storage entitlement: %+v", a)
		}
	}
	checkStorage(false)
	// Exhaust the shared buffer with two consecutive observations of the
	// same running deployment. Capture the release and volume before funding.
	rec := appRecord(t, h, id)
	at := time.Now().UTC().Truncate(time.Second)
	row := appReport(rec.GetString("nib_app_id"), rec.GetString("nib_app_id")+"-dep-"+rec.GetString("deployment_seq"), "running")
	heartbeat := reportOf(hostA, row)
	for range 2 {
		dropserver.SetAgentClock(h.App, func() time.Time { return at })
		heartbeat["nibrunner"].(map[string]any)["reportedAt"] = at.Format(time.RFC3339)
		if status, res := report(t, h, agent, heartbeat); status != 200 {
			t.Fatal(status, res)
		}
		at = at.Add(time.Hour)
	}
	if appRecord(t, h, id).GetString("desired_state") != "stopped" {
		t.Fatal("expected a credit hold")
	}
	if r := h.Op(token, "credits.buy", nil, "legacy-pack"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	checkStorage(false)
	staged := appRecord(t, h, id)
	if staged.GetInt("deployment_seq") != rec.GetInt("deployment_seq")+1 || staged.GetString("volume_id") != rec.GetString("volume_id") || staged.GetString("current_release") != rec.GetString("current_release") || staged.GetString("desired_state") != "on-request" {
		t.Fatal("top-up must restore eligibility with one revision on the existing volume and release")
	}
	var holds int
	if err := h.App.DB().NewQuery("SELECT COUNT(*) FROM drop_credit_holds WHERE app={:a}").Bind(dbx.Params{"a": id}).Row(&holds); err != nil || holds != 0 {
		t.Fatalf("holds after top-up: %d, %v", holds, err)
	}
	legacy, raw := desired(t, h, agent)
	if legacy.Apps[0].DesiredState != "stopped" || strings.Contains(raw, `"deferUntilRequest"`) {
		t.Fatal("legacy node must retain the stopped app")
	}
	heartbeat = reportOf(hostA)
	heartbeat["nibrunner"].(map[string]any)["versions"].(map[string]any)["deferUntilRequest"] = true
	if status, res := report(t, h, agent, heartbeat); status != 200 {
		t.Fatal(status, res)
	}
	ready, _ := desired(t, h, agent)
	next := ready.Apps[0]
	if next.DesiredState != "on-request" || !next.DeferUntilRequest || !next.LocalOnly || next.ProxyOnly || next.DeploymentID != legacy.Apps[0].DeploymentID {
		t.Fatal("local configuration must be staged for the next request")
	}
	if !h.Op(token, "credits.buy", nil, "legacy-pack").Replayed || appRecord(t, h, id).GetInt("deployment_seq") != staged.GetInt("deployment_seq") {
		t.Fatal("replayed purchase changed the staged deployment")
	}
	// Simulate the already-delivered generation from an older control plane.
	if _, err := db.NewQuery("DELETE FROM drop_credit_local_deploy").Execute(); err != nil {
		t.Fatal(err)
	}
	checkStorage(false)
	repaired := appRecord(t, h, id)
	if repaired.GetInt("deployment_seq") != staged.GetInt("deployment_seq")+1 ||
		repaired.GetString("volume_id") != staged.GetString("volume_id") ||
		repaired.GetString("current_release") != staged.GetString("current_release") {
		t.Fatal("repair must reapply local storage on the same volume and release")
	}
	checkStorage(false)
	if appRecord(t, h, id).GetInt("deployment_seq") != repaired.GetInt("deployment_seq") {
		t.Fatal("a repeated desired pull redeployed an already repaired app")
	}

	// Grant-enabled deployments must keep the metered local generation
	// available until the node can accept an allocation.
	services.OfflineRetentionDays, services.Replica = 7, &fakeBarrier{}
	dropserver.SetServices(h.App, services)
	checkStorage(false)
	if appRecord(t, h, id).GetInt("deployment_seq") != repaired.GetInt("deployment_seq") {
		t.Fatal("a node without a grant epoch lost its working local generation")
	}
	heartbeat["nibrunner"].(map[string]any)["versions"].(map[string]any)["offlineGrantEpoch"] = strings.Repeat("a", 32)
	if status, res := report(t, h, agent, heartbeat); status != 200 {
		t.Fatal(status, res)
	}
	checkStorage(true)
	promoted, _ := desired(t, h, agent)
	a := promoted.Apps[0]
	if a.Grant == nil || a.Grant.S3 <= 0 || a.Grant.Deployment != a.DeploymentID ||
		a.Volume.VolumeID != repaired.GetString("volume_id") {
		t.Fatalf("wrong storage promotion: %+v", a)
	}
	var grants int
	if err := db.NewQuery("SELECT COUNT(*) FROM drop_offline_grants WHERE app={:a}").Bind(dbx.Params{"a": id}).Row(&grants); err != nil || grants != 1 {
		t.Fatalf("storage grants after repeated desired pulls: %d, %v", grants, err)
	}
}

func TestDeploymentRatesAndCounterBounds(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, token := h.User("rates@example.test", "developer")
	node, _, agent := h.Node("rates-node", hostA)
	if r := h.Op(token, "credits.buy", nil, "fund"); r.Status != 200 {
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
	at = at.Add(time.Minute)
	send(current, 1<<32) // implausible delta, ignored
	send(current, 120)
	// 1× for 1860 seconds, 2× for 120 seconds.
	expect := 500_000_000 - (1860+2*120)*1_000_000/3600
	got := h.MustOp(token, "credits.get", nil)
	if balance := num(got["state"].(map[string]any)["balance"]); balance != expect {
		t.Fatalf("balance %d want %d, %+v", balance, expect, got)
	}
}

func TestSecondPurchasePreservesPaidIntervalAndResetsOnlyFutureBuffer(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	account, token := h.User("again@example.test", "developer")
	admin := h.Token(h.Owner())
	node, _, agent := h.Node("purchases", hostA)
	app := deployedApp(t, h, token, "two-purchases", 1)
	h.MustOp(admin, "placement.set", map[string]any{"app": app, "node": node})
	r := appRecord(t, h, app)
	nib := r.GetString("nib_app_id")
	now := time.Now().UTC().Truncate(time.Second)
	dropserver.SetAgentClock(h.App, func() time.Time { return now })
	send := func() {
		body := reportOf(hostA, appReport(nib, nib+"-dep-"+r.GetString("deployment_seq"), "running"))
		body["nibrunner"].(map[string]any)["reportedAt"] = now.Format(time.RFC3339)
		if n, reply := report(t, h, agent, body); n != 200 {
			t.Fatalf("report %d %v", n, reply)
		}
	}
	buy := func(key string) {
		if res := h.Op(token, "credits.buy", nil, key); res.Status != 200 {
			t.Fatal(res.Raw)
		}
	}
	buy("first")
	send()
	now = now.Add(30 * time.Second)
	buy("second")
	now = now.Add(30 * time.Second)
	send()
	wallet := h.MustOp(token, "credits.get", nil)["state"].(map[string]any)
	if n := num(wallet["balance"]); n != 1000000000-60*1000000/3600 {
		t.Fatalf("paid interval lost across second purchase: %v", wallet)
	}
	now = now.Add(30 * time.Second)
	buy("third")
	wallet = h.MustOp(token, "credits.get", nil)["state"].(map[string]any)
	if res := h.Op(admin, "credits.adjust", map[string]any{"account": account.Id, "microcredits": 1 - num(wallet["balance"])}, "nearly-empty"); res.Status != 200 {
		t.Fatal(res.Raw)
	}
	now = now.Add(30 * time.Second)
	send()
	wallet = h.MustOp(token, "credits.get", nil)["state"].(map[string]any)
	if n := num(wallet["trial_seconds"]); n != 30 {
		t.Fatalf("pre-reset seconds debited from fresh buffer: %v", wallet)
	}
}
