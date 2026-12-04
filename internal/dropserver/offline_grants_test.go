package dropserver_test

import (
	"encoding/json"
	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"strings"
	"testing"
	"time"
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
		if i == 1 {
			body["nibrunner"].(map[string]any)["versions"].(map[string]any)["offlineGrantEpoch"] = strings.Repeat("b", 32)
		}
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
		p := dbx.Params{"app": id, "u": units}
		if _, err := h.App.DB().NewQuery("UPDATE drop_credit_executions SET units={:u} WHERE app={:app}").Bind(p).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	// Node A has already served both generations under the former compute
	// meter. Node B is a first delivery. Neither has enrolled in CUR.
	old, _ := desired(t, h, agentA)
	former := map[string]string{}
	for _, app := range old.Apps {
		former[app.AppID] = app.DeploymentID
	}
	if len(former) != 2 {
		t.Fatal("missing previously served deployments")
	}
	barrier := &fakeBarrier{}
	services := dropserver.Services{AppDomain: droptest.AppDomain, Secrets: h.Secrets, Releases: h.Releases, OfflineRetentionDays: 7, Replica: barrier}
	dropserver.SetServices(h.App, services)
	yesterday := time.Now().UTC().AddDate(0, 0, -1)
	dropserver.SetAgentClock(h.App, func() time.Time { return yesterday })
	d, _ := desired(t, h, agentB)
	if len(d.Apps) != 1 || d.Apps[0].Grant == nil {
		t.Fatalf("missing first node grant: %+v", d.Apps)
	}
	g := d.Apps[0].Grant
	if !d.Apps[0].OfflineBudgeted || g.S3 != 2000000 || g.Compute != 2000000 || g.RetentionDays != 7 {
		t.Fatalf("wrong grant %+v", g)
	}
	var sponsored bool
	if err := h.App.DB().NewQuery("SELECT platform_funded FROM drop_offline_grants WHERE id={:id}").Bind(dbx.Params{"id": g.ID}).Row(&sponsored); err != nil || !sponsored {
		t.Fatalf("provider-independent grant sponsorship %v: %v", sponsored, err)
	}
	// A's missing ledger capability did not prevent B from receiving its
	// four-unit share or redistribute A's two units to B.
	body := reportOf(hostA)
	body["nibrunner"].(map[string]any)["versions"].(map[string]any)["offlineGrantEpoch"] = strings.Repeat("a", 32)
	if s, msg := report(t, h, agentA, body); s != 200 {
		t.Fatalf("capability report %d %v", s, msg)
	}
	d, _ = desired(t, h, agentA)
	if len(d.Apps) != 2 {
		t.Fatal("missing peer placements")
	}
	for _, app := range d.Apps {
		if former[app.AppID] == "" || former[app.AppID] == app.DeploymentID {
			t.Fatal("metered VM kept its unguarded generation")
		}
		if app.Grant == nil || app.Grant.S3 != 500000 || app.Grant.Compute != 500000 {
			t.Fatalf("wrong peer grant %+v", app.Grant)
		}
	}
	// The committed wallet still permits restoring an existing backup. A
	// queued creation must wait for funds outside the node's grant.
	p := dbx.Params{"o": owner.Id, "a": strings.TrimPrefix(g.App, "d-"), "n": b, "d": g.Deployment}
	exec := func(q string) {
		t.Helper()
		if _, err := h.App.DB().NewQuery(q).Bind(p).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO drop_backup_policies VALUES({:a},unixepoch())")
	exec("INSERT INTO drop_backups(id,owner,app,source_app,name,release_sha,multiplier,state,created) VALUES('archive',{:o},{:a},{:a},'fixture','sha',1,'pending',unixepoch())")
	exec("INSERT INTO drop_backup_jobs(id,backup_id,kind,target,node,instance_id,state,created) VALUES('job','archive','create',{:a},{:n},{:d},'pending',unixepoch())")
	checkJobs := func(want int) {
		t.Helper()
		resp := h.Request("GET", dropapi.AgentBackupJobsRoute, agentB, "")
		var jobs dropapi.BackupJobsResult
		if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &jobs) != nil || len(jobs.Jobs) != want {
			t.Fatalf("backup jobs %d: %s", resp.Code, resp.Body.String())
		}
	}
	checkJobs(0)
	exec("UPDATE drop_backup_jobs SET kind='restore' WHERE id='job'")
	checkJobs(1)
	exec("UPDATE drop_backup_jobs SET state='complete' WHERE id='job'")
	receipt := map[string]any{"id": g.ID, "compute": 100, "s3": 200}
	var reply map[string]any
	send := func(agent, host string) int {
		body := reportOf(host)
		epoch := "a"
		if agent == agentB {
			epoch = "b"
		}
		body["nibrunner"].(map[string]any)["versions"].(map[string]any)["offlineGrantEpoch"] = strings.Repeat(epoch, 32)
		body["grantReceipts"] = []map[string]any{receipt}
		var status int
		status, reply = report(t, h, agent, body)
		return status
	}
	if got := send(agentA, hostA); got != 403 {
		t.Fatalf("peer receipt %d", got)
	}
	if send(agentB, hostB) != 200 || send(agentB, hostB) != 200 {
		t.Fatal("receipt failed")
	}
	receipt["closed"] = true
	// During a replica outage the SQL transaction can commit but the
	// agent receives no acknowledgement. Simulate restore of the last
	// replicated open row, then replay the same terminal receipt.
	barrier.set(true)
	if got := send(agentB, hostB); got != 503 || reply["closedGrants"] != nil {
		t.Fatalf("failed sync acknowledged %d %+v", got, reply)
	}
	p["id"] = g.ID
	var committed bool
	if err := h.App.DB().NewQuery("SELECT closed FROM drop_offline_grants WHERE id={:id}").Bind(p).Row(&committed); err != nil || !committed {
		t.Fatalf("closure not locally committed %v %v", committed, err)
	}
	exec("UPDATE drop_offline_grants SET closed=0 WHERE id={:id}")
	services.Replica = nil
	dropserver.SetServices(h.App, services)
	if got := send(agentB, hostB); got != 503 || reply["closedGrants"] != nil {
		t.Fatalf("absent replica acknowledged %d %+v", got, reply)
	}
	services.Replica = barrier
	dropserver.SetServices(h.App, services)
	barrier.set(false)
	barrier.check = func() {
		var durable bool
		if err := h.App.DB().NewQuery("SELECT closed FROM drop_offline_grants WHERE id={:id}").Bind(p).Row(&durable); err != nil || !durable {
			t.Errorf("barrier ran before closure committed: %v", err)
		}
	}
	if send(agentB, hostB) != 200 {
		t.Fatalf("closure failed %+v", reply)
	}
	ack, ok := reply["closedGrants"].([]any)
	if !ok || len(ack) != 1 || ack[0] != g.ID {
		t.Fatalf("missing durable ack %+v", reply)
	}
	barrier.check = nil
	var consumed int64
	if err := h.App.DB().NewQuery("SELECT -sum(delta) FROM drop_credit_ledger WHERE kind='compute' AND owner={:o}").Bind(dbx.Params{"o": owner.Id}).Row(&consumed); err != nil || consumed != 100 {
		t.Fatalf("compute debit %d %v", consumed, err)
	}
	// Only the four-unit node has closed yesterday's authority. The other
	// two one-unit apps keep their share in the denominator while offline.
	tomorrow := time.Unix(g.Ends+60, 0).UTC()
	dropserver.SetAgentClock(h.App, func() time.Time { return tomorrow })
	rolled, _ := desired(t, h, agentB)
	if len(rolled.Apps) != 1 || rolled.Apps[0].Grant == nil {
		t.Fatal("missing new day grant")
	}
	next := rolled.Apps[0].Grant
	// With the two other grants held and 100 compute already paid, even
	// releasing all closed S3 collateral would leave under four million.
	if next.Starts != g.Ends || next.Compute+next.S3 > 2666667 || next.Compute+next.S3 == 0 {
		t.Fatalf("first reporter took peers' rollover funding: %+v", next)
	}
	// Even a valid move fence cannot transfer the source's open budget.
	dropserver.SetAgentClock(h.App, time.Now)
	bare := strings.TrimPrefix(g.App, "d-")
	h.MustOp(admin, "placement.set", map[string]any{"app": bare, "node": a})
	finishMove(t, h, agentB, hostB, bare)
	waiting, _ := desired(t, h, agentA)
	findMoved := func(d dropapi.Desired) *dropapi.DesiredApp {
		for _, app := range d.Apps {
			if app.AppID == g.App {
				return &app
			}
		}
		return nil
	}
	moved := findMoved(waiting)
	if moved == nil || moved.DesiredState != "stopped" || moved.Grant != nil {
		t.Fatalf("target received spending authority before source closure: %+v", moved)
	}
	receipt = map[string]any{"id": next.ID, "compute": 0, "s3": 0, "closed": true}
	if send(agentB, hostB) != 200 {
		t.Fatal("source could not close its grant after the fence")
	}
	resumed, _ := desired(t, h, agentA)
	moved = findMoved(resumed)
	if moved == nil || moved.Grant == nil || moved.Grant.ID == next.ID || moved.Grant.Node != a {
		t.Fatalf("target did not receive independent spending authority: %+v", moved)
	}
}

func TestGrantClosureSettlesDeferredPendingComputeForNewApps(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	owner, token := h.User("pending-grant@example.test", "developer")
	admin := h.Token(h.Owner())
	if r := h.Op(admin, "credits.adjust", map[string]any{"account": owner.Id, "microcredits": 6000000}, "pending-grant-fixture"); r.Status != 200 {
		t.Fatal(r)
	}
	nodeID, _, agentToken := h.Node("grant-pending", hostA)
	body := reportOf(hostA)
	body["nibrunner"].(map[string]any)["versions"].(map[string]any)["offlineGrantEpoch"] = strings.Repeat("c", 32)
	if status, msg := report(t, h, agentToken, body); status != 200 {
		t.Fatalf("report %d %v", status, msg)
	}
	barrier := &fakeBarrier{}
	dropserver.SetServices(h.App, dropserver.Services{
		AppDomain:            droptest.AppDomain,
		Secrets:              h.Secrets,
		Releases:             h.Releases,
		OfflineRetentionDays: 7,
		Replica:              barrier,
	})

	app1 := deployedApp(t, h, token, "pending-first", 1)
	h.MustOp(admin, "placement.set", map[string]any{"app": app1, "node": nodeID})
	d1, _ := desired(t, h, agentToken)
	if len(d1.Apps) != 1 || d1.Apps[0].Grant == nil {
		t.Fatalf("expected grant for app1, got %+v", d1.Apps)
	}
	g1 := d1.Apps[0].Grant

	// Simulate a straggler metered compute interval deferred while g1 reserved 100% of the wallet.
	if _, err := h.App.DB().NewQuery(
		"INSERT INTO drop_credit_pending_compute(source,owner,app,at,seconds,units) VALUES('straggler',{:o},{:a},unixepoch(),35,2)",
	).Bind(dbx.Params{"o": owner.Id, "a": app1}).Execute(); err != nil {
		t.Fatal(err)
	}

	// Archive app1 and close g1 via receipt; pending compute must settle automatically.
	h.MustOp(token, "app.archive", map[string]any{"app": app1})
	closeBody := reportOf(hostA)
	closeBody["nibrunner"].(map[string]any)["versions"].(map[string]any)["offlineGrantEpoch"] = strings.Repeat("c", 32)
	closeBody["grantReceipts"] = []map[string]any{{"id": g1.ID, "compute": 100, "s3": 200, "closed": true}}
	if status, msg := report(t, h, agentToken, closeBody); status != 200 {
		t.Fatalf("close receipt %d %v", status, msg)
	}
	var remaining int64
	if err := h.App.DB().NewQuery("SELECT COALESCE(SUM(seconds),0) FROM drop_credit_pending_compute WHERE owner={:o}").Bind(dbx.Params{"o": owner.Id}).Row(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("expected deferred pending compute to settle on grant closure, remaining=%d", remaining)
	}

	// Also verify a pre-existing deferred row settles inside issueOwnerGrants when a new app is created.
	if _, err := h.App.DB().NewQuery(
		"INSERT INTO drop_credit_pending_compute(source,owner,app,at,seconds,units) VALUES('preexisting',{:o},{:a},unixepoch(),20,2)",
	).Bind(dbx.Params{"o": owner.Id, "a": app1}).Execute(); err != nil {
		t.Fatal(err)
	}
	app2 := deployedApp(t, h, token, "pending-second", 2)
	h.MustOp(admin, "placement.set", map[string]any{"app": app2, "node": nodeID})
	d2, _ := desired(t, h, agentToken)
	if len(d2.Apps) != 1 || d2.Apps[0].Grant == nil || d2.Apps[0].Grant.S3 <= 0 {
		t.Fatalf("expected app2 to receive S3 offline grant after settling pending compute, got %+v", d2.Apps)
	}
}
