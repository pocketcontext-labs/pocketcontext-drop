package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/hostservices"
)

// moveEnv drives one agent by hand (cycle and report) on a node with host
// services, so each step sees exactly the reported.json the test wrote.
type moveEnv struct {
	*env
	a   *Agent
	ctx context.Context
}

func newMoveEnv(t *testing.T) *moveEnv {
	t.Helper()
	e := newEnv(t)
	e.cfg.HostServices = true
	a := New(e.cfg, testSecret, "0.0.0-test", Stores{e.stores.Blobs, e.stores.Secrets}, e.logf)
	a.hostID = testHostID
	a.state = State{Artifacts: map[string]ArtifactInfo{}}
	a.stager = &Stager{Dir: e.cfg.Artifacts, Blobs: e.stores.Blobs, Cache: a.state.Artifacts}
	m := &moveEnv{env: e, a: a, ctx: context.Background()}
	if err := a.client.Login(m.ctx); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *moveEnv) crew(id string, dep int) dropapi.DesiredApp {
	app := testApp(id, dep, m.release("move"))
	app.ManagedCrew, app.CrewOwnerEmail, app.CrewReplicaBucket, app.AWSRegion = true, "owner@example.test", hsBucket, "eu-north-1"
	return app
}

func (m *moveEnv) cycle() {
	m.t.Helper()
	if err := m.a.cycle(m.ctx); err != nil {
		m.t.Fatal(err)
	}
}

func (m *moveEnv) report() {
	m.t.Helper()
	if err := m.a.report(m.ctx); err != nil {
		m.t.Fatal(err)
	}
}

// entries lists host-services.json as appId/deploymentId pairs.
func (m *moveEnv) entries() []string {
	m.t.Helper()
	raw, err := os.ReadFile(filepath.Join(m.cfg.StateDir, HostServicesAppsFile))
	if os.IsNotExist(err) {
		return nil
	}
	var f hostservices.AppsFile
	if err != nil || json.Unmarshal(raw, &f) != nil {
		m.t.Fatalf("apps file: %v %s", err, raw)
	}
	out := []string{}
	for _, e := range f.Apps {
		out = append(out, e.DeploymentID)
	}
	return out
}

func (m *moveEnv) wantEntries(step string, want ...string) {
	m.t.Helper()
	if got := m.entries(); !slices.Equal(got, want) && !(len(got) == 0 && len(want) == 0) {
		m.t.Fatalf("%s: host-services.json %v, want %v", step, got, want)
	}
}

func (m *moveEnv) fence(appID string) *dropapi.Fence {
	m.t.Helper()
	for _, r := range m.server.lastReport(m.t).Apps {
		if r.AppID == appID {
			return r.Fence
		}
	}
	m.t.Fatalf("no report for %s", appID)
	return nil
}

func instance(appID, dep, state string, hook ...string) map[string]any {
	i := map[string]any{"appId": appID, "deploymentId": dep, "state": state}
	if len(hook) == 2 {
		i["lastHook"] = map[string]any{"event": hook[0], "outcome": hook[1], "time": time.Now().UTC().Format(time.RFC3339Nano), "durationMs": 120}
	}
	return i
}

func TestHandoffKeepsS3UntilTheVMStopsThenFences(t *testing.T) {
	m := newMoveEnv(t)
	crew := m.crew(appA, 3)
	m.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{crew} })
	m.writeReported([]map[string]any{instance(appA, crew.DeploymentID, "running")})
	m.cycle()
	m.wantEntries("running", crew.DeploymentID)
	if f := m.fence(appA); f != nil {
		t.Fatalf("fence while running: %+v", f)
	}

	// The control plane hands the app off: stopped with handoff 7. NibRunner
	// has not accepted the new desired.json yet, then reports the VM stopping
	// (terminate hook running): S3 stays, no fence.
	crew.DesiredState, crew.Handoff = "stopped", 7
	m.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{crew} })
	m.cycle()
	if !json.Valid(m.readDesired()) || parse(t, m.readDesired()).Instances[0].DesiredState != "stopped" {
		t.Fatalf("desired.json not stopped: %s", m.readDesired())
	}
	m.wantEntries("stopped, not yet accepted", crew.DeploymentID)
	if f := m.fence(appA); f != nil {
		t.Fatalf("fence before nibrunner accepted: %+v", f)
	}
	m.writeReported([]map[string]any{instance(appA, crew.DeploymentID, "stopping")})
	m.report()
	m.wantEntries("stopping", crew.DeploymentID)
	if f := m.fence(appA); f != nil {
		t.Fatalf("fence while stopping: %+v", f)
	}
	if p := m.server.lastReport(t).Apps[0].Phase; p != "stopped" {
		t.Fatalf("stopping still reports phase stopped, got %s", p)
	}

	// The VM is down after an ok terminate hook: S3 is cut, then fenced on
	// every report while the handoff stays.
	m.writeReported([]map[string]any{instance(appA, crew.DeploymentID, "stopped", "terminate", "ok")})
	m.report()
	m.wantEntries("stopped")
	if f := m.fence(appA); f == nil || f.Seq != 7 || f.HookOutcome != "ok" {
		t.Fatalf("fence %+v", f)
	}
	m.report()
	if f := m.fence(appA); f == nil || f.Seq != 7 {
		t.Fatalf("fence not repeated: %+v", f)
	}

	// A new handoff seq replaces the old one at once; the old seq is never
	// reported again.
	crew.Handoff = 8
	m.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{crew} })
	before := len(m.server.reports)
	m.cycle()
	m.report()
	for _, raw := range m.server.reports[before:] {
		var r dropapi.Report
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		if f := r.Apps[0].Fence; f == nil || f.Seq != 8 || f.HookOutcome != "ok" {
			t.Fatalf("after handoff 8: %+v", f)
		}
	}

	// Started again without a handoff: no fence, S3 granted again.
	crew.DesiredState, crew.Handoff = "on-request", 0
	m.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{crew} })
	m.cycle()
	m.wantEntries("restarted", crew.DeploymentID)
	if f := m.fence(appA); f != nil {
		t.Fatalf("fence without handoff: %+v", f)
	}
}

func TestFenceOutcomes(t *testing.T) {
	for _, c := range []struct {
		name     string
		instance map[string]any
		want     string
	}{
		{"timeout", instance(appA, appA+"-dep-1", "stopped", "terminate", "timeout"), "timeout"},
		{"unreachable", instance(appA, appA+"-dep-1", "stopped", "terminate", "unreachable"), "unreachable"},
		{"stopped without a hook", instance(appA, appA+"-dep-1", "stopped"), dropapi.FenceNoVM},
		{"last hook was a suspend", instance(appA, appA+"-dep-1", "stopped", "suspend", "ok"), dropapi.FenceNoVM},
		{"no instance", nil, dropapi.FenceNoVM},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMoveEnv(t)
			crew := m.crew(appA, 1)
			crew.DesiredState, crew.Handoff = "stopped", 41
			m.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{crew} })
			m.cycle()
			// A stopped app never gains host S3.
			m.wantEntries("stopped from the start")
			var instances []map[string]any
			if c.instance != nil {
				instances = append(instances, c.instance)
			}
			m.writeReported(instances)
			m.report()
			if f := m.fence(appA); f == nil || f.Seq != 41 || f.HookOutcome != c.want {
				t.Fatalf("fence %+v, want %s", f, c.want)
			}
		})
	}
}

func TestNoFenceWithoutHandoffOrWhileUnsure(t *testing.T) {
	m := newMoveEnv(t)
	crew := m.crew(appA, 1)
	m.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{crew} })
	m.writeReported([]map[string]any{instance(appA, crew.DeploymentID, "running")})
	m.cycle()
	crew.DesiredState = "stopped"
	m.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{crew} })
	m.cycle()
	m.writeReported([]map[string]any{instance(appA, crew.DeploymentID, "stopped", "terminate", "ok")})
	m.report()
	m.wantEntries("stopped without handoff")
	if f := m.fence(appA); f != nil {
		t.Fatalf("fence without handoff: %+v", f)
	}

	// A stale or missing reported.json says nothing: no fence.
	crew.Handoff = 3
	m.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{crew} })
	os.Remove(m.cfg.Reported)
	m.cycle()
	if f := m.fence(appA); f != nil {
		t.Fatalf("fence without reported.json: %+v", f)
	}
	v := newVMView(&nibReported{HostID: testHostID, ReportedAt: time.Now().Add(-2 * StaleReport).Format(time.RFC3339Nano), AcceptedRevision: &m.a.writtenRevision}, testHostID, m.a.writtenRevision, time.Now())
	if v.down(appA) {
		t.Fatal("a stale report counts a VM down")
	}

	// A handoff on an app that is not stopped is refused alone.
	crew.DesiredState = "running"
	m.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{crew} })
	m.writeReported(nil)
	m.cycle()
	r := m.server.lastReport(t).Apps[0]
	if r.Phase != "failed" || r.Fence != nil {
		t.Fatalf("running handoff: %+v", r)
	}
}

func TestRemovedAppKeepsS3UntilItsVMStops(t *testing.T) {
	m := newMoveEnv(t)
	crew, other := m.crew(appA, 2), m.crew(appB, 1)
	m.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{crew, other} })
	m.writeReported([]map[string]any{instance(appA, crew.DeploymentID, "running"), instance(appB, other.DeploymentID, "running")})
	m.cycle()
	m.wantEntries("both running", crew.DeploymentID, other.DeploymentID)

	m.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{other} })
	m.cycle()
	m.wantEntries("removed, VM alive", crew.DeploymentID, other.DeploymentID)
	m.writeReported([]map[string]any{instance(appA, crew.DeploymentID, "stopping"), instance(appB, other.DeploymentID, "running")})
	m.report()
	m.wantEntries("removed, VM stopping", crew.DeploymentID, other.DeploymentID)
	m.writeReported([]map[string]any{instance(appB, other.DeploymentID, "running")})
	m.report()
	m.wantEntries("removed, VM gone", other.DeploymentID)
	m.cycle()
	m.wantEntries("never comes back", other.DeploymentID)
}

func TestNewDeploymentAndLocalOnly(t *testing.T) {
	m := newMoveEnv(t)
	crew := m.crew(appA, 3)
	m.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{crew} })
	m.writeReported([]map[string]any{instance(appA, crew.DeploymentID, "running")})
	m.cycle()

	// A new deployment gets its own entry; the old one stays while its VM
	// stops and goes once NibRunner runs the new one.
	next := m.crew(appA, 4)
	m.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{next} })
	m.cycle()
	m.wantEntries("redeploying", crew.DeploymentID, next.DeploymentID)
	m.writeReported([]map[string]any{instance(appA, crew.DeploymentID, "stopping")})
	m.report()
	m.wantEntries("old VM stopping", crew.DeploymentID, next.DeploymentID)
	m.writeReported([]map[string]any{instance(appA, next.DeploymentID, "starting")})
	m.report()
	m.wantEntries("new VM starting", next.DeploymentID)

	// Local-only loses host S3 at once, VM alive or not.
	next.LocalOnly = true
	m.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{next} })
	m.writeReported([]map[string]any{instance(appA, next.DeploymentID, "running")})
	m.cycle()
	m.wantEntries("local only")
}

func TestCentralRetentionBlockRevokesOnlyAppStorage(t *testing.T) {
	m := newMoveEnv(t)
	app, peer := m.crew(appA, 1), m.crew(appB, 1)
	m.writeReported([]map[string]any{instance(appA, app.DeploymentID, "running"), instance(appB, peer.DeploymentID, "running")})
	apply := func(blocked bool) {
		app.S3Blocked = blocked
		m.server.setDesired(func(d *dropapi.Desired) { d.Apps = []dropapi.DesiredApp{app, peer} })
		m.cycle()
	}
	apply(false)
	m.wantEntries("both running", app.DeploymentID, peer.DeploymentID)
	apply(true)
	m.wantEntries("only the suspended app loses S3", peer.DeploymentID)
	// RenderApp deliberately excludes this proxy-only control. Neither the
	// deployment identity nor the requested VM lifecycle changes.
	funded := app
	funded.S3Blocked = false
	before, _ := json.Marshal(funded.RenderApp(nil))
	after, _ := json.Marshal(app.RenderApp(nil))
	if string(before) != string(after) {
		t.Fatalf("storage suspension changed compute: %s", after)
	}
	apply(false)
	m.wantEntries("same deployment restored", app.DeploymentID, peer.DeploymentID)
}
