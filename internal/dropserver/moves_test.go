package dropserver_test

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dnsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

// Fenced moves (moves.go, docs/hosting.md#moves): the first placement is
// immediate; a move keeps the app on its source, stopped with a handoff,
// until the source's fence for the move's seq commits it (ok or none) or the
// move aborts (another hook outcome, the deadline, an inactive target).

func placementRecord(t *testing.T, h *droptest.Hosted, app string) *core.Record {
	t.Helper()
	p, err := h.App.FindFirstRecordByData("placements", "app", app)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// fenceReport is a report from host whose app entry carries a fence.
func fenceReport(t *testing.T, h *droptest.Hosted, host, app string, seq int, outcome string) map[string]any {
	t.Helper()
	a := appRecord(t, h, app)
	entry := appReport(a.GetString("nib_app_id"), a.GetString("nib_app_id")+"-dep-"+a.GetString("deployment_seq"), "stopped")
	entry["fence"] = map[string]any{"seq": seq, "hookOutcome": outcome}
	return reportOf(host, entry)
}

// finishMove fences app's current move from its source and checks that it
// committed.
func finishMove(t *testing.T, h *droptest.Hosted, sourceToken, sourceHost, app string) {
	t.Helper()
	p := placementRecord(t, h, app)
	target := p.GetString("moving_to")
	if target == "" {
		t.Fatal("the app is not moving")
	}
	if status, out := report(t, h, sourceToken, fenceReport(t, h, sourceHost, app, p.GetInt("move_seq"), "ok")); status != 200 {
		t.Fatalf("fence report: %d %v", status, out)
	}
	if p = placementRecord(t, h, app); p.GetString("node") != target || p.GetString("moving_to") != "" {
		t.Fatalf("the move did not commit: node %s moving_to %s", p.GetString("node"), p.GetString("moving_to"))
	}
}

func eventDetail(t *testing.T, e *core.Record) map[string]any {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal([]byte(e.GetString("detail")), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func desiredEntry(t *testing.T, h *droptest.Hosted, token, app string) (dropapi.DesiredApp, bool, int) {
	t.Helper()
	d, _ := desired(t, h, token)
	nib := appRecord(t, h, app).GetString("nib_app_id")
	for _, a := range d.Apps {
		if a.AppID == nib {
			return a, true, len(d.Apps)
		}
	}
	return dropapi.DesiredApp{}, false, len(d.Apps)
}

// movingClock makes the agent clock real time plus an offset the test moves.
func movingClock(h *droptest.Hosted) func(time.Duration) time.Time {
	var mu sync.Mutex
	var offset time.Duration
	dropserver.SetAgentClock(h.App, func() time.Time { mu.Lock(); defer mu.Unlock(); return time.Now().Add(offset) })
	return func(d time.Duration) time.Time {
		mu.Lock()
		defer mu.Unlock()
		offset += d
		return time.Now().Add(offset)
	}
}

func TestFencedMoveCommits(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	admin := h.Token(h.Owner())
	_, user := h.User("user@example.test", "developer")
	n1, _, t1 := h.Node("node-one", hostA)
	n2, _, t2 := h.Node("node-two", hostB)
	withTunnel := func(host, tunnel string) map[string]any {
		r := reportOf(host)
		r["tunnel"] = tunnel
		return r
	}
	report(t, h, t1, withTunnel(hostA, tunnelA))
	report(t, h, t2, withTunnel(hostB, tunnelB))
	app := deployedApp(t, h, user, "app-one", 1)
	nib := appRecord(t, h, app).GetString("nib_app_id")
	deployment := nib + "-dep-" + appRecord(t, h, app).GetString("deployment_seq")
	zone := dnsx.NewFake()
	dnsTarget := func() string {
		t.Helper()
		if err := dropserver.SyncDNSForTest(context.Background(), h.App, zone); err != nil {
			t.Fatal(err)
		}
		return zone.Names()["app-one."+droptest.AppDomain]
	}

	// The first placement is immediate: nothing runs anywhere else.
	first := h.MustOp(admin, "placement.set", map[string]any{"app": app, "node": "node-one"})
	if first["moved"] != false || first["moving"] != nil {
		t.Fatalf("first placement %v", first)
	}
	if a, ok, _ := desiredEntry(t, h, t1, app); !ok || a.Handoff != 0 || a.DesiredState != "on-request" {
		t.Fatalf("first placement entry %+v", a)
	}
	running := withTunnel(hostA, tunnelA)
	running["apps"] = []map[string]any{appReport(nib, deployment, "running")}
	report(t, h, t1, running)
	if dnsTarget() != dnsx.Target(tunnelA) {
		t.Fatal("DNS does not follow the first placement")
	}

	// A move starts: the source stops with a handoff, the target gets nothing.
	s1, s2 := seqOf(t, h, n1), seqOf(t, h, n2)
	started := h.MustOp(admin, "placement.set", map[string]any{"app": app, "node": "node-two"})
	placement := started["placement"].(map[string]any)
	if started["moving"] != true || started["moved"] != false || started["previous_node"] != n1 || placement["node"] != n1 ||
		placement["moving_to"] != n2 || placement["moving_to_name"] != "node-two" || num(placement["move_seq"]) != 1 || placement["move_deadline"] == nil {
		t.Fatalf("move start %v", started)
	}
	if seqOf(t, h, n1) != s1+1 || seqOf(t, h, n2) != s2 {
		t.Fatal("a starting move bumps only the source")
	}
	if a, ok, _ := desiredEntry(t, h, t1, app); !ok || a.Handoff != 1 || a.DesiredState != "stopped" || a.DeploymentID != deployment {
		t.Fatalf("source entry %+v", a)
	}
	if _, ok, n := desiredEntry(t, h, t2, app); ok || n != 0 {
		t.Fatal("the target received the app before the fence")
	}
	if dnsTarget() != dnsx.Target(tunnelA) {
		t.Fatal("DNS moved before the fence")
	}
	if e := events(t, h, "placement.set"); len(e) != 2 || eventDetail(t, e[1])["moving"] != true || eventDetail(t, e[1])["node"] != n2 {
		t.Fatal("the move start is not one placement.set event")
	}
	status := h.MustOp(admin, "app.status", map[string]any{"app": app})
	if status["moving"] != true || status["moving_to"] != "node-two" || status["node"] != "node-one" {
		t.Fatalf("admin status %v", status)
	}
	if status = h.MustOp(user, "app.status", map[string]any{"app": app}); status["moving"] != true || status["moving_to"] != nil || status["node"] != nil {
		t.Fatalf("owner status %v", status)
	}

	// One move at a time: repeating it is idempotent, anything else waits.
	again := h.MustOp(admin, "placement.set", map[string]any{"app": app, "node": "node-two"})
	if again["moving"] != true || num(again["placement"].(map[string]any)["move_seq"]) != 1 || seqOf(t, h, n1) != s1+1 {
		t.Fatalf("repeated move %v", again)
	}
	wantError(t, h.Op(admin, "placement.set", map[string]any{"app": app, "node": "node-one"}), 409, dropapi.CodeMoveInProgress)
	wantError(t, h.Op(user, "app.set", map[string]any{"app": app, "vcpu": 2}), 409, dropapi.CodeMoveInProgress)

	// Fences that do not answer this move change nothing.
	if status, out := report(t, h, t2, fenceReport(t, h, hostB, app, 1, "ok")); status != 200 || !slices.Contains(out["ignored"].([]any), any(nib)) {
		t.Fatalf("fence from the target: %d %v", status, out)
	}
	if status, out := report(t, h, t1, fenceReport(t, h, hostA, app, 2, "ok")); status != 200 {
		t.Fatalf("fence with another seq: %d %v", status, out)
	}
	if status, _ := report(t, h, t1, fenceReport(t, h, hostA, app, 0, "ok")); status != 400 {
		t.Fatal("a fence without a seq was accepted")
	}
	if status, _ := report(t, h, t1, fenceReport(t, h, hostA, app, 1, "maybe")); status != 400 {
		t.Fatal("a fence with an unknown outcome was accepted")
	}
	if p := placementRecord(t, h, app); p.GetString("node") != n1 || p.GetString("moving_to") != n2 || len(events(t, h, "placement.moved")) != 0 {
		t.Fatal("a fence for another node or seq changed the move")
	}

	report(t, h, t2, withTunnel(hostB, tunnelB)) // the fence reports above carried no tunnel

	// The source's fence commits the move.
	s1, s2 = seqOf(t, h, n1), seqOf(t, h, n2)
	if status, out := report(t, h, t1, fenceReport(t, h, hostA, app, 1, "ok")); status != 200 || int(num(out["desiredSeq"])) != s1+1 {
		t.Fatalf("fence: %d %v", status, out)
	}
	p := placementRecord(t, h, app)
	if p.GetString("node") != n2 || p.GetString("moving_to") != "" || p.GetInt("generation") != 2 || p.GetInt("move_seq") != 1 {
		t.Fatalf("committed placement %v", p.PublicExport())
	}
	if seqOf(t, h, n1) != s1+1 || seqOf(t, h, n2) != s2+1 {
		t.Fatal("the commit did not bump both nodes")
	}
	if _, ok, _ := desiredEntry(t, h, t1, app); ok {
		t.Fatal("the source still receives the moved app")
	}
	if a, ok, _ := desiredEntry(t, h, t2, app); !ok || a.Handoff != 0 || a.DesiredState != "on-request" {
		t.Fatalf("target entry %+v", a)
	}
	moved := events(t, h, "placement.moved")
	if len(moved) != 1 || moved[0].GetString("actor_node") != n1 || moved[0].GetString("app") != app {
		t.Fatalf("placement.moved events %d", len(moved))
	}
	if d := eventDetail(t, moved[0]); d["from"] != n1 || d["to"] != n2 || num(d["move_seq"]) != 1 || d["hook_outcome"] != "ok" {
		t.Fatalf("placement.moved detail %v", d)
	}
	if rows, _ := h.App.FindRecordsByFilter("node_reports", "app = {:app}", "", 0, 0, map[string]any{"app": app}); len(rows) != 0 {
		t.Fatal("the source's report survived the move")
	}
	if dnsTarget() != dnsx.Target(tunnelB) {
		t.Fatal("DNS does not follow the committed move")
	}
	if status := h.MustOp(admin, "app.status", map[string]any{"app": app}); status["moving"] != nil || status["node"] != "node-two" {
		t.Fatalf("status after the move %v", status)
	}
	// The same fence again is about an app the node no longer has.
	if status, out := report(t, h, t1, fenceReport(t, h, hostA, app, 1, "ok")); status != 200 || !slices.Contains(out["ignored"].([]any), any(nib)) {
		t.Fatalf("repeated fence: %d %v", status, out)
	}
	if len(events(t, h, "placement.moved")) != 1 || placementRecord(t, h, app).GetString("node") != n2 {
		t.Fatal("a repeated fence changed the placement")
	}
}

func TestFencedMoveAbortsOnHookFailure(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	admin := h.Token(h.Owner())
	_, user := h.User("user@example.test", "developer")
	n1, _, t1 := h.Node("node-one", hostA)
	n2, _, t2 := h.Node("node-two", hostB)
	app := deployedApp(t, h, user, "app-one", 1)
	h.MustOp(admin, "placement.set", map[string]any{"app": app, "node": "node-one"})
	h.MustOp(admin, "placement.set", map[string]any{"app": app, "node": "node-two"})

	// A failed terminate hook: the newest writes may be only on the source.
	s1, s2 := seqOf(t, h, n1), seqOf(t, h, n2)
	if status, out := report(t, h, t1, fenceReport(t, h, hostA, app, 1, "timeout")); status != 200 {
		t.Fatalf("fence: %d %v", status, out)
	}
	p := placementRecord(t, h, app)
	if p.GetString("node") != n1 || p.GetString("moving_to") != "" || p.GetInt("move_seq") != 1 || p.GetInt("generation") != 1 {
		t.Fatalf("aborted placement %v", p.PublicExport())
	}
	if seqOf(t, h, n1) != s1+1 || seqOf(t, h, n2) != s2 {
		t.Fatal("an abort bumps only the source")
	}
	if a, ok, _ := desiredEntry(t, h, t1, app); !ok || a.Handoff != 0 || a.DesiredState != "on-request" {
		t.Fatalf("source entry after the abort %+v", a)
	}
	if _, ok, _ := desiredEntry(t, h, t2, app); ok {
		t.Fatal("the target received an aborted move")
	}
	aborted := events(t, h, "placement.move_aborted")
	if len(aborted) != 1 || aborted[0].GetString("actor_node") != n1 {
		t.Fatal("no placement.move_aborted event from the source")
	}
	if d := eventDetail(t, aborted[0]); d["reason"] != "hook_timeout" || d["to"] != n2 || d["node"] != n1 || num(d["move_seq"]) != 1 {
		t.Fatalf("abort detail %v", d)
	}

	// A new move gets a new seq; the old fence never matches it.
	started := h.MustOp(admin, "placement.set", map[string]any{"app": app, "node": "node-two"})
	if num(started["placement"].(map[string]any)["move_seq"]) != 2 {
		t.Fatalf("second move %v", started)
	}
	report(t, h, t1, fenceReport(t, h, hostA, app, 1, "ok"))
	if p = placementRecord(t, h, app); p.GetString("node") != n1 || p.GetString("moving_to") != n2 {
		t.Fatal("a stale fence changed the move")
	}
	// A target that stopped taking apps aborts the move at the fence.
	h.MustOp(admin, "node.set_state", map[string]any{"node": "node-two", "state": "draining"})
	report(t, h, t1, fenceReport(t, h, hostA, app, 2, "none"))
	if p = placementRecord(t, h, app); p.GetString("node") != n1 || p.GetString("moving_to") != "" {
		t.Fatal("a move to a draining node committed")
	}
	if d := eventDetail(t, events(t, h, "placement.move_aborted")[1]); d["reason"] != "target_unavailable" {
		t.Fatalf("abort detail %v", d)
	}
	// With no VM running (none) a move commits.
	h.MustOp(admin, "node.set_state", map[string]any{"node": "node-two", "state": "active"})
	h.MustOp(admin, "placement.set", map[string]any{"app": app, "node": "node-two"})
	if status, _ := report(t, h, t1, fenceReport(t, h, hostA, app, 3, "none")); status != 200 {
		t.Fatal("fence refused")
	}
	if p = placementRecord(t, h, app); p.GetString("node") != n2 || eventDetail(t, events(t, h, "placement.moved")[0])["hook_outcome"] != "none" {
		t.Fatal("a fence with no VM did not commit")
	}
	// Clearing a placement during a move stops the app on the source.
	h.MustOp(admin, "placement.set", map[string]any{"app": app, "node": "node-one"})
	h.MustOp(admin, "placement.clear", map[string]any{"app": app})
	if _, ok, _ := desiredEntry(t, h, t2, app); ok {
		t.Fatal("a cleared moving app stayed on its source")
	}
	if _, ok, _ := desiredEntry(t, h, t1, app); ok {
		t.Fatal("a cleared moving app reached its target")
	}
	if d := eventDetail(t, events(t, h, "placement.clear")[0]); d["node"] != n2 || d["moving_to"] != n1 {
		t.Fatalf("placement.clear detail %v", d)
	}
}

func TestFencedMoveAbortsAtTheDeadline(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	admin := h.Token(h.Owner())
	_, user := h.User("user@example.test", "developer")
	n1, _, t1 := h.Node("node-one", hostA)
	n2, _, _ := h.Node("node-two", hostB)
	advance := movingClock(h)
	app := deployedApp(t, h, user, "app-one", 1)
	h.MustOp(admin, "placement.set", map[string]any{"app": app, "node": "node-one"})
	h.MustOp(admin, "placement.set", map[string]any{"app": app, "node": "node-two"})

	if n, err := dropserver.AbortExpiredMovesForTest(h.App, advance(dropserver.MoveTimeout-2*time.Second)); err != nil || n != 0 {
		t.Fatalf("aborted before the deadline: %d %v", n, err)
	}
	s1, s2 := seqOf(t, h, n1), seqOf(t, h, n2)
	if n, err := dropserver.AbortExpiredMovesForTest(h.App, advance(3*time.Second)); err != nil || n != 1 {
		t.Fatalf("expired moves aborted: %d %v", n, err)
	}
	p := placementRecord(t, h, app)
	if p.GetString("node") != n1 || p.GetString("moving_to") != "" || p.GetInt("move_seq") != 1 {
		t.Fatalf("placement after the deadline %v", p.PublicExport())
	}
	if seqOf(t, h, n1) != s1+1 || seqOf(t, h, n2) != s2 {
		t.Fatal("the timeout did not restore the source's document")
	}
	aborted := events(t, h, "placement.move_aborted")
	if len(aborted) != 1 || aborted[0].GetString("actor_node") != "" || eventDetail(t, aborted[0])["reason"] != "timeout" {
		t.Fatal("no timeout event")
	}
	if a, ok, _ := desiredEntry(t, h, t1, app); !ok || a.Handoff != 0 || a.DesiredState != "on-request" {
		t.Fatalf("source entry after the timeout %+v", a)
	}
	// A late fence for the aborted move never commits it.
	report(t, h, t1, fenceReport(t, h, hostA, app, 1, "ok"))
	if placementRecord(t, h, app).GetString("node") != n1 {
		t.Fatal("a late fence moved the app")
	}
	if n, _ := dropserver.AbortExpiredMovesForTest(h.App, advance(time.Hour)); n != 0 {
		t.Fatal("an aborted move was aborted again")
	}

	// A fence that arrives after the deadline, before the timeout loop runs,
	// aborts as well.
	h.MustOp(admin, "placement.set", map[string]any{"app": app, "node": "node-two"})
	advance(dropserver.MoveTimeout + time.Second)
	report(t, h, t1, fenceReport(t, h, hostA, app, 2, "ok"))
	if p = placementRecord(t, h, app); p.GetString("node") != n1 || p.GetString("moving_to") != "" {
		t.Fatal("a fence after the deadline committed")
	}
	if d := eventDetail(t, events(t, h, "placement.move_aborted")[1]); d["reason"] != "timeout" {
		t.Fatalf("late fence abort %v", d)
	}
}

// TestMoveReservesTargetRoom: a moving app counts on its target, so the
// target cannot be filled before the move commits.
func TestMoveReservesTargetRoom(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	admin := h.Token(h.Owner())
	_, user := h.User("user@example.test", "developer")
	h.Node("node-one", hostA)
	_, _, t2 := h.Node("node-two", hostB)
	small := reportOf(hostB)
	small["nibrunner"].(map[string]any)["capacity"] = map[string]any{"vcpuCount": 1, "memoryMib": 768, "cacheBytes": 0}
	small["nibrunner"].(map[string]any)["allocatable"] = map[string]any{"vcpuCount": 1, "memoryMib": 768, "cacheBytes": 0}
	report(t, h, t2, small)
	one := deployedApp(t, h, user, "app-one", 1)
	two := deployedApp(t, h, user, "app-two", 2)
	h.MustOp(admin, "placement.set", map[string]any{"app": one, "node": "node-one"})
	h.MustOp(admin, "placement.set", map[string]any{"app": one, "node": "node-two"})
	wantError(t, h.Op(admin, "placement.set", map[string]any{"app": two, "node": "node-two"}), 409, dropapi.CodeNodeTooSmall)
}

// TestMoveIsolation: during a move the source node reads its placement
// without the move fields (hidden), the target reads nothing of the app, and
// the move's events follow the events rules (the app's owner and admins;
// never another account or a node).
func TestMoveIsolation(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	admin := h.Token(h.Owner())
	_, tokenA := h.User("a@example.test", "developer")
	_, tokenB := h.User("b@example.test", "developer")
	_, _, t1 := h.Node("node-one", hostA)
	n2, _, t2 := h.Node("node-two", hostB)
	app1 := deployedApp(t, h, tokenA, "app-one", 1)
	app2 := deployedApp(t, h, tokenB, "app-two", 2)
	h.MustOp(admin, "placement.set", map[string]any{"app": app1, "node": "node-one"})
	h.MustOp(admin, "placement.set", map[string]any{"app": app2, "node": "node-two"})
	h.MustOp(admin, "placement.set", map[string]any{"app": app1, "node": "node-two"})

	w := routerGet(h, "/api/collections/placements/records", t1)
	if body := w.Body.String(); w.Code != 200 || strings.Count(body, `"collectionName":"placements"`) != 1 || !strings.Contains(body, app1) ||
		strings.Contains(body, n2) || strings.Contains(body, "moving_to") || strings.Contains(body, "move_seq") || strings.Contains(body, "move_deadline") {
		t.Fatalf("source node's placements during a move: %s", body)
	}
	w = routerGet(h, "/api/collections/placements/records", t2)
	if body := w.Body.String(); w.Code != 200 || strings.Count(body, `"collectionName":"placements"`) != 1 || strings.Contains(body, app1) || strings.Contains(body, "moving_to") {
		t.Fatalf("target node's placements during a move: %s", body)
	}
	if _, ok, _ := desiredEntry(t, h, t2, app1); ok {
		t.Fatal("the target's desired document holds the moving app")
	}
	finishMove(t, h, t1, hostA, app1)
	h.MustOp(admin, "placement.set", map[string]any{"app": app1, "node": "node-one"})
	report(t, h, t2, fenceReport(t, h, hostB, app1, 2, "error"))
	for _, action := range []string{"placement.moved", "placement.move_aborted"} {
		filter := "/api/collections/events/records?filter=" + url.QueryEscape("action='"+action+"'")
		if n := listCount(t, h, filter, tokenA); n != 1 {
			t.Fatalf("the owner sees %d %s events", n, action)
		}
		if n := listCount(t, h, filter, admin); n != 1 {
			t.Fatalf("an admin sees %d %s events", n, action)
		}
		for _, token := range []string{tokenB, t1, t2} {
			if n := listCount(t, h, filter, token); n != 0 {
				t.Fatalf("another party sees %d %s events", n, action)
			}
		}
	}
}
