package dropserver_test

import (
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/usage"
)

func TestPlatformFundedHorizonAndProviderCutover(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{Usage: true})
	account, token := h.User("sponsored@example.test", "developer")
	admin := h.Token(h.Owner())
	id := newApp(t, h, token, "sponsored")
	if r := h.Op(token, "credits.buy", nil, "funding"); r.Status != 200 {
		t.Fatal(r)
	}
	start, _ := time.Parse(time.DateOnly, "2026-01-01")
	params := dbx.Params{"app": id, "owner": account.Id, "start": start.Unix()}
	exec := func(q string) {
		t.Helper()
		if _, err := h.App.DB().NewQuery(q).Bind(params).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO drop_export_enrollment VALUES({:app},{:owner},'2026-01-01')")
	exec(`INSERT INTO drop_offline_grants(id,owner,app,node,deployment,epoch,starts,ends,compute_cap,s3_cap,s3_spent,closed,platform_funded,body)
 VALUES('beta',{:owner},{:app},'n','d','e',{:start},{:start}+86400,0,10000,5000,0,1,
 '{"retentionDays":7,"pricing":{"euro_micros_per_credit":1000,"markup_ppm":1000000,"eur_per_usd_ppm":1000000}}')`)
	hold := func(at time.Time, want int) {
		t.Helper()
		if err := dropserver.ReleasePlatformHoldsForTest(h.App, at); err != nil {
			t.Fatal(err)
		}
		var settled int
		if err := h.App.DB().NewQuery("SELECT settled FROM drop_offline_grants WHERE id='beta'").Row(&settled); err != nil || settled != want {
			t.Fatalf("settled=%d want=%d err=%v", settled, want, err)
		}
	}
	horizon := start.AddDate(0, 0, 8)
	hold(horizon, 0) // An expired, disconnected node can still owe a terminal receipt.
	exec("UPDATE drop_offline_grants SET closed=1 WHERE id='beta'")
	hold(horizon.Add(-time.Second), 0)
	hold(horizon, 1)
	hold(horizon, 1)
	var count int
	if err := h.App.DB().NewQuery("SELECT count(*) FROM drop_credit_ledger WHERE kind='s3'").Row(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	t.Setenv("DROP_USAGE_EXPORT_START_DAY", "2025-12-01") // Even a backdated setting cannot issue a retrospective debit.
	d := usage.DailyExports{Bucket: "crew-replica-fixture", Day: "2026-01-01", LensRevision: 1, CURRevision: 1, Lens: []usage.PrefixTraffic{{Prefix: "d-" + id}}, CUR: []usage.PrefixCost{{Prefix: "d-" + id, Storage: 500, Tier1: 200}}}
	h.MustOp(admin, "usage.import_daily", d)
	in := map[string]any{"app": id, "day": d.Day, "final_lens_revision": 1, "final_cur_revision": 1}
	if r := h.Op(admin, "usage.settle_daily", in); r.Status != 400 {
		t.Fatal(r)
	}
	// A provider-funded grant on the following day can cover requests.
	// Storage in this same report includes prepaid beta versions and is waived.
	exec(`INSERT INTO drop_offline_grants(id,owner,app,node,deployment,epoch,starts,ends,compute_cap,s3_cap,s3_spent,closed,body)
 SELECT 'paid',owner,app,node,deployment,epoch,starts+86400,ends+86400,0,5000,5000,1,body FROM drop_offline_grants WHERE id='beta'`)
	d.Day = "2026-01-02"
	in["day"] = d.Day
	h.MustOp(admin, "usage.import_daily", d)
	out := h.MustOp(admin, "usage.settle_daily", in)
	if num(out["charged_microcredits"]) != 200 || num(out["delta_microcredits"]) != 200 {
		t.Fatal(out)
	}
	if out = h.MustOp(admin, "usage.settle_daily", in); num(out["delta_microcredits"]) != 0 {
		t.Fatal(out)
	}
	var beta, paid int
	if err := h.App.DB().NewQuery("SELECT (SELECT s3_charged FROM drop_offline_grants WHERE id='beta'),(SELECT s3_charged FROM drop_offline_grants WHERE id='paid')").Row(&beta, &paid); err != nil || beta != 0 || paid != 200 {
		t.Fatal(beta, paid, err)
	}
}
