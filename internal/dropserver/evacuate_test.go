package dropserver_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func reportEvacNode(t *testing.T, h *droptest.Hosted, nodeTok, hostID string, memMib int, versions map[string]any, now time.Time) {
	t.Helper()
	if versions == nil {
		versions = map[string]any{
			dropapi.CustomPublicIngress: true,
			"cpuWeight":                 true,
			"cpuQuarterQuota":           true,
		}
	}
	rep := dropapi.Report{
		Schema:           dropapi.ReportSchema,
		HostID:           hostID,
		AgentVersion:     "0.51.1",
		DesiredSeq:       1,
		AcceptedRevision: "drop-1-abcdef123456",
		Nibrunner: &dropapi.HostReport{
			State:       "ready",
			ReportedAt:  now.UTC().Format(time.RFC3339),
			Capacity:    map[string]any{"vcpuCount": 8, "memoryMib": memMib, "cacheBytes": 200 << 30},
			Allocatable: map[string]any{"vcpuCount": 8, "memoryMib": memMib, "cacheBytes": 180 << 30},
			Versions:    versions,
		},
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	w := h.Request(http.MethodPost, dropapi.AgentReportRoute, nodeTok, string(raw))
	if w.Code != http.StatusOK {
		t.Fatalf("report %s: %d %s", hostID, w.Code, w.Body)
	}
}

func makeEvacApp(t *testing.T, h *droptest.Hosted, ownerID, slug string, memMib int, withRelease bool, archived bool) string {
	t.Helper()
	appID := newApp(t, h, h.Token(h.Owner()), slug)
	rec, err := h.App.FindRecordById("apps", appID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Set("owner", ownerID)
	rec.Set("memory_mib", memMib)
	rec.Set("vcpu", 1)
	rec.Set("disk_mib", 2048)
	rec.Set("desired_state", appspec.StateOnRequest)
	rec.Set("archived", archived)
	if withRelease {
		relCol, err := h.App.FindCachedCollectionByNameOrId("releases")
		if err != nil {
			t.Fatal(err)
		}
		rel := core.NewRecord(relCol)
		rel.Set("app", appID)
		rel.Set("sha256", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		rel.Set("size_bytes", 4096)
		rel.Set("s3_key", "releases/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		rel.Set("created_by", ownerID)
		if err := h.App.Save(rel); err != nil {
			t.Fatal(err)
		}
		rec.Set("current_release", rel.Id)
	}
	if err := h.App.Save(rec); err != nil {
		t.Fatal(err)
	}
	return appID
}

func TestNodeEvacuateMaintenanceDryRunAndLive(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	now := time.Now().UTC().Truncate(time.Second)
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	owner := h.Token(h.Owner())
	userRec, userTok := h.User("evac-user@example.test", "user")
	_, devTok := h.User("evac-dev@example.test", "developer")

	srcID, _, srcTok := h.Node("node-src", "host-src")
	dstID, _, dstTok := h.Node("node-dst", "host-dst")
	h.MustOp(owner, "node.set_pool", map[string]any{"node": "node-src", "pool": "shared"})
	h.MustOp(owner, "node.set_pool", map[string]any{"node": "node-dst", "pool": "shared"})

	reportEvacNode(t, h, srcTok, "host-src", 8192, nil, now)
	// Target has 1024 MiB total: fits two 512 MiB apps, third 512 MiB app gets no_capacity.
	reportEvacNode(t, h, dstTok, "host-dst", 1024, nil, now)

	// Non-admins and node tokens are denied.
	wantError(t, h.Op(userTok, "node.evacuate", map[string]any{"node": "node-src", "dry_run": true}), 403, dropapi.CodeForbidden)
	wantError(t, h.Op(devTok, "node.evacuate", map[string]any{"node": "node-src", "dry_run": true}), 403, dropapi.CodeForbidden)
	wantError(t, h.Op(srcTok, "node.evacuate", map[string]any{"node": "node-src", "dry_run": true}), 403, dropapi.CodeForbidden)

	// Place 5 apps on node-src (sorted by slug: alpha, bravo, charlie, delta, echo):
	// - alpha: 512 MiB, with release -> fenced move
	// - bravo: 512 MiB, no release -> immediate move
	// - charlie: 512 MiB, with release -> no_capacity (alpha + bravo fill 1024 MiB)
	// - delta: archived -> skipped (archived)
	// - echo: pending disk resize -> skipped (resize_in_progress)
	appAlpha := makeEvacApp(t, h, userRec.Id, "alpha-app", 512, true, false)
	appBravo := makeEvacApp(t, h, userRec.Id, "bravo-app", 512, false, false)
	appCharlie := makeEvacApp(t, h, userRec.Id, "charlie-app", 512, true, false)
	appDelta := makeEvacApp(t, h, userRec.Id, "delta-app", 256, true, false)
	appEcho := makeEvacApp(t, h, userRec.Id, "echo-app", 256, true, false)

	for _, id := range []string{appAlpha, appBravo, appCharlie, appDelta, appEcho} {
		h.MustOp(owner, "placement.set", map[string]any{"app": id, "node": "node-src"})
	}
	// Mark delta archived and echo pending local disk resize after placement.
	deltaRec, _ := h.App.FindRecordById("apps", appDelta)
	deltaRec.Set("archived", true)
	if err := h.App.Save(deltaRec); err != nil {
		t.Fatal(err)
	}
	echoRec, _ := h.App.FindRecordById("apps", appEcho)
	echoRec.Set("local_resize", map[string]any{
		"id":         "0123456789abcdef0123456789abcdef",
		"node":       srcID,
		"generation": 1,
		"source_mib": 2048,
		"target":     2,
		"outcome":    "pending",
	})
	if err := h.App.Save(echoRec); err != nil {
		t.Fatal(err)
	}
	// Sync desired_hash after direct test-fixture edits before checking dry_run neutrality.
	h.MustOp(owner, "node.set_state", map[string]any{"node": "node-src", "state": "active"})

	srcSeqBefore := seqOf(t, h, srcID)
	dstSeqBefore := seqOf(t, h, dstID)

	// 1. Dry-run previews cumulative capacity without mutating anything.
	dry := decodeMap[dropapi.NodeEvacuateResult](t, h.MustOp(owner, "node.evacuate", map[string]any{
		"node":    "node-src",
		"dry_run": true,
	}))
	if dry.Mode != "maintenance" || !dry.DryRun || dry.Drained || dry.NodeState != dropapi.NodeActive {
		t.Fatalf("unexpected dry_run header: %+v", dry)
	}
	if dry.Summary.Total != 5 || dry.Summary.Moving != 1 || dry.Summary.Moved != 1 || dry.Summary.Skipped != 3 {
		t.Fatalf("unexpected dry_run summary: %+v items=%+v", dry.Summary, dry.Items)
	}
	bySlug := map[string]dropapi.NodeEvacuateItem{}
	for _, it := range dry.Items {
		bySlug[it.Slug] = it
	}
	if bySlug["alpha-app"].Action != "would_move" || bySlug["alpha-app"].TargetNode != dstID {
		t.Fatalf("alpha dry_run: %+v", bySlug["alpha-app"])
	}
	if bySlug["bravo-app"].Action != "would_move" || bySlug["bravo-app"].TargetNode != dstID {
		t.Fatalf("bravo dry_run: %+v", bySlug["bravo-app"])
	}
	if bySlug["charlie-app"].Action != "skipped" || bySlug["charlie-app"].Reason != "no_capacity" {
		t.Fatalf("charlie dry_run (cumulative capacity): %+v", bySlug["charlie-app"])
	}
	if bySlug["delta-app"].Action != "skipped" || bySlug["delta-app"].Reason != "archived" {
		t.Fatalf("delta dry_run: %+v", bySlug["delta-app"])
	}
	if bySlug["echo-app"].Action != "skipped" || bySlug["echo-app"].Reason != "resize_in_progress" {
		t.Fatalf("echo dry_run: %+v", bySlug["echo-app"])
	}
	// Verify zero state mutation from dry_run.
	if seqOf(t, h, srcID) != srcSeqBefore || seqOf(t, h, dstID) != dstSeqBefore {
		t.Fatalf("dry_run bumped desired_seq: src %d->%d dst %d->%d", srcSeqBefore, seqOf(t, h, srcID), dstSeqBefore, seqOf(t, h, dstID))
	}
	srcRec, _ := h.App.FindRecordById(dropapi.NodeCollection, srcID)
	if srcRec.GetString("state") != dropapi.NodeActive {
		t.Fatalf("dry_run changed source state to %q", srcRec.GetString("state"))
	}
	if p := placementRecord(t, h, appAlpha); p.GetString("node") != srcID || p.GetString("moving_to") != "" {
		t.Fatalf("dry_run mutated alpha placement: node=%s moving_to=%s", p.GetString("node"), p.GetString("moving_to"))
	}
	if p := placementRecord(t, h, appBravo); p.GetString("node") != srcID {
		t.Fatalf("dry_run mutated bravo placement: node=%s", p.GetString("node"))
	}

	// 2. Live maintenance evacuation drains node-src and moves alpha (fenced) + bravo (immediate).
	live := decodeMap[dropapi.NodeEvacuateResult](t, h.MustOp(owner, "node.evacuate", map[string]any{
		"node": "node-src",
	}))
	if live.Mode != "maintenance" || live.DryRun || !live.Drained || live.NodeState != dropapi.NodeDraining {
		t.Fatalf("unexpected live header: %+v", live)
	}
	if live.Summary.Total != 5 || live.Summary.Moving != 1 || live.Summary.Moved != 1 || live.Summary.Skipped != 3 {
		t.Fatalf("unexpected live summary: %+v items=%+v", live.Summary, live.Items)
	}
	liveBySlug := map[string]dropapi.NodeEvacuateItem{}
	for _, it := range live.Items {
		liveBySlug[it.Slug] = it
	}
	if liveBySlug["alpha-app"].Action != "moving" || liveBySlug["alpha-app"].MoveSeq != 1 || liveBySlug["alpha-app"].TargetNode != dstID {
		t.Fatalf("alpha live: %+v", liveBySlug["alpha-app"])
	}
	if liveBySlug["bravo-app"].Action != "moved" || liveBySlug["bravo-app"].TargetNode != dstID {
		t.Fatalf("bravo live: %+v", liveBySlug["bravo-app"])
	}
	if liveBySlug["charlie-app"].Action != "skipped" || liveBySlug["charlie-app"].Reason != "no_capacity" {
		t.Fatalf("charlie live: %+v", liveBySlug["charlie-app"])
	}

	srcRec, _ = h.App.FindRecordById(dropapi.NodeCollection, srcID)
	if srcRec.GetString("state") != dropapi.NodeDraining {
		t.Fatalf("source state = %q, want draining", srcRec.GetString("state"))
	}
	pAlpha := placementRecord(t, h, appAlpha)
	if pAlpha.GetString("node") != srcID || pAlpha.GetString("moving_to") != dstID || pAlpha.GetInt("move_seq") != 1 {
		t.Fatalf("alpha placement after evacuate: node=%s moving_to=%s seq=%d", pAlpha.GetString("node"), pAlpha.GetString("moving_to"), pAlpha.GetInt("move_seq"))
	}
	pBravo := placementRecord(t, h, appBravo)
	if pBravo.GetString("node") != dstID || pBravo.GetInt("generation") != 2 {
		t.Fatalf("bravo placement after evacuate: node=%s gen=%d", pBravo.GetString("node"), pBravo.GetInt("generation"))
	}

	// 3. Re-running maintenance evacuate skips alpha with move_in_progress.
	again := decodeMap[dropapi.NodeEvacuateResult](t, h.MustOp(owner, "node.evacuate", map[string]any{
		"node":    "node-src",
		"dry_run": true,
	}))
	for _, it := range again.Items {
		if it.Slug == "alpha-app" && (it.Action != "skipped" || it.Reason != "move_in_progress") {
			t.Fatalf("expected alpha skipped with move_in_progress, got %+v", it)
		}
	}

	// 4. Maintenance preconditions: refuses offline source and disabled source.
	now = now.Add(5 * time.Minute)
	wantError(t, h.Op(owner, "node.evacuate", map[string]any{"node": "node-src"}), 409, "node_offline")
	h.MustOp(owner, "node.set_state", map[string]any{"node": "node-src", "state": "disabled"})
	wantError(t, h.Op(owner, "node.evacuate", map[string]any{"node": "node-src"}), 409, dropapi.CodeNodeDisabled)
}

func TestNodeEvacuateEmergencyDeadNodeAndStaleHoldingIgnored(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	now := time.Now().UTC().Truncate(time.Second)
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	owner := h.Token(h.Owner())
	userRec, _ := h.User("dead-user@example.test", "user")

	deadID, _, deadTok := h.Node("node-dead", "host-dead")
	liveID, _, liveTok := h.Node("node-live", "host-live")
	h.MustOp(owner, "node.set_pool", map[string]any{"node": "node-live", "pool": "shared"})

	reportEvacNode(t, h, deadTok, "host-dead", 4096, nil, now)
	reportEvacNode(t, h, liveTok, "host-live", 4096, nil, now)

	appActive := makeEvacApp(t, h, userRec.Id, "active-survives", 512, true, false)
	appMoving := makeEvacApp(t, h, userRec.Id, "stuck-moving", 512, true, false)
	appArchived := makeEvacApp(t, h, userRec.Id, "archived-clears", 512, true, false)

	for _, id := range []string{appActive, appMoving, appArchived} {
		h.MustOp(owner, "placement.set", map[string]any{"app": id, "node": "node-dead"})
	}
	// Put appMoving into a stuck mid-move state (moving_to=liveID) while node-dead dies.
	h.MustOp(owner, "placement.set", map[string]any{"app": appMoving, "node": "node-live"})
	archRec, _ := h.App.FindRecordById("apps", appArchived)
	archRec.Set("archived", true)
	if err := h.App.Save(archRec); err != nil {
		t.Fatal(err)
	}

	// Insert a stale drop_node_holdings row for node-dead holding appActive.
	activeRec, _ := h.App.FindRecordById("apps", appActive)
	activeNib := activeRec.GetString("nib_app_id")
	if _, err := h.App.DB().NewQuery("INSERT INTO drop_node_holdings(node, nib, deployment) VALUES({:n}, {:nib}, {:dep})").
		Bind(dbx.Params{"n": deadID, "nib": activeNib, "dep": activeNib + "-dep-1"}).Execute(); err != nil {
		t.Fatal(err)
	}

	// Strict fail-closed safety preconditions:
	// 1) Wrong confirm_node
	wantError(t, h.Op(owner, "node.evacuate", map[string]any{
		"node": "node-dead", "emergency": true, "confirm_node": "wrong", "confirm_fenced": true,
	}), 400, dropapi.CodeInvalidInput)
	// 2) confirm_fenced false
	wantError(t, h.Op(owner, "node.evacuate", map[string]any{
		"node": "node-dead", "emergency": true, "confirm_node": "node-dead", "confirm_fenced": false,
	}), 400, dropapi.CodeInvalidInput)
	// 3) Source not disabled yet
	wantError(t, h.Op(owner, "node.evacuate", map[string]any{
		"node": "node-dead", "emergency": true, "confirm_node": "node-dead", "confirm_fenced": true,
	}), 409, "node_not_disabled")

	// Disable node-dead: still online within 90s window -> refused with node_online.
	h.MustOp(owner, "node.set_state", map[string]any{"node": "node-dead", "state": "disabled"})
	wantError(t, h.Op(owner, "node.evacuate", map[string]any{
		"node": "node-dead", "emergency": true, "confirm_node": "node-dead", "confirm_fenced": true,
	}), 409, "node_online")

	// Advance clock past online window; keep node-live online.
	now = now.Add(5 * time.Minute)
	reportEvacNode(t, h, liveTok, "host-live", 4096, nil, now)

	// Emergency dry_run previews reassignments + archived clearing without mutating.
	dry := decodeMap[dropapi.NodeEvacuateResult](t, h.MustOp(owner, "node.evacuate", map[string]any{
		"node":           "node-dead",
		"emergency":      true,
		"confirm_node":   "node-dead",
		"confirm_fenced": true,
		"dry_run":        true,
	}))
	if dry.Mode != "emergency" || !dry.DryRun || dry.Summary.Total != 3 || dry.Summary.Reassigned != 2 || dry.Summary.ClearedArchived != 1 {
		t.Fatalf("unexpected emergency dry_run: %+v", dry)
	}
	if p := placementRecord(t, h, appActive); p.GetString("node") != deadID {
		t.Fatalf("emergency dry_run mutated placement: %s", p.GetString("node"))
	}

	// Execute emergency evacuation onto node-live.
	execRes := decodeMap[dropapi.NodeEvacuateResult](t, h.MustOp(owner, "node.evacuate", map[string]any{
		"node":           "node-dead",
		"target_node":    "node-live",
		"emergency":      true,
		"confirm_node":   "node-dead",
		"confirm_fenced": true,
	}))
	if execRes.Mode != "emergency" || execRes.DryRun || execRes.Summary.Total != 3 || execRes.Summary.Reassigned != 2 || execRes.Summary.ClearedArchived != 1 || execRes.Summary.Skipped != 0 {
		t.Fatalf("unexpected emergency exec result: %+v", execRes)
	}

	// Verify active + previously-moving apps are reassigned cleanly on node-live with moving_to cleared.
	for _, id := range []string{appActive, appMoving} {
		p := placementRecord(t, h, id)
		if p.GetString("node") != liveID || p.GetString("moving_to") != "" || p.GetInt("generation") < 2 {
			t.Fatalf("reassigned placement %s: node=%s moving_to=%s gen=%d", id, p.GetString("node"), p.GetString("moving_to"), p.GetInt("generation"))
		}
	}
	// Verify archived placement was deleted so node.delete is unblocked.
	if _, err := h.App.FindFirstRecordByData("placements", "app", appArchived); err == nil {
		t.Fatalf("archived app placement was not cleared")
	}

	// Verify stale drop_node_holdings row from the DISABLED dead node does NOT hold appActive stopped on node-live!
	w := h.Request(http.MethodGet, dropapi.AgentDesiredRoute, liveTok, "")
	if w.Code != http.StatusOK {
		t.Fatalf("desired on node-live: %d %s", w.Code, w.Body)
	}
	var desired dropapi.Desired
	if err := json.Unmarshal(w.Body.Bytes(), &desired); err != nil {
		t.Fatal(err)
	}
	foundActive := false
	for _, da := range desired.Apps {
		if da.AppID == activeNib {
			foundActive = true
			if da.DesiredState != appspec.StateOnRequest {
				t.Fatalf("stale holding from disabled dead node kept %s in state %q, want %q", activeNib, da.DesiredState, appspec.StateOnRequest)
			}
		}
	}
	if !foundActive {
		t.Fatalf("reassigned app %s missing from node-live desired document: %+v", activeNib, desired.Apps)
	}

	// Verify node-dead now has 0 apps and can be deleted cleanly!
	delRes := h.MustOp(owner, "node.delete", map[string]any{"node": deadID, "confirm_name": "node-dead"})
	if delRes["deleted"] != true {
		t.Fatalf("expected node-dead deletable after emergency evacuate, got %+v", delRes)
	}
}
