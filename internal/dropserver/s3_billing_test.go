package dropserver_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"math/big"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/usage"
)

func putInventoryFixture(t *testing.T, h *droptest.Hosted, day string, rows string) {
	t.Helper()
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write([]byte(rows))
	_ = w.Close()
	dataKey := droptest.UsageConfig.InventoryPrefix + "data/" + day + ".csv.gz"
	h.Usage.PutObject(dataKey, gz.Bytes())
	manifest := fmt.Sprintf(`{"fileFormat":"CSV","fileSchema":"Bucket, Key, Size, IsLatest, IsDeleteMarker","files":[{"key":%q}]}`, dataKey)
	h.Usage.PutObject(droptest.UsageConfig.InventoryPrefix+day+"T00-00Z/manifest.json", []byte(manifest))
}

func floorRat(r *big.Rat) int64 {
	return new(big.Int).Quo(r.Num(), r.Denom()).Int64()
}

func TestS3DailyBillingWithEgressAndInventory(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{Usage: true})
	owner := h.Token(h.Owner())
	_, tokA := h.User("s3-a@example.test", "developer")
	n1, _, _ := h.Node("node-s3", hostA)
	appA := deployedApp(t, h, tokA, "s3-app", 1)
	h.MustOp(owner, "placement.set", map[string]any{"app": appA, "node": n1})
	nibA := appRecord(t, h, appA).GetString("nib_app_id")

	// Set billing cutover to 2026-12-01 so 2026-11-30 is pre-cutover and never billed.
	if _, err := h.App.DB().NewQuery("INSERT INTO drop_usage_state(name, value) VALUES('s3_billing_start_day','2026-12-01') ON CONFLICT(name) DO UPDATE SET value=excluded.value").Execute(); err != nil {
		t.Fatal(err)
	}

	preDay := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	day1 := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	// Pre-cutover log (must NOT be billed).
	h.Usage.PutObject(logKey(preDay, "pre"), []byte(
		logLine(preDay, "REST.GET.OBJECT", nibA+"/old", "GET /"+nibA+"/old HTTP/1.1", 200, fmt.Sprint(usage.GB), fmt.Sprint(usage.GB))+"\n",
	))

	// Day 1 logs: 1000 Class A (PUT), 2000 Class B (GET) with 1 GiB total egress,
	// plus 50 DELETE (free) and 50 denied 403 with huge bytes (excluded).
	var day1Log bytes.Buffer
	for range 1000 {
		day1Log.WriteString(logLine(day1, "REST.PUT.OBJECT", nibA+"/w", "PUT /"+nibA+"/w HTTP/1.1", 200, "0", "1024") + "\n")
	}
	// 1 GET carries 1 GiB egress, 1999 GETs carry 0 bytes -> 2000 Class B, 1 GiB BytesOut.
	day1Log.WriteString(logLine(day1, "REST.GET.OBJECT", nibA+"/big", "GET /"+nibA+"/big HTTP/1.1", 200, fmt.Sprint(usage.GB), fmt.Sprint(usage.GB)) + "\n")
	for range 1999 {
		day1Log.WriteString(logLine(day1, "REST.GET.OBJECT", nibA+"/r", "GET /"+nibA+"/r HTTP/1.1", 200, "0", "10") + "\n")
	}
	for range 50 {
		day1Log.WriteString(logLine(day1, "REST.DELETE.OBJECT", nibA+"/d", "DELETE /"+nibA+"/d HTTP/1.1", 204, "0", "0") + "\n")
		day1Log.WriteString(logLine(day1, "REST.GET.OBJECT", nibA+"/secret", "GET /"+nibA+"/secret HTTP/1.1", 403, fmt.Sprint(usage.GB), fmt.Sprint(usage.GB)) + "\n")
	}
	h.Usage.PutObject(logKey(day1, "d1"), day1Log.Bytes())

	// Day 2 log (current day — must NOT be billed yet).
	h.Usage.PutObject(logKey(day2, "d2"), []byte(
		logLine(day2, "REST.GET.OBJECT", nibA+"/today", "GET /"+nibA+"/today HTTP/1.1", 200, fmt.Sprint(usage.GB), fmt.Sprint(usage.GB))+"\n",
	))

	// Collect at 2026-12-02 01:30 UTC (within 2h grace of Day 1): nothing billed yet.
	res, err := dropserver.CollectUsage(context.Background(), h.App, time.Date(2026, 12, 2, 1, 30, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if res.S3BilledEntries != 0 {
		t.Fatalf("billed before grace window: %+v", res)
	}

	// Still waiting for inventory before 06:00 UTC (InventoryPrefix is configured).
	res, err = dropserver.CollectUsage(context.Background(), h.App, time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if res.S3BilledEntries != 0 {
		t.Fatalf("billed before inventory grace window: %+v", res)
	}

	// Day 1 S3 Inventory arrives (2 GiB current + 1 GiB noncurrent = 3 GiB stored).
	invCSV := fmt.Sprintf("bucket,%s/cur,%d,true,false\nbucket,%s/old,%d,false,false\n", nibA, 2*usage.GB, nibA, 1*usage.GB)
	putInventoryFixture(t, h, "2026-12-01", invCSV)

	res, err = dropserver.CollectUsage(context.Background(), h.App, time.Date(2026, 12, 2, 3, 15, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if res.S3BilledEntries != 1 {
		t.Fatalf("expected 1 daily S3 billing entry, got %+v", res)
	}

	settings := dropapi.CreditSettings{
		S3ClassAMicrocreditsPer1K:     625_000,
		S3ClassBMicrocreditsPer1K:     50_000,
		S3EgressMicrocreditsPerGiB:    11_250_000,
		S3StorageMicrocreditsPerGiBMo: 2_875_000,
	}
	wantDay1 := floorRat(dropapi.StorageCost(
		usage.Counts{ClassA: 1000, ClassB: 2000, BytesOut: usage.GB},
		usage.Stored{CurrentBytes: 2 * usage.GB, NoncurrentBytes: 1 * usage.GB},
		31, // December has 31 days
		settings,
	))
	if res.S3BilledMicrocredits != wantDay1 {
		t.Fatalf("day1 billed = %d, want %d", res.S3BilledMicrocredits, wantDay1)
	}

	// Re-running CollectUsage is strictly idempotent.
	res2, err := dropserver.CollectUsage(context.Background(), h.App, time.Date(2026, 12, 2, 4, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if res2.S3BilledEntries != 0 || res2.S3BilledMicrocredits != 0 {
		t.Fatalf("duplicate billing on rerun: %+v", res2)
	}

	// Late log object arrives for Day 1 with another 1 GiB egress -> posts ONLY the incremental delta.
	h.Usage.PutObject(logKey(day1, "d1-late"), []byte(
		logLine(day1, "REST.GET.OBJECT", nibA+"/late", "GET /"+nibA+"/late HTTP/1.1", 200, fmt.Sprint(usage.GB), fmt.Sprint(usage.GB))+"\n",
	))
	res3, err := dropserver.CollectUsage(context.Background(), h.App, time.Date(2026, 12, 2, 5, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	wantDay1Total := floorRat(dropapi.StorageCost(
		usage.Counts{ClassA: 1000, ClassB: 2001, BytesOut: 2 * usage.GB},
		usage.Stored{CurrentBytes: 2 * usage.GB, NoncurrentBytes: 1 * usage.GB},
		31,
		settings,
	))
	if res3.S3BilledEntries != 1 || res3.S3BilledMicrocredits != wantDay1Total-wantDay1 {
		t.Fatalf("late delta = %+v, want %d", res3, wantDay1Total-wantDay1)
	}

	// Verify ledger balance reflects exact total and pre-cutover day was never billed.
	got := h.MustOp(tokA, "billing.get", map[string]any{})
	state := got["state"].(map[string]any)
	if int64(num(state["balance"])) != -wantDay1Total {
		t.Fatalf("balance = %v, want %d", state["balance"], -wantDay1Total)
	}

	// Pruning: insert an old hourly row (120 days old) and verify CollectUsage prunes it.
	oldHour := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
	if _, err := h.App.DB().NewQuery("INSERT INTO app_usage_hourly(id, app, hour, source, class_a) VALUES('oldhourly000001', {:a}, {:h}, 's3log', 5)").
		Bind(dbx.Params{"a": appA, "h": oldHour}).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := dropserver.CollectUsage(context.Background(), h.App, time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	var oldCount int
	if err := h.App.DB().NewQuery("SELECT COUNT(*) FROM app_usage_hourly WHERE id='oldhourly000001'").Row(&oldCount); err != nil {
		t.Fatal(err)
	}
	if oldCount != 0 {
		t.Fatalf("expected old hourly row pruned, found %d", oldCount)
	}
}

func TestBlockedAccountContinuesS3BillingAndRequiresPositiveToUnblock(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{Usage: true})
	owner := h.Token(h.Owner())
	userA, tokA := h.User("blocked-a@example.test", "developer")
	_, tokB := h.User("healthy-b@example.test", "developer")
	_ = tokB
	n1, _, _ := h.Node("node-blk", hostA)
	appA := deployedApp(t, h, tokA, "blk-app", 1)
	h.MustOp(owner, "placement.set", map[string]any{"app": appA, "node": n1})
	h.MustOp(tokA, "app.set", map[string]any{"app": appA, "desired_state": "running"})
	nibA := appRecord(t, h, appA).GetString("nib_app_id")

	if _, err := h.App.DB().NewQuery("INSERT INTO drop_usage_state(name, value) VALUES('s3_billing_start_day','2026-12-01') ON CONFLICT(name) DO UPDATE SET value=excluded.value").Execute(); err != nil {
		t.Fatal(err)
	}

	// Configure a 500-credit overdraft floor for this 2-pack recovery scenario.
	if r := h.Op(owner, "billing.configure", map[string]any{
		"pack": 500, "cap": 10000, "starting": 0, "overdraft_limit": 500,
		"euro_micros_per_credit": 10000,
	}); r.Status != 200 {
		t.Fatalf("configure overdraft: %d %+v", r.Status, r)
	}

	// Exhaust account A to the -500 credit floor -> blocked and app paused.
	if r := h.Op(owner, "billing.adjust", map[string]any{"account": userA.Id, "target_microcredits": -500_000_000}, "hit-floor"); r.Status != 200 {
		t.Fatalf("exhaust account: %d %+v", r.Status, r)
	}
	if appRecord(t, h, appA).GetString("desired_state") != "stopped" {
		t.Fatalf("expected app stopped on block")
	}

	// While blocked, S3 inventory shows 100 GiB stored on 2026-12-01 -> still billed!
	putInventoryFixture(t, h, "2026-12-01", fmt.Sprintf("bucket,%s/data,%d,true,false\n", nibA, 100*usage.GB))
	res, err := dropserver.CollectUsage(context.Background(), h.App, time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if res.S3BilledEntries != 1 || res.S3BilledMicrocredits <= 0 {
		t.Fatalf("expected blocked account S3 storage to keep billing, got %+v", res)
	}

	got := h.MustOp(tokA, "billing.get", map[string]any{})
	state := got["state"].(map[string]any)
	balAfterS3 := int64(num(state["balance"]))
	if balAfterS3 >= -500_000_000 || state["blocked"] != true || num(state["available"]) != 0 {
		t.Fatalf("expected deeper negative blocked state, got %+v", state)
	}

	// Buying 1 pack (+500 credits) leaves balance negative (< 0) -> MUST STAY BLOCKED!
	if r := h.Op(tokA, "billing.buy", map[string]any{}, "buy-1"); r.Status != 200 {
		t.Fatalf("buy 1: %d %+v", r.Status, r)
	}
	got = h.MustOp(tokA, "billing.get", map[string]any{})
	state = got["state"].(map[string]any)
	if int64(num(state["balance"])) >= 0 || state["blocked"] != true || num(state["available"]) != 0 {
		t.Fatalf("account still negative must remain blocked: %+v", state)
	}
	if appRecord(t, h, appA).GetString("desired_state") != "stopped" {
		t.Fatalf("app must remain stopped while balance <= 0")
	}
	wantError(t, h.Op(tokA, "app.set", map[string]any{"app": appA, "desired_state": "running"}), 409, "credits_required")

	// Admin credits.accounts sorting puts blocked / lowest balance / highest S3 spend first.
	for _, sortKey := range []string{"balance_asc", "blocked", "s3_30d"} {
		list := h.MustOp(owner, "billing.accounts", map[string]any{"sort": sortKey})
		accs := list["accounts"].([]any)
		if len(accs) < 2 {
			t.Fatalf("expected >= 2 accounts for sort %s", sortKey)
		}
		first := accs[0].(map[string]any)
		if first["id"] != userA.Id || first["blocked"] != true {
			t.Fatalf("sort=%s: expected blocked debtor %s first, got %+v", sortKey, userA.Id, first)
		}
	}

	// Buying a second pack (+500 credits) brings balance strictly > 0 -> UNBLOCKS and resumes app!
	if r := h.Op(tokA, "billing.buy", map[string]any{}, "buy-2"); r.Status != 200 {
		t.Fatalf("buy 2: %d %+v", r.Status, r)
	}
	got = h.MustOp(tokA, "billing.get", map[string]any{})
	state = got["state"].(map[string]any)
	if int64(num(state["balance"])) <= 0 || state["blocked"] == true || int64(num(state["available"])) <= 500_000_000 {
		t.Fatalf("expected unblocked positive state, got %+v", state)
	}
	if appRecord(t, h, appA).GetString("desired_state") != "running" {
		t.Fatalf("expected app resumed after balance returned > 0")
	}
}

func TestLiveS3InRAMEstimatorThrottleAndReset(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{Usage: true})
	owner := h.Token(h.Owner())
	_, tokA := h.User("live-a@example.test", "developer")
	n1, _, tokN1 := h.Node("node-live", hostA)
	appA := deployedApp(t, h, tokA, "live-app", 1)
	h.MustOp(owner, "placement.set", map[string]any{"app": appA, "node": n1})
	nib := appRecord(t, h, appA).GetString("nib_app_id")
	dep := nib + "-dep-" + appRecord(t, h, appA).GetString("deployment_seq")

	var mu sync.Mutex
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	dropserver.SetAgentClock(h.App, func() time.Time { mu.Lock(); defer mu.Unlock(); return now })
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	sendUsage := func(seq, reads, writes, lists, out int64) {
		t.Helper()
		r := appReport(nib, dep, "running")
		r["usage"] = map[string]any{
			"deploymentId": dep,
			"seq":          seq,
			"counters": map[string]any{
				"readRequests": reads, "writeRequests": writes, "listRequests": lists,
				"deleteRequests": 0, "rejectedRequests": 0, "bytesIn": 0, "bytesOut": out,
			},
		}
		if s, body := report(t, h, tokN1, reportOf(hostA, r)); s != 200 {
			t.Fatalf("report %d: %s", s, body)
		}
	}

	// First report publishes immediately in RAM (1 GiB egress).
	sendUsage(1, 10, 5, 0, usage.GB)
	got := h.MustOp(tokA, "billing.get", map[string]any{})
	firstEst := int64(num(got["state"].(map[string]any)["live_s3_today"]))
	if firstEst <= 0 {
		t.Fatalf("expected non-zero live S3 estimate, got %+v", got["state"])
	}

	// 2 minutes later: more egress arrives, but published snapshot stays throttled (calm UI) and writes 0 node_reports.
	writes := countWrites(h)
	advance(2 * time.Minute)
	sendUsage(2, 20, 10, 0, 3*usage.GB)
	if w := writes.take(); w["node_reports"] != 0 {
		t.Fatalf("expected zero SQLite writes during throttle window, got %v", w)
	}
	got2 := h.MustOp(tokA, "billing.get", map[string]any{})
	if secondEst := int64(num(got2["state"].(map[string]any)["live_s3_today"])); secondEst != firstEst {
		t.Fatalf("expected throttled estimate %d, got %d", firstEst, secondEst)
	}

	// 15 minutes later: published snapshot refreshes to include the 3 GiB egress.
	advance(15 * time.Minute)
	sendUsage(3, 25, 10, 0, 3*usage.GB)
	got3 := h.MustOp(tokA, "billing.get", map[string]any{})
	refreshedEst := int64(num(got3["state"].(map[string]any)["live_s3_today"]))
	if refreshedEst <= firstEst*2 {
		t.Fatalf("expected refreshed estimate > 2x first (%d), got %d", firstEst, refreshedEst)
	}

	// usage.get exposes both credit_estimate and live_today.
	u := h.MustOp(tokA, "usage.get", map[string]any{"app": appA})
	liveToday, ok := u["live_today"].(map[string]any)
	if !ok || int64(num(liveToday["bytes_out"])) != 3*usage.GB || int64(num(liveToday["estimated_microcredits"])) != refreshedEst {
		t.Fatalf("unexpected usage.get live_today: %+v", u["live_today"])
	}

	// Next UTC day resets today's live estimate cleanly.
	advance(24 * time.Hour)
	gotNext := h.MustOp(tokA, "billing.get", map[string]any{})
	if gotNext["state"].(map[string]any)["live_s3_today"] != nil && num(gotNext["state"].(map[string]any)["live_s3_today"]) != 0 {
		t.Fatalf("expected next UTC day live estimate reset to 0, got %+v", gotNext["state"])
	}
}
