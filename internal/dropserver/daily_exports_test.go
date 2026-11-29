package dropserver_test

import (
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/usage"
	"testing"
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
