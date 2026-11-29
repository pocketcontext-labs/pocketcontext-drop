package dropserver_test

import (
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/usage"
)

func TestDailyExportRevisions(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{Usage: true})
	admin := h.Token(h.Owner())
	_, user := h.User("daily@example.test", "developer")
	d := usage.DailyExports{Bucket: "crew-replica-fixture", Day: "2026-01-01", LensRevision: 1, CURRevision: 2, BucketDownloaded: 10, EgressNanoUSD: 100,
		Lens: []usage.PrefixTraffic{{Prefix: "first", Downloaded: 3}, {Prefix: "second", Downloaded: 2}},
		CUR:  []usage.PrefixCost{{Prefix: "first", Storage: 10}, {Prefix: "third", Tier2: 15}}}
	const op = "usage.import_daily"
	wantError(t, h.Op(user, op, d), 403, "forbidden")
	if h.MustOp(admin, op, d)["changed"] != true {
		t.Fatal("first import")
	}
	partial := map[string]any{"day": d.Day, "bucket": d.Bucket, "lens_revision": 2, "cur_revision": 2, "bucket_downloaded": 0, "eligible_egress_nanousd": 0, "lens": []any{map[string]any{"prefix": "first", "uploaded": 0}}, "cur": []any{}}
	if h.Op(admin, op, partial).Status != 400 {
		t.Fatal("missing downloaded metric accepted as zero")
	}
	d.Lens[0], d.Lens[1] = d.Lens[1], d.Lens[0]
	if h.MustOp(admin, op, d)["changed"] != false {
		t.Fatal("reordered replay")
	}
	d.EgressNanoUSD = 110
	if h.Op(admin, op, d).Status < 400 {
		t.Fatal("reused revision")
	}
	d.CURRevision++
	out := h.MustOp(admin, op, d)
	if num(out["unattributed_egress_nanousd"]) != 55 {
		t.Fatal(out)
	}
	var e, a, b int
	if err := h.App.DB().NewQuery("SELECT egress_nanousd,has_cur,has_lens FROM drop_daily_prefix_costs WHERE prefix='second'").Row(&e, &a, &b); err != nil || e != 22 || a != 0 || b != 1 {
		t.Fatal(err, e, a, b)
	}
	d.LensRevision++
	d.CURRevision--
	if h.Op(admin, op, d).Status < 400 {
		t.Fatal("stale mixed revision")
	}
	d.CURRevision++
	d.CUR = nil
	if h.Op(admin, op, d).Status < 400 {
		t.Fatal("absent CUR")
	}
}

func TestDailySettlementRetainsCollateralAndRevises(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{Usage: true})
	account, token := h.User("retention@example.test", "developer")
	admin := h.Token(h.Owner())
	app := newApp(t, h, token, "retention")
	if r := h.Op(token, "credits.buy", nil, "retention-test"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	const first = "2026-01-01"
	t.Setenv("DROP_USAGE_EXPORT_START_DAY", first)
	exec := func(q string) {
		t.Helper()
		_, err := h.App.DB().NewQuery(q).Bind(dbx.Params{"app": app, "o": account.Id}).Execute()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO drop_export_enrollment VALUES({:app},{:o},'2026-01-01')")
	exec(`INSERT INTO drop_offline_grants(id,owner,app,node,deployment,epoch,starts,ends,compute_cap,s3_cap,closed,body)
 VALUES('fixture',{:o},{:app},'n','d','e',unixepoch('2026-01-01'),unixepoch('2026-01-02'),0,10000,0,
 '{"retentionDays":1,"pricing":{"euro_micros_per_credit":1000,"markup_ppm":1000000,"eur_per_usd_ppm":1000000}}')`)
	d := usage.DailyExports{Bucket: "crew-replica-fixture", Day: first, LensRevision: 1, CURRevision: 1, Lens: []usage.PrefixTraffic{{Prefix: "d-" + app}}, CUR: []usage.PrefixCost{{Prefix: "d-" + app, Storage: 500}}}
	h.MustOp(admin, "usage.import_daily", d)
	in := map[string]any{"app": app, "day": first, "final_lens_revision": 1, "final_cur_revision": 1}
	settle := func(want int) {
		t.Helper()
		out := h.MustOp(admin, "usage.settle_daily", in)
		if num(out["delta_microcredits"]) != want {
			t.Fatal(out)
		}
	}
	if h.Op(admin, "usage.settle_daily", in).Status != 400 {
		t.Fatal("open grant accepted")
	}
	exec("UPDATE drop_offline_grants SET closed=1,s3_spent=5000")
	exec("INSERT INTO drop_export_legacy_days VALUES({:app},'2026-01-01')")
	if h.Op(admin, "usage.settle_daily", in).Status != 400 {
		t.Fatal("mixed accounting accepted")
	}
	exec("DELETE FROM drop_export_legacy_days")
	settle(500)
	settle(0)
	check := func(wantSettled, wantCharge int) {
		t.Helper()
		var settled, charged int
		err := h.App.DB().NewQuery("SELECT settled,s3_charged FROM drop_offline_grants").Row(&settled, &charged)
		if err != nil || settled != wantSettled || charged != wantCharge {
			t.Fatal(err, settled, charged)
		}
	}
	check(0, 500)
	if got := num(h.MustOp(token, "credits.get", nil)["state"].(map[string]any)["reserved"]); got != 4500 {
		t.Fatalf("held %d, want 4500", got)
	}
	exec("DELETE FROM apps WHERE id={:app}")
	d.Day = "2026-01-02"
	d.CUR[0].Storage = 600
	d.CUR[0].Tier1 = 100000
	h.MustOp(admin, "usage.import_daily", d)
	in["day"] = d.Day
	settle(600)
	check(1, 1100)
	d.CURRevision = 2
	d.CUR[0].Storage = 300
	h.MustOp(admin, "usage.import_daily", d)
	if h.Op(admin, "usage.settle_daily", in).Status != 400 {
		t.Fatal("obsolete revision accepted")
	}
	in["final_cur_revision"] = 2
	settle(-300)
	settle(0)
	check(1, 800)
	// All remaining cash can have been committed elsewhere after signoff.
	exec(`INSERT INTO drop_offline_grants(id,owner,app,node,deployment,epoch,starts,ends,compute_cap,s3_cap,body)
 SELECT 'other',owner,'other','n','d','e',0,86400,balance,0,'{}' FROM drop_credit_accounts WHERE owner={:o}`)
	d.CURRevision = 3
	d.CUR[0].Storage = 900
	in["final_cur_revision"] = 3
	h.MustOp(admin, "usage.import_daily", d)
	revised := h.MustOp(admin, "usage.settle_daily", in)
	if num(revised["charged_microcredits"]) != 300 || num(revised["shortfall_microcredits"]) != 100600 {
		t.Fatal(revised)
	}
	// A fresh deposit later does not turn an identical replay into a second debit.
	exec("UPDATE drop_offline_grants SET closed=1 WHERE id='other'")
	settle(0)
	d.Day = "2026-01-03"
	in["day"] = d.Day
	h.MustOp(admin, "usage.import_daily", d)
	if out := h.MustOp(admin, "usage.settle_daily", in); out["status"] != "no_funded_grant" || num(out["charged_microcredits"]) != 0 {
		t.Fatal(out)
	}

}

func TestLateLegacyUsageRefundsSignedOffExportOnce(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{Usage: true})
	acct, token := h.User("late@example.test", "developer")
	admin := h.Token(h.Owner())
	app := newApp(t, h, token, "late")
	if got := h.Op(token, "credits.buy", nil, "late-source"); got.Status != 200 {
		t.Fatal(got.Raw)
	}
	const day = "2026-01-02"
	t.Setenv("DROP_USAGE_EXPORT_START_DAY", day)
	p := dbx.Params{"app": app, "o": acct.Id, "day": day}
	for _, sql := range []string{"INSERT INTO drop_export_enrollment VALUES({:app},{:o},{:day})",
		`INSERT INTO drop_offline_grants(id,owner,app,node,deployment,epoch,starts,ends,compute_cap,s3_cap,s3_spent,closed,body)
 VALUES('fixture',{:o},{:app},'n','d','e',unixepoch({:day}),unixepoch({:day})+86400,0,5000,5000,1,
 '{"retentionDays":0,"pricing":{"euro_micros_per_credit":1000,"markup_ppm":1000000,"eur_per_usd_ppm":1000000}}')`} {
		if _, err := h.App.DB().NewQuery(sql).Bind(p).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	prefix := "d-" + app
	d := usage.DailyExports{Bucket: "crew-replica-fixture", Day: day, LensRevision: 1, CURRevision: 1, Lens: []usage.PrefixTraffic{{Prefix: prefix}}, CUR: []usage.PrefixCost{{Prefix: prefix, Tier1: 500}}}
	h.MustOp(admin, "usage.import_daily", d)
	in := map[string]any{"app": app, "day": day, "final_lens_revision": 1, "final_cur_revision": 1}
	if out := h.MustOp(admin, "usage.settle_daily", in); num(out["charged_microcredits"]) != 500 {
		t.Fatal(out)
	}
	at, _ := time.Parse(time.DateOnly, day)
	for _, object := range []string{"late1", "late2"} {
		h.Usage.PutObject(logKey(time.Now().UTC(), object), []byte(gets(at, prefix, 1, 10)))
		if collected := collect(t, h); collected["failed"] != 0 {
			t.Fatal(collected)
		}
	}
	if got := h.Op(admin, "usage.settle_daily", in); got.Status != 400 {
		t.Fatal(got.Raw)
	}
	var count, total int
	if err := h.App.DB().NewQuery("SELECT count(*),sum(delta) FROM drop_credit_ledger WHERE source LIKE 'daily-s3%'").Row(&count, &total); err != nil || count != 2 || total != 0 {
		t.Fatal(err, count, total)
	}
}
