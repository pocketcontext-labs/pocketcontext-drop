package dropserver_test

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/leakscan"
)

func postCapacityReport(t *testing.T, h *droptest.Hosted, nodeTok, hostID string, capMemMiB int, capDiskGiB, freeDiskGiB int64, guestMem *dropapi.GuestMemory, metrics *dropapi.HostMetrics, now time.Time) *httptest.ResponseRecorder {
	t.Helper()
	if freeDiskGiB < 0 {
		freeDiskGiB = capDiskGiB
	}
	rep := dropapi.Report{
		Schema:           dropapi.ReportSchema,
		HostID:           hostID,
		AgentVersion:     "0.53.1",
		DesiredSeq:       1,
		AcceptedRevision: "drop-1-abcdef123456",
		Nibrunner: &dropapi.HostReport{
			State:       "ready",
			ReportedAt:  now.UTC().Format(time.RFC3339),
			Capacity:    map[string]any{"vcpuCount": 8, "memoryMib": capMemMiB, "cacheBytes": capDiskGiB << 30},
			Allocatable: map[string]any{"vcpuCount": 8, "memoryMib": capMemMiB, "cacheBytes": freeDiskGiB << 30},
			Versions:    map[string]any{"cpuWeight": true, dropapi.CustomPublicIngress: true},
			GuestMemory: guestMem,
			Metrics:     metrics,
		},
		Apps: []dropapi.AppReport{},
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	return h.Request(http.MethodPost, dropapi.AgentReportRoute, nodeTok, string(raw))
}

func TestNodeWakeNoRoomAndCounterReset(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	ownerTok := h.Token(h.Owner())
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	nodeTok := authNodeForMemoryTest(t, h, ownerTok, "cap-node", "host-cap-1")
	avail := int64(512)

	// 1. Baseline report with 0 refusals -> no incident.
	w := postCapacityReport(t, h, nodeTok, "host-cap-1", 4096, 100, 90, nil, &dropapi.HostMetrics{
		SlotsUsed: 1, SlotsTotal: 100, MemoryAvailableMiB: &avail, WakeRefusalsNoRoom: 0, StartRefusalsNoRoom: 0,
	}, now)
	if w.Code != http.StatusOK {
		t.Fatalf("baseline report: %d %s", w.Code, w.Body)
	}
	inc0 := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"kind": "node_wake_no_room"}))
	if len(inc0.Incidents) != 0 {
		t.Fatalf("expected 0 node_wake_no_room incidents, got %+v", inc0.Incidents)
	}

	// 2. Wake refusal increments 0 -> 2 -> sticky critical incident opens.
	now = now.Add(30 * time.Second)
	w = postCapacityReport(t, h, nodeTok, "host-cap-1", 4096, 100, 90, nil, &dropapi.HostMetrics{
		SlotsUsed: 1, SlotsTotal: 100, MemoryAvailableMiB: &avail, WakeRefusalsNoRoom: 2, StartRefusalsNoRoom: 0,
	}, now)
	if w.Code != http.StatusOK {
		t.Fatalf("wake refusal report: %d %s", w.Code, w.Body)
	}
	inc1 := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"origin": "platform", "status": "open", "kind": "node_wake_no_room",
	}))
	if len(inc1.Incidents) != 1 || inc1.Incidents[0].Severity != dropapi.IncidentSeverityCritical {
		t.Fatalf("expected 1 critical node_wake_no_room incident, got %+v", inc1.Incidents)
	}

	// 3. Steady report (still 2) -> stays open (sticky).
	now = now.Add(30 * time.Second)
	postCapacityReport(t, h, nodeTok, "host-cap-1", 4096, 100, 90, nil, &dropapi.HostMetrics{
		SlotsUsed: 1, SlotsTotal: 100, MemoryAvailableMiB: &avail, WakeRefusalsNoRoom: 2, StartRefusalsNoRoom: 0,
	}, now)
	incSticky := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "node_wake_no_room",
	}))
	if len(incSticky.Incidents) != 1 {
		t.Fatalf("expected node_wake_no_room to remain sticky open, got %+v", incSticky.Incidents)
	}

	// 4. nibrunnerd restarts (counter resets 2 -> 1 wake, 0 -> 1 start) -> 24h totals become 3 wake, 1 start.
	now = now.Add(30 * time.Second)
	postCapacityReport(t, h, nodeTok, "host-cap-1", 4096, 100, 90, nil, &dropapi.HostMetrics{
		SlotsUsed: 1, SlotsTotal: 100, MemoryAvailableMiB: &avail, WakeRefusalsNoRoom: 1, StartRefusalsNoRoom: 1,
	}, now)
	nodes := decodeMap[dropapi.NodeList](t, h.MustOp(ownerTok, "node.list", map[string]any{}))
	if len(nodes.Nodes) != 1 || nodes.Nodes[0].Pressure == nil {
		t.Fatalf("expected node pressure in node.list, got %+v", nodes.Nodes)
	}
	p := nodes.Nodes[0].Pressure
	if p.WakeRefusals24h != 3 || p.StartRefusals24h != 1 {
		t.Fatalf("expected wake=3 start=1 refusals in 24h after counter reset, got %+v", p)
	}
	if p.MemoryAvailableMiB == nil || *p.MemoryAvailableMiB != 512 {
		t.Fatalf("expected memory_available_mib=512, got %+v", p.MemoryAvailableMiB)
	}
}

func TestNodeCapacityPressureIncidentsAndAutoResolve(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	ownerTok := h.Token(h.Owner())
	userRec, _ := h.User("cap-user@example.test", "user")
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	nodeTok := authNodeForMemoryTest(t, h, ownerTok, "press-node", "host-press-1")

	// 0. Place a nominal 16 GiB app on a 100 GiB disk with 90 GiB real free (10% real used) -> NO disk pressure incident (thin provisioning).
	postCapacityReport(t, h, nodeTok, "host-press-1", 4096, 100, 90, nil, &dropapi.HostMetrics{SlotsUsed: 0, SlotsTotal: 20}, now)
	createAndPlaceCapacityApp(t, h, ownerTok, userRec.Id, "disk-heavy-app", "press-node", 256, 16384)
	diskNone := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"status": "open", "kind": "node_disk_pressure"}))
	if len(diskNone.Incidents) != 0 {
		t.Fatalf("expected 0 node_disk_pressure incidents when real disk is only 10%% used, got %+v", diskNone.Incidents)
	}

	// 1. RAM 24h peak at 78% -> warning node_memory_pressure; slots 16/20 -> warning node_slots_low; real disk 75% (25/100 GiB free) -> warning node_disk_pressure.
	now = now.Add(30 * time.Second)
	postCapacityReport(t, h, nodeTok, "host-press-1", 4096, 100, 25, &dropapi.GuestMemory{
		At: now.Unix(), UsedMiB: 2000, CommittedMiB: 3195, RunningVMs: 4,
	}, &dropapi.HostMetrics{SlotsUsed: 16, SlotsTotal: 20}, now)

	memInc := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"status": "open", "kind": "node_memory_pressure"}))
	if len(memInc.Incidents) != 1 || memInc.Incidents[0].Severity != dropapi.IncidentSeverityWarning {
		t.Fatalf("expected warning node_memory_pressure at 78%%, got %+v", memInc.Incidents)
	}
	slotInc := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"status": "open", "kind": "node_slots_low"}))
	if len(slotInc.Incidents) != 1 || slotInc.Incidents[0].Severity != dropapi.IncidentSeverityWarning {
		t.Fatalf("expected warning node_slots_low at 16/20, got %+v", slotInc.Incidents)
	}
	diskInc := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"status": "open", "kind": "node_disk_pressure"}))
	if len(diskInc.Incidents) != 1 || diskInc.Incidents[0].Severity != dropapi.IncidentSeverityWarning {
		t.Fatalf("expected warning node_disk_pressure at 75%% real disk, got %+v", diskInc.Incidents)
	}

	// 2. RAM peak climbs to 88% -> critical; slots 19/20 -> critical; real disk 85% (15/100 GiB free) -> critical.
	now = now.Add(30 * time.Second)
	postCapacityReport(t, h, nodeTok, "host-press-1", 4096, 100, 15, &dropapi.GuestMemory{
		At: now.Unix(), UsedMiB: 2500, CommittedMiB: 3605, RunningVMs: 5,
	}, &dropapi.HostMetrics{SlotsUsed: 19, SlotsTotal: 20}, now)
	memInc = decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"status": "open", "kind": "node_memory_pressure"}))
	if len(memInc.Incidents) != 1 || memInc.Incidents[0].Severity != dropapi.IncidentSeverityCritical {
		t.Fatalf("expected critical node_memory_pressure at 88%%, got %+v", memInc.Incidents)
	}
	slotInc = decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"status": "open", "kind": "node_slots_low"}))
	if len(slotInc.Incidents) != 1 || slotInc.Incidents[0].Severity != dropapi.IncidentSeverityCritical {
		t.Fatalf("expected critical node_slots_low at 19/20, got %+v", slotInc.Incidents)
	}
	diskInc = decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"status": "open", "kind": "node_disk_pressure"}))
	if len(diskInc.Incidents) != 1 || diskInc.Incidents[0].Severity != dropapi.IncidentSeverityCritical {
		t.Fatalf("expected critical node_disk_pressure at 85%% real disk, got %+v", diskInc.Incidents)
	}

	// 3. Raising slotsTotal to 500 auto-resolves node_slots_low.
	now = now.Add(30 * time.Second)
	postCapacityReport(t, h, nodeTok, "host-press-1", 4096, 100, 15, nil, &dropapi.HostMetrics{SlotsUsed: 1, SlotsTotal: 500}, now)
	slotResolved := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"status": "open", "kind": "node_slots_low"}))
	if len(slotResolved.Incidents) != 0 {
		t.Fatalf("expected node_slots_low to auto-resolve after raising max_apps to 500, got %+v", slotResolved.Incidents)
	}

	// 4. Advance >24h with low RAM (25%) and real disk back to 50% used (50/100 GiB free) -> both auto-resolve.
	now = now.Add(25 * time.Hour)
	postCapacityReport(t, h, nodeTok, "host-press-1", 4096, 100, 50, &dropapi.GuestMemory{
		At: now.Unix(), UsedMiB: 500, CommittedMiB: 1024, RunningVMs: 2,
	}, &dropapi.HostMetrics{SlotsUsed: 1, SlotsTotal: 500}, now)
	for _, kind := range []string{"node_memory_pressure", "node_disk_pressure"} {
		open := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{"status": "open", "kind": kind}))
		if len(open.Incidents) != 0 {
			t.Fatalf("expected %s to auto-resolve, got %+v", kind, open.Incidents)
		}
	}
}

func TestNodeSlotsEnforcementAndEvacuateDryRun(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	ownerTok := h.Token(h.Owner())
	userRec, _ := h.User("slot-user@example.test", "user")
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	srcTok := authNodeForMemoryTest(t, h, ownerTok, "slot-src", "host-slot-src")
	dstTok := authNodeForMemoryTest(t, h, ownerTok, "slot-dst", "host-slot-dst")

	// src has 100 slots, dst has only 2 slots (plenty of RAM/disk).
	postCapacityReport(t, h, srcTok, "host-slot-src", 65536, 400, 380, nil, &dropapi.HostMetrics{SlotsUsed: 0, SlotsTotal: 100}, now)
	postCapacityReport(t, h, dstTok, "host-slot-dst", 65536, 400, 380, nil, &dropapi.HostMetrics{SlotsUsed: 0, SlotsTotal: 2}, now)

	// Place 1 app on dst and 2 apps on src.
	createAndPlaceCapacityApp(t, h, ownerTok, userRec.Id, "dst-app-1", "slot-dst", 256, 2048)
	createAndPlaceCapacityApp(t, h, ownerTok, userRec.Id, "src-app-1", "slot-src", 256, 2048)
	createAndPlaceCapacityApp(t, h, ownerTok, userRec.Id, "src-app-2", "slot-src", 256, 2048)

	// Dry-run evacuation of slot-src -> slot-dst: only 1 of the 2 apps fits (dst has 1/2 slots used).
	dry := decodeMap[dropapi.NodeEvacuateResult](t, h.MustOp(ownerTok, "node.evacuate", map[string]any{
		"node": "slot-src", "target_node": "slot-dst", "dry_run": true,
	}))
	if dry.Summary.Total != 2 || (dry.Summary.Moving+dry.Summary.Moved) != 1 || dry.Summary.Skipped != 1 {
		t.Fatalf("expected 1 movable and 1 skipped due to slot limit, got %+v (items=%+v)", dry.Summary, dry.Items)
	}

	// Place a second app directly on dst -> succeeds (2/2 slots); a third fails with node_too_small.
	createAndPlaceCapacityApp(t, h, ownerTok, userRec.Id, "dst-app-2", "slot-dst", 256, 2048)
	extraID := makeEvacApp(t, h, userRec.Id, "dst-app-3", 256, false, false)
	wantError(t, h.Op(ownerTok, "placement.set", map[string]any{"app": extraID, "node": "slot-dst"}), 409, dropapi.CodeNodeTooSmall)
}

func TestFleetNoCapacityIncidentAndAutoResolve(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "probe.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: sock})
	ownerTok := h.Token(h.Owner())
	userRec, userTok := h.User("fleet-user@example.test", "user")
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	// Create a node whose 1/1 slot is already full.
	nodeTok := authNodeForMemoryTest(t, h, ownerTok, "tiny-node", "host-tiny-1")
	postCapacityReport(t, h, nodeTok, "host-tiny-1", 4096, 100, 90, nil, &dropapi.HostMetrics{SlotsUsed: 1, SlotsTotal: 1}, now)

	// Fund the user and publish an official catalog release so catalog.install hits automatic placement.
	if w := h.Op(ownerTok, "billing.adjust", map[string]any{
		"account": userRec.Id, "microcredits": 500000000,
	}, "fleet-cap-fund-1"); w.Status != http.StatusOK {
		t.Fatalf("billing.adjust: %d %s", w.Status, w.Raw)
	}
	digest := stageOfficialManifest(t, h, ln, ownerTok, "crew", "0.45.4-drop.4", droptest.ELF(4096, 17), json.RawMessage(validCrewManifest))
	h.MustOp(ownerTok, "catalog.publish", map[string]any{"sha256": digest})

	// Automatic placement fails with 409 no_capacity and opens critical fleet_no_capacity incident.
	w := h.Op(userTok, "catalog.install", map[string]any{"product": "crew", "name": "secret-private-workspace"})
	wantError(t, w, 409, "no_capacity")

	inc := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"origin": "platform", "status": "open", "kind": "fleet_no_capacity",
	}))
	if len(inc.Incidents) != 1 || inc.Incidents[0].Severity != dropapi.IncidentSeverityCritical {
		t.Fatalf("expected 1 critical fleet_no_capacity incident, got %+v", inc.Incidents)
	}
	raw, _ := json.Marshal(inc.Incidents[0])
	leakscan.Require(t, []leakscan.Sentinel{{Label: "workspace name", Value: "secret-private-workspace"}}, leakscan.Bytes("fleet_no_capacity", raw))

	// Raising max_apps on the node lets the next automatic placement succeed and auto-resolves fleet_no_capacity.
	now = now.Add(30 * time.Second)
	postCapacityReport(t, h, nodeTok, "host-tiny-1", 4096, 100, 90, nil, &dropapi.HostMetrics{SlotsUsed: 1, SlotsTotal: 500}, now)
	h.MustOp(userTok, "catalog.install", map[string]any{"product": "crew", "name": "now-fits"})
	resolved := decodeMap[dropapi.IncidentListResult](t, h.MustOp(ownerTok, "incident.list", map[string]any{
		"status": "open", "kind": "fleet_no_capacity",
	}))
	if len(resolved.Incidents) != 0 {
		t.Fatalf("expected fleet_no_capacity to auto-resolve after successful placement, got %+v", resolved.Incidents)
	}
}

func createAndPlaceCapacityApp(t *testing.T, h *droptest.Hosted, ownerTok, ownerID, slug, nodeName string, memMiB, diskMiB int) string {
	t.Helper()
	appID := makeEvacApp(t, h, ownerID, slug, memMiB, false, false)
	rec, err := h.App.FindRecordById("apps", appID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Set("disk_mib", diskMiB)
	if err := h.App.Save(rec); err != nil {
		t.Fatal(err)
	}
	h.MustOp(ownerTok, "placement.set", map[string]any{"app": appID, "node": nodeName})
	return appID
}
