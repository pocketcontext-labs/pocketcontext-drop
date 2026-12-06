package dropserver_test

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

// Resume after failover (resume.go, docs/hosting.md#resume-after-failover):
// the control plane's database may lose its last transactions when it is
// restored from its asynchronous replica, while the nodes keep acting on
// them. These tests restart a server from an earlier snapshot of its
// database and let simulated agents report their newer reality.

// simEntry is one instance of a simulated node's desired.json.
type simEntry struct {
	dep, state, fp string
	handoff        int64
}

// simNode is a simulated agent with its NibRunner: VMs follow desired.json
// at once (a stopped entry has no VM, any other state has one).
type simNode struct {
	name, host, id, password, token string
	seq                             int64
	hash                            string
	doc                             map[string]simEntry
	given                           map[string]bool
	vm                              map[string]string
	// stopping: VMs whose entry turned stopped; they go down at the node's
	// next cycle (a terminate hook takes time).
	stopping map[string]bool
}

// simWorld checks the invariants over every node, across both histories.
type simWorld struct {
	t       *testing.T
	nodes   []*simNode
	content map[string]string // deployment id -> content fingerprint
	trace   []string
	// slowStop keeps a stopped app's VM up until the node's next cycle.
	slowStop bool
}

func (w *simWorld) log(format string, args ...any) {
	w.trace = append(w.trace, fmt.Sprintf(format, args...))
}

// fingerprint is what NibRunner bakes into a deployment's VM.
func fingerprint(a dropapi.DesiredApp) string {
	secrets := []string{}
	for _, s := range a.Secrets {
		secrets = append(secrets, fmt.Sprintf("%s@%d", s.Name, s.Version))
	}
	raw, _ := json.Marshal([]any{a.Release.SHA256, a.Env, secrets, a.Resources, a.ExecutableName, a.Args, a.HTTPPort, a.HookPort, a.HealthCheck, a.Volume.VolumeID})
	return string(raw)
}

func (w *simWorld) checkWriters(when string) {
	w.t.Helper()
	running := map[string][]string{}
	for _, n := range w.nodes {
		for nib := range n.vm {
			running[nib] = append(running[nib], n.name)
		}
	}
	for nib, on := range running {
		if len(on) > 1 {
			w.t.Fatalf("%s: app %s runs on %v\n%s", when, nib, on, strings.Join(w.trace, "\n"))
		}
	}
}

func (n *simNode) login(h *droptest.Hosted) {
	h.T.Helper()
	status, token := h.NodeLogin(n.name, n.password)
	if status != http.StatusOK {
		h.T.Fatalf("node %s sign-in: %d", n.name, status)
	}
	n.token = token
}

// cycle is the agent's cycle: pull, write desired.json, report. A 503 (the
// resume barrier) sends a report instead.
func (w *simWorld) cycle(h *droptest.Hosted, n *simNode) {
	t := w.t
	t.Helper()
	for nib := range n.stopping {
		if n.doc[nib].state == appspec.StateStopped {
			delete(n.vm, nib)
		}
	}
	clear(n.stopping)
	dropserver.ResetAgentRouteLimitsForTest(h.App)
	resp := h.Request("GET", dropapi.AgentDesiredRoute, n.token, "")
	if resp.Code == http.StatusUnauthorized {
		n.login(h)
		resp = h.Request("GET", dropapi.AgentDesiredRoute, n.token, "")
	}
	if resp.Code == http.StatusServiceUnavailable {
		w.report(h, n)
		var rows []string
		_ = h.App.DB().NewQuery("SELECT node||':'||nib FROM drop_node_holdings").Column(&rows)
		var floors []string
		_ = h.App.DB().NewQuery("SELECT app||':'||seq FROM drop_deployment_floors").Column(&floors)
		w.log("%s 503 holdings=%v floors=%v", n.name, rows, floors)
		return
	}
	if resp.Code != http.StatusOK {
		t.Fatalf("desired for %s: %d %s", n.name, resp.Code, resp.Body)
	}
	var d dropapi.Desired
	if err := json.Unmarshal(resp.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if d.DesiredSeq < n.seq || (d.DesiredSeq == n.seq && d.ContentHash != n.hash) {
		t.Fatalf("node %s applied seq %d (%s) and now gets %d (%s)", n.name, n.seq, n.hash, d.DesiredSeq, d.ContentHash)
	}
	given := map[string]bool{}
	for _, a := range d.Apps {
		fp := fingerprint(a)
		if old, ok := w.content[a.DeploymentID]; ok && old != fp {
			t.Fatalf("deployment %s reused with other content:\n%s\n%s", a.DeploymentID, old, fp)
		}
		w.content[a.DeploymentID] = fp
		n.doc[a.AppID] = simEntry{dep: a.DeploymentID, state: a.DesiredState, fp: fp, handoff: a.Handoff}
		given[a.AppID] = true
	}
	for _, r := range d.Rejected {
		given[r.AppID] = n.given[r.AppID] // the agent keeps the previous entry
	}
	for nib, e := range n.doc {
		if !given[nib] {
			e.state, e.handoff = appspec.StateStopped, 0 // a tombstone
			n.doc[nib] = e
		}
	}
	n.given = given
	for nib, e := range n.doc {
		if e.state != appspec.StateStopped {
			n.vm[nib] = e.dep
		} else if _, ok := n.vm[nib]; ok && w.slowStop {
			n.stopping[nib] = true
		} else {
			delete(n.vm, nib)
		}
	}
	n.seq, n.hash = d.DesiredSeq, d.ContentHash
	w.log("%s applied %d vm=%v", n.name, n.seq, n.vm)
	w.checkWriters("after " + n.name + " applied seq " + fmt.Sprint(d.DesiredSeq))
	w.report(h, n)
}

func (w *simWorld) report(h *droptest.Hosted, n *simNode) {
	t := w.t
	t.Helper()
	apps := []map[string]any{}
	nibs := make([]string, 0, len(n.doc))
	for nib := range n.doc {
		nibs = append(nibs, nib)
	}
	sort.Strings(nibs)
	for _, nib := range nibs {
		e := n.doc[nib]
		dep, live := n.vm[nib]
		phase := "stopped"
		if live {
			phase = "running"
		}
		entry := appReport(nib, dep, phase)
		entry["heldDeploymentId"] = e.dep
		entry["live"] = live
		if !n.given[nib] {
			entry["tombstone"] = true
		} else if e.handoff > 0 && !live {
			entry["fence"] = map[string]any{"seq": e.handoff, "hookOutcome": "ok"}
		}
		apps = append(apps, entry)
	}
	body := reportOf(n.host, apps...)
	dropserver.ResetAgentRouteLimitsForTest(h.App)
	body["desiredSeq"] = n.seq
	if n.hash != "" {
		body["desiredHash"] = n.hash
	}
	status, out := report(t, h, n.token, body)
	if status == http.StatusUnauthorized {
		n.login(h)
		status, out = report(t, h, n.token, body)
	}
	if status != http.StatusOK {
		t.Fatalf("report from %s: %d %v", n.name, status, out)
	}
}

// converge cycles every node until nothing changes and no move is pending.
func (w *simWorld) converge(h *droptest.Hosted) {
	w.t.Helper()
	for round := 0; round < 40; round++ {
		before := map[string]int64{}
		for _, n := range w.nodes {
			before[n.name] = n.seq
			w.cycle(h, n)
		}
		if _, err := dropserver.MoveTickForTest(h.App); err != nil {
			w.t.Fatal(err)
		}
		stable := true
		for _, n := range w.nodes {
			w.cycle(h, n)
			if n.seq != before[n.name] || int64(seqOf(w.t, h, n.id)) != n.seq {
				stable = false
			}
		}
		var moving int
		_ = h.App.DB().NewQuery("SELECT count(*) FROM placements WHERE moving_to != ''").Row(&moving)
		if stable && moving == 0 {
			return
		}
	}
	w.t.Fatal("the nodes did not converge")
}

// checkConverged: every node applied the database's document and every
// placed app runs its current deployment on its node only.
func (w *simWorld) checkConverged(h *droptest.Hosted, apps []string) {
	t := w.t
	t.Helper()
	for _, n := range w.nodes {
		node, err := h.App.FindRecordById("nodes", n.id)
		if err != nil {
			t.Fatal(err)
		}
		if int64(node.GetInt("desired_seq")) != n.seq || node.GetString("desired_hash") != n.hash {
			t.Fatalf("node %s applied %d, database %d", n.name, n.seq, node.GetInt("desired_seq"))
		}
	}
	for _, id := range apps {
		a := appRecord(t, h, id)
		p := placementRecord(t, h, id)
		nib := a.GetString("nib_app_id")
		for _, n := range w.nodes {
			dep, live := n.vm[nib]
			if n.id == p.GetString("node") {
				if a.GetString("desired_state") != appspec.StateStopped && (!live || dep != nib+"-dep-"+a.GetString("deployment_seq")) {
					t.Fatalf("app %s on %s runs %q, want deployment %d", nib, n.name, dep, a.GetInt("deployment_seq"))
				}
			} else if live {
				t.Fatalf("app %s also runs on %s", nib, n.name)
			}
		}
	}
}

// simSetup: three nodes with agents, three placed apps, all converged.
func simSetup(t *testing.T, h *droptest.Hosted) (*simWorld, string, string, []string) {
	admin := h.Token(h.Owner())
	_, user := h.User("user@example.test", "developer")
	w := &simWorld{t: t, content: map[string]string{}}
	for i, host := range []string{"host-a-0001", "host-b-0002", "host-c-0003"} {
		n := &simNode{name: fmt.Sprintf("node-%d", i+1), host: host, doc: map[string]simEntry{}, given: map[string]bool{}, vm: map[string]string{}, stopping: map[string]bool{}}
		n.id, n.password, n.token = h.Node(n.name, host)
		w.nodes = append(w.nodes, n)
		w.report(h, n)
	}
	var apps []string
	for i := range 3 {
		app := deployedApp(t, h, user, fmt.Sprintf("app-%d", i+1), byte(i+1))
		h.MustOp(admin, "placement.set", map[string]any{"app": app, "node": w.nodes[i].name})
		apps = append(apps, app)
	}
	w.converge(h)
	return w, admin, user, apps
}

// restart starts a server from the snapshot, as a restore from the replica
// does; the agents keep their state and sign in again.
func (w *simWorld) restart(h *droptest.Hosted, snapshot string) *droptest.Hosted {
	w.t.Helper()
	next := droptest.NewHosted(w.t, droptest.Options{Database: snapshot, Secrets: h.Secrets, Releases: h.Releases})
	for _, n := range w.nodes {
		n.login(next)
	}
	return next
}

// TestResumeAdoptsALostMoveCommit: the move's commit is lost; the target
// already runs the app. The restarted server adopts the move instead of
// aborting it (which would start the app on its source again).
func TestResumeAdoptsALostMoveCommit(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	w, admin, user, apps := simSetup(t, h)
	_, other := h.User("other@example.test", "developer")
	app := apps[0]
	src, dst := w.nodes[0], w.nodes[1]
	snapshot := filepath.Join(t.TempDir(), "drop.db")
	h.MustOp(admin, "placement.set", map[string]any{"app": app, "node": dst.name})
	h.Snapshot(snapshot) // the replica has the move started, not committed
	w.cycle(h, src)      // fence: commit (lost)
	w.cycle(h, dst)      // the target starts the app (lost history)
	nib := appRecord(t, h, app).GetString("nib_app_id")
	if dst.vm[nib] == "" || src.vm[nib] != "" {
		t.Fatalf("before the loss: source %v target %v", src.vm, dst.vm)
	}

	h = w.restart(h, snapshot)
	dropserver.SetAgentClock(h.App, func() time.Time { return time.Now().Add(10 * time.Minute) }) // the restore took long
	if p := placementRecord(t, h, app); p.GetString("moving_to") != dst.id {
		t.Fatalf("restored placement %v", p)
	}
	// The barrier: no desired document before every recent node reported.
	if resp := h.Request("GET", dropapi.AgentDesiredRoute, src.token, ""); resp.Code != http.StatusServiceUnavailable {
		t.Fatalf("desired during the barrier: %d", resp.Code)
	}
	if n, err := dropserver.MoveTickForTest(h.App); err != nil || n != 0 {
		t.Fatalf("a move timed out during the barrier: %d %v", n, err)
	}
	w.cycle(h, src) // 503: report only
	w.cycle(h, dst) // ahead, runs the app: adopted
	p := placementRecord(t, h, app)
	if p.GetString("node") != dst.id || p.GetString("moving_to") != "" {
		t.Fatalf("not adopted: node %s moving_to %s", p.GetString("node"), p.GetString("moving_to"))
	}
	adopted, err := h.App.FindFirstRecordByData("events", "action", "placement.adopted")
	if err != nil || adopted.GetString("actor_node") != dst.id || adopted.GetString("app") != app {
		t.Fatalf("placement.adopted event: %v %v", adopted, err)
	}
	// The events follow the events rules: the owner sees the adoption, another
	// account nothing, and the desired_seq events (no app) only admins.
	events := func(token, action string) int {
		return listCount(t, h, "/api/collections/events/records?filter="+url.QueryEscape("action='"+action+"'"), token)
	}
	if events(user, "placement.adopted") != 1 || events(other, "placement.adopted") != 0 || events(admin, "placement.adopted") != 1 {
		t.Fatal("placement.adopted visibility")
	}
	if events(user, "node.desired_seq_resumed") != 0 || events(admin, "node.desired_seq_resumed") == 0 {
		t.Fatal("node.desired_seq_resumed visibility")
	}
	w.converge(h)
	w.checkConverged(h, apps)
}

// TestResumeBarrierAndDesiredSeq: desired_seq never goes back for an agent
// that applied documents the restored database lost, and the barrier opens
// once every recent node reported (or a missing one is disabled).
func TestResumeBarrierAndDesiredSeq(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	w, admin, user, apps := simSetup(t, h)
	snapshot := filepath.Join(t.TempDir(), "drop.db")
	h.Snapshot(snapshot)
	h.MustOp(user, "secret.set", map[string]any{"app": apps[0], "name": "API_TOKEN", "value": "lost-value-0001"})
	w.cycle(h, w.nodes[0]) // applies a seq the snapshot lacks
	lostSeq := w.nodes[0].seq

	h = w.restart(h, snapshot)
	if int64(seqOf(t, h, w.nodes[0].id)) >= lostSeq {
		t.Fatal("the snapshot already holds the lost seq")
	}
	w.cycle(h, w.nodes[0])
	if got := int64(seqOf(t, h, w.nodes[0].id)); got <= lostSeq {
		t.Fatalf("desired_seq %d not above the reported %d", got, lostSeq)
	}
	w.cycle(h, w.nodes[1])
	// node-3 never reports: the barrier holds until an admin disables it.
	if resp := h.Request("GET", dropapi.AgentDesiredRoute, w.nodes[0].token, ""); resp.Code != http.StatusServiceUnavailable {
		t.Fatalf("barrier with a silent node: %d", resp.Code)
	}
	h.MustOp(admin, "node.set_state", map[string]any{"node": w.nodes[2].name, "state": "disabled"})
	if resp := h.Request("GET", dropapi.AgentDesiredRoute, w.nodes[0].token, ""); resp.Code != http.StatusOK {
		t.Fatalf("barrier after disabling the silent node: %d %s", resp.Code, resp.Body)
	}
	w.nodes = w.nodes[:2]
	w.converge(h)
	w.checkConverged(h, apps[:2])
}

// TestResumeNeverReusesADeploymentID: a deploy lost with the database is
// never issued again for other content, also when someone deploys before
// the node reported (while the barrier is closed).
func TestResumeNeverReusesADeploymentID(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	w, _, user, apps := simSetup(t, h)
	snapshot := filepath.Join(t.TempDir(), "drop.db")
	h.Snapshot(snapshot)
	h.MustOp(user, "secret.set", map[string]any{"app": apps[0], "name": "API_TOKEN", "value": "lost-value-0001"})
	w.cycle(h, w.nodes[0])
	lost := appRecord(t, h, apps[0]).GetInt("deployment_seq")

	h = w.restart(h, snapshot)
	// Deployed again before any node reported: the lost number again...
	h.MustOp(user, "secret.set", map[string]any{"app": apps[0], "name": "OTHER", "value": "fresh-value-0001"})
	if got := appRecord(t, h, apps[0]).GetInt("deployment_seq"); got != lost {
		t.Fatalf("deployment %d, expected the lost number %d to be issued during the barrier", got, lost)
	}
	w.converge(h) // ...is re-issued above the floor when the barrier opens
	if got := appRecord(t, h, apps[0]).GetInt("deployment_seq"); got <= lost {
		t.Fatalf("deployment %d not above the lost %d", got, lost)
	}
	w.checkConverged(h, apps)
	// Later deployments stay above the floor too.
	h.MustOp(user, "secret.set", map[string]any{"app": apps[1], "name": "MORE", "value": "fresh-value-0002"})
	w.converge(h)
	w.checkConverged(h, apps)
}

// TestHoldingsKeepTheSecondWriterStopped: an app another node reports
// running stays stopped on its placed node until that node reports it down;
// a node never holds (stops) an app its placement history does not name.
func TestHoldingsKeepTheSecondWriterStopped(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	w, admin, _, apps := simSetup(t, h)
	a1 := appRecord(t, h, apps[0])
	nib1, dep1 := a1.GetString("nib_app_id"), a1.GetString("nib_app_id")+"-dep-"+a1.GetString("deployment_seq")
	n1, n2, n3 := w.nodes[0], w.nodes[1], w.nodes[2]

	// node-3 claims app 1, which it never ran: ignored, app 1 keeps running.
	claim := appReport(nib1, dep1, "running")
	inflated := fmt.Sprintf("%s-dep-%d", nib1, a1.GetInt("deployment_seq")+5)
	claim["live"], claim["tombstone"], claim["heldDeploymentId"] = true, true, inflated
	body := reportOf(n3.host, claim)
	body["desiredSeq"], body["desiredHash"] = n3.seq, n3.hash
	if status, out := report(t, h, n3.token, body); status != 200 {
		t.Fatalf("claim: %d %v", status, out)
	}
	if e, ok, _ := desiredEntry(t, h, n1.token, apps[0]); !ok || e.DesiredState == appspec.StateStopped {
		t.Fatalf("a foreign claim stopped the app: %+v", e)
	}
	var floors int
	if err := h.App.DB().NewQuery("SELECT count(*) FROM drop_deployment_floors").Row(&floors); err != nil || floors != 0 {
		t.Fatalf("a foreign claim raised a floor: %d %v", floors, err)
	}

	// Clear and place app 1 on node-2 while node-1 still reports it running
	// (its tombstone is still stopping): node-2 receives it stopped.
	h.MustOp(admin, "placement.clear", map[string]any{"app": apps[0]})
	h.MustOp(admin, "placement.set", map[string]any{"app": apps[0], "node": n2.name})
	stopping := appReport(nib1, dep1, "stopped")
	stopping["live"], stopping["tombstone"], stopping["heldDeploymentId"] = true, true, dep1
	body = reportOf(n1.host, stopping)
	body["desiredSeq"], body["desiredHash"] = n1.seq, n1.hash
	if status, out := report(t, h, n1.token, body); status != 200 {
		t.Fatalf("holding: %d %v", status, out)
	}
	if e, ok, _ := desiredEntry(t, h, n2.token, apps[0]); !ok || e.DesiredState != appspec.StateStopped {
		t.Fatalf("node-2 may start the app while node-1 holds it: %+v", e)
	}
	w.cycle(h, n2)
	w.cycle(h, n1) // node-1's VM is down now
	w.converge(h)
	w.checkConverged(h, apps)
}

// TestCrashRollbackInvariants runs random operations with simulated agents,
// restarts the server from a random earlier snapshot (the transactions
// after it are lost) and checks: no app ever runs on two nodes, no
// deployment ID names two contents, desired_seq only goes up for each
// agent, and every node converges. The seeds are fixed for stable CI.
func TestCrashRollbackInvariants(t *testing.T) {
	first, count := simSeeds()
	for seed := first; seed < first+count; seed++ {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			h := droptest.NewHosted(t, droptest.Options{})
			w, admin, user, apps := simSetup(t, h)
			w.slowStop = seed%2 == 0
			snapshot := filepath.Join(t.TempDir(), "drop.db")
			steps := 24
			snapAt := 2 + rng.Intn(steps-4)
			secret := 0
			step := func(h *droptest.Hosted) {
				switch r := rng.Intn(10); {
				case r < 2: // a deploy (new release)
					app := apps[rng.Intn(len(apps))]
					seedRelease(t, h, user, app, droptest.ELF(4096, byte(16+rng.Intn(200))), true)
				case r < 4: // a secret (new deployment)
					secret++
					h.MustOp(user, "secret.set", map[string]any{"app": apps[rng.Intn(len(apps))], "name": "API_TOKEN", "value": fmt.Sprintf("value-%04d", secret)})
				case r < 6: // a move
					app := apps[rng.Intn(len(apps))]
					to := w.nodes[rng.Intn(len(w.nodes))]
					res := h.Op(admin, "placement.set", map[string]any{"app": app, "node": to.name})
					w.log("move %s to %s: %d", appRecord(t, h, app).GetString("nib_app_id"), to.name, res.Status)
					if res.Status != http.StatusOK && res.Status != http.StatusConflict {
						t.Fatalf("placement.set: %s", res.Raw)
					}
				case r < 7: // an agent restarts: before its first pull it reports desired.json
					n := w.nodes[rng.Intn(len(w.nodes))]
					n.given = map[string]bool{}
					w.log("%s restarts", n.name)
					w.report(h, n)
				default: // some agent cycles, in random order
					for range 1 + rng.Intn(3) {
						w.cycle(h, w.nodes[rng.Intn(len(w.nodes))])
					}
				}
			}
			for i := range steps {
				if i == snapAt {
					h.Snapshot(snapshot)
					w.log("snapshot")
				}
				step(h)
			}
			h = w.restart(h, snapshot)
			w.log("restored")
			if rng.Intn(2) == 0 {
				dropserver.SetAgentClock(h.App, func() time.Time { return time.Now().Add(10 * time.Minute) })
			}
			for range 10 {
				step(h)
				if _, err := dropserver.MoveTickForTest(h.App); err != nil {
					t.Fatal(err)
				}
			}
			w.converge(h)
			w.checkConverged(h, apps)
		})
	}
}

// simSeeds is seeds 1-12, or DROP_SIM_SEEDS seeds from DROP_SIM_FIRST for a
// longer local search.
func simSeeds() (first, count int64) {
	first, count = 1, 12
	if n, err := strconv.ParseInt(os.Getenv("DROP_SIM_SEEDS"), 10, 64); err == nil && n > 0 {
		count = n
	}
	if n, err := strconv.ParseInt(os.Getenv("DROP_SIM_FIRST"), 10, 64); err == nil && n > 0 {
		first = n
	}
	return first, count
}

func TestResumeCapsCompromisedDesiredSeqLead(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	nodeID, _, nodeTok := h.Node("seq-cap-node", hostA)
	// Report 1 claims a huge desired_seq far above the server's current seq:
	// ignored (> maxDesiredSeqLead = 1000) so a compromised node cannot exhaust MaxDeploymentSeq.
	r := reportOf(hostA)
	r["desiredSeq"] = int64(500_000_000)
	if code, out := report(t, h, nodeTok, r); code != http.StatusOK {
		t.Fatalf("report 1: %d %v", code, out)
	}
	seq1 := seqOf(t, h, nodeID)
	if seq1 > 10 {
		t.Fatalf("compromised huge desired_seq was accepted: %d", seq1)
	}
	// Report 2 within maxDesiredSeqLead is accepted at most once per startup.
	r["desiredSeq"] = int64(seq1 + 500)
	if code, out := report(t, h, nodeTok, r); code != http.StatusOK {
		t.Fatalf("report 2: %d %v", code, out)
	}
	seq2 := seqOf(t, h, nodeID)
	if seq2 <= seq1 || seq2 > seq1+1001 {
		t.Fatalf("bounded ahead report gave unexpected seq: %d -> %d", seq1, seq2)
	}
	// Report 3 claiming another ahead jump in the same process must be ignored (one-shot).
	r["desiredSeq"] = int64(seq2 + 500)
	if code, out := report(t, h, nodeTok, r); code != http.StatusOK {
		t.Fatalf("report 3: %d %v", code, out)
	}
	if seq3 := seqOf(t, h, nodeID); seq3 != seq2 {
		t.Fatalf("repeated ahead report bumped desired_seq from %d to %d", seq2, seq3)
	}
}
