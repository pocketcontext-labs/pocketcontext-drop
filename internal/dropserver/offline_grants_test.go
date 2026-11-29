package dropserver_test

import (
	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"strings"
	"testing"
)

func TestDistributedGrantDeliveryAndCumulativeReceipts(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	owner, token := h.User("grant@example.test", "developer")
	admin := h.Token(h.Owner())
	if r := h.Op(admin, "credits.adjust", map[string]any{"account": owner.Id, "microcredits": 6000000}, "grant-fixture"); r.Status != 200 {
		t.Fatal(r)
	}
	a, _, agentA := h.Node("grant-a", hostA)
	b, _, agentB := h.Node("grant-b", hostB)
	for i, x := range []struct{ token, host string }{{agentA, hostA}, {agentB, hostB}} {
		body := reportOf(x.host)
		body["nibrunner"].(map[string]any)["versions"].(map[string]any)["offlineGrantEpoch"] = strings.Repeat(string(rune('a'+i)), 32)
		if status, msg := report(t, h, x.token, body); status != 200 {
			t.Fatalf("report %d %v", status, msg)
		}
	}
	for i, name := range []string{"grant-one", "grant-two", "grant-four"} {
		id := deployedApp(t, h, token, name, byte(i))
		destination := a
		units := 1
		if i == 2 {
			destination = b
			units = 4
		}
		h.MustOp(admin, "placement.set", map[string]any{"app": id, "node": destination})
		p := dbx.Params{"app": id, "o": owner.Id, "u": units}
		if _, err := h.App.DB().NewQuery("INSERT INTO drop_export_enrollment VALUES({:app},{:o},'2020-01-01')").Bind(p).Execute(); err != nil {
			t.Fatal(err)
		}
		if _, err := h.App.DB().NewQuery("UPDATE drop_credit_executions SET units={:u} WHERE app={:app}").Bind(p).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	dropserver.SetServices(h.App, dropserver.Services{AppDomain: droptest.AppDomain, Secrets: h.Secrets, Releases: h.Releases, OfflineRetentionDays: 7})
	d, _ := desired(t, h, agentB)
	if len(d.Apps) != 1 || d.Apps[0].Grant == nil {
		t.Fatalf("missing first node grant: %+v", d.Apps)
	}
	g := d.Apps[0].Grant
	if !d.Apps[0].OfflineBudgeted || g.S3 != 2000000 || g.Compute != 2000000 || g.RetentionDays != 7 {
		t.Fatalf("wrong grant %+v", g)
	}
	d, _ = desired(t, h, agentA)
	if len(d.Apps) != 2 {
		t.Fatal("missing peer placements")
	}
	for _, app := range d.Apps {
		if app.Grant == nil || app.Grant.S3 != 500000 || app.Grant.Compute != 500000 {
			t.Fatalf("wrong peer grant %+v", app.Grant)
		}
	}
	receipt := map[string]any{"id": g.ID, "compute": 100, "s3": 200}
	send := func(agent, host string) int {
		body := reportOf(host)
		body["grantReceipts"] = []map[string]any{receipt}
		status, _ := report(t, h, agent, body)
		return status
	}
	if got := send(agentA, hostA); got != 403 {
		t.Fatalf("peer receipt %d", got)
	}
	if send(agentB, hostB) != 200 || send(agentB, hostB) != 200 {
		t.Fatal("receipt failed")
	}
	receipt["closed"] = true
	if send(agentB, hostB) != 200 {
		t.Fatal("closure failed")
	}
	var consumed int64
	if err := h.App.DB().NewQuery("SELECT -sum(delta) FROM drop_credit_ledger WHERE kind='compute' AND owner={:o}").Bind(dbx.Params{"o": owner.Id}).Row(&consumed); err != nil || consumed != 100 {
		t.Fatalf("compute debit %d %v", consumed, err)
	}
}
