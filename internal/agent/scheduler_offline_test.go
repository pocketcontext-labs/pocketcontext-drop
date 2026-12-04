package agent

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/leakscan"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/nodescheduler"
)

// TestNodeCronSurvivesControlPlaneOutageAndAgentRestart proves the core
// non-SPOF invariant:
//  1. A schedule synced from the control plane is persisted in scheduler.db.
//  2. The control plane is completely shut down.
//  3. A brand-new Agent.Run starts while the control plane is unreachable
//     (blocking in signIn) — yet its local cron scheduler starts BEFORE signIn,
//     fires the due cron webhook directly against the local guest socket, and
//     buffers the CronReceipt in scheduler.db.
//  4. When the control plane returns, the agent reconciles and flushes the
//     buffered CronReceipt on POST /api/drop/agent/report, clearing local state.
//  5. No secrets or node credentials leak into state.json or scheduler.db.
func TestNodeCronSurvivesControlPlaneOutageAndAgentRestart(t *testing.T) {
	e := newEnv(t)

	const appID = "d-aaaaaaaaaaaaaaa"
	const depID = "d-aaaaaaaaaaaaaaa-dep-1"
	const schedID = "sched0000000099"

	// Fake NibRunner guest-control socket.
	sock := filepath.Join(e.dir, "guest-connections.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	e.cfg.GuestControlSocket = sock

	cronHit := make(chan string, 4)
	guestSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantPath := fmt.Sprintf("/v1/apps/%s/deployments/%s/control/cron", appID, depID)
		if r.URL.Path != wantPath {
			http.Error(w, "wrong path", http.StatusNotFound)
			return
		}
		cronHit <- r.Header.Get("X-Drop-Delivery-Id")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})}
	go func() { _ = guestSrv.Serve(ln) }()
	defer guestSrv.Close()

	// Step 1: Online control plane syncs app + secret + cron schedule into scheduler.db.
	rel := e.release("cron-offline-v1")
	sec := e.secret(appID, "API_KEY", testSentinel)
	app := testApp(appID, 1, rel, sec)
	app.Schedules = []dropapi.DesiredSchedule{{
		ID:         schedID,
		Name:       "offline-heartbeat",
		CronExpr:   "* * * * *",
		Timezone:   "UTC",
		JobName:    "ping",
		ParamsJSON: `{"offline":true}`,
		TimeoutSec: 30,
	}}
	e.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{app} })

	stores := Stores{Blobs: e.stores.Blobs, Secrets: e.stores.Secrets}
	t0 := time.Date(2026, 12, 4, 12, 0, 10, 0, time.UTC)

	a1 := New(e.cfg, testSecret, "0.22.0", stores, e.logf)
	a1.hostID = testHostID
	a1.now = func() time.Time { return t0 }
	a1.stager = &Stager{Dir: e.cfg.Artifacts, Blobs: stores.Blobs, Cache: map[string]ArtifactInfo{}}
	a1.schedStore, err = nodescheduler.Open(e.cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := a1.signIn(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := a1.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := a1.schedStore.Close(); err != nil {
		t.Fatal(err)
	}

	// Step 2: Shut down the control plane completely!
	e.server.close()

	// Step 3: Start a brand-new Agent.Run pointing at the dead control plane,
	// with clock advanced past 12:01:00. signIn will fail and retry, yet the
	// local cron scheduler started BEFORE signIn must fire the webhook!
	t1 := time.Date(2026, 12, 4, 12, 1, 5, 0, time.UTC)
	var clockMu sync.Mutex
	curTime := t1
	a2 := New(e.cfg, testSecret, "0.22.0", stores, e.logf)
	a2.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}

	runCtx, cancelRun := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- a2.Run(runCtx)
	}()

	var deliveryID string
	select {
	case deliveryID = <-cronHit:
	case <-time.After(5 * time.Second):
		cancelRun()
		<-runDone
		t.Fatal("local cron did not fire while control plane was down")
	}
	if deliveryID == "" {
		t.Fatal("empty delivery ID")
	}

	// Wait for receipt commit in scheduler.db, then stop the offline agent.
	eventually(t, "offline receipt persisted", func() bool {
		st, err := nodescheduler.Open(e.cfg.StateDir)
		if err != nil {
			return false
		}
		defer st.Close()
		p, err := st.PendingReceipts(10)
		return err == nil && len(p) == 1
	})
	cancelRun()
	if err := <-runDone; err != nil {
		t.Fatalf("offline Agent.Run returned error: %v", err)
	}

	// Step 4: Control plane comes back -> agent reports buffered receipt and clears it on ack!
	srv2 := newFakeServer(t)
	srv2.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{app} })
	cfg2 := e.cfg
	cfg2.Server = srv2.srv.URL

	a3 := New(cfg2, testSecret, "0.22.0", stores, e.logf)
	a3.hostID = testHostID
	a3.now = func() time.Time { return t1.Add(10 * time.Second) }
	a3.schedStore, err = nodescheduler.Open(cfg2.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer a3.schedStore.Close()
	if err := a3.signIn(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := a3.report(context.Background()); err != nil {
		t.Fatal(err)
	}

	gotRep := srv2.lastReport(t)
	if len(gotRep.CronReceipts) != 1 || gotRep.CronReceipts[0].ID != deliveryID || !gotRep.CronReceipts[0].Success {
		t.Fatalf("report CronReceipts = %+v, want success for %q", gotRep.CronReceipts, deliveryID)
	}
	if gotRep.Nibrunner == nil || gotRep.Nibrunner.Versions[dropapi.NodeSchedulerCapability] != true {
		t.Fatalf("expected nodeScheduler capability in report, got %+v", gotRep.Nibrunner)
	}
	remaining, err := a3.schedStore.PendingReceipts(10)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("expected 0 pending receipts after ack, got %+v (%v)", remaining, err)
	}

	// Step 5: Verify no secrets or node password leaked into stateDir (state.json + scheduler.db) or logs.
	leakscan.Require(t, []leakscan.Sentinel{
		{Label: "node-secret", Value: testSecret},
		{Label: "app-secret", Value: testSentinel},
	}, leakscan.Path(cfg2.StateDir), leakscan.Text("logs", e.logs()), leakscan.Text("reports", srv2.allReports()))
}

func TestReportNeverAttachesHostUsageToTombstones(t *testing.T) {
	e := newEnv(t)
	const appID = "d-aaaaaaaaaaaaaaa"
	const depID = "d-aaaaaaaaaaaaaaa-dep-1"

	// Simulate an agent restarted before its first pull (intents empty) with an
	// existing desired.json and host-services-usage.json on disk.
	e.writeDesired([]byte(fmt.Sprintf(`{"hostId":%q,"revision":"drop-1-000000000000","instances":[{"appId":%q,"deploymentId":%q,"desiredState":"on-request"}],"volumes":[],"checkpoints":[],"exports":[]}`, testHostID, appID, depID)))
	e.writeReported([]map[string]any{{"appId": appID, "deploymentId": depID, "state": "idle"}})
	usageJSON := fmt.Sprintf(`{"schema":"drop.host-services-usage/v1","apps":[{"deploymentId":%q,"seq":5,"counters":{"readRequests":1}}]}`, depID)
	if err := os.MkdirAll(e.cfg.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.cfg.StateDir, HostServicesUsageFile), []byte(usageJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	stores := Stores{Blobs: e.stores.Blobs, Secrets: e.stores.Secrets}
	a := New(e.cfg, testSecret, "0.22.0", stores, e.logf)
	a.hostID = testHostID
	if err := a.signIn(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := a.report(context.Background()); err != nil {
		t.Fatal(err)
	}
	rep := e.server.lastReport(t)
	if len(rep.Apps) != 1 || !rep.Apps[0].Tombstone {
		t.Fatalf("expected 1 tombstone app before first pull, got %+v", rep.Apps)
	}
	if rep.Apps[0].Usage != nil {
		t.Fatalf("tombstone entry must never carry Usage, got %+v", rep.Apps[0].Usage)
	}
}
