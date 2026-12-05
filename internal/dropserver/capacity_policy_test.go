package dropserver_test

import (
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func TestCPUWeightPlacementAndDesiredEmission(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	admin := h.Token(h.Owner())
	_, dev := h.User("weights@example.test", "developer")

	n, _, tok := h.Node("weight-node", hostA)
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "weight-node", "pool": "shared"})

	// 2 host vCPUs, 4096 MiB RAM, 256 GiB disk, advertising cpuWeight.
	rep := reportOf(hostA)
	nib := rep["nibrunner"].(map[string]any)
	nib["capacity"] = map[string]any{"vcpuCount": 2, "memoryMib": 4096, "cacheBytes": 256 << 30}
	nib["allocatable"] = map[string]any{"vcpuCount": 0, "memoryMib": 256, "cacheBytes": 256 << 30}
	nib["versions"].(map[string]any)["cpuWeight"] = true
	if code, out := report(t, h, tok, rep); code != 200 {
		t.Fatalf("report %d: %v", code, out)
	}

	// Placing 5 single-vCPU 1x apps on a 2-vCPU host must succeed because CPU is
	// a proportional weight, not an allocated placement sum.
	var lastApp string
	for i := 0; i < 5; i++ {
		slug := "weight-app-" + string(rune('a'+i))
		id := deployedApp(t, h, dev, slug, byte(10+i))
		a := appRecord(t, h, id)
		a.Set("beta_digest", "d")
		a.Set("vcpu", 1)
		a.Set("memory_mib", 256)
		a.Set("disk_mib", 2048)
		if err := h.App.Save(a); err != nil {
			t.Fatal(err)
		}
		h.MustOp(admin, "placement.set", map[string]any{"app": id, "node": n})
		lastApp = id
	}

	// Promote the last app to 5x (2 vCPU, 1280 MiB) while allocatable.vcpuCount is 0
	// and allocatable.memoryMib is 256; static capacity (2 vCPU, 4096 MiB) must keep
	// it accepted with cpuWeight=500 and cpuQuarters=0.
	a := appRecord(t, h, lastApp)
	a.Set("vcpu", 2)
	a.Set("memory_mib", 1280)
	if err := h.App.Save(a); err != nil {
		t.Fatal(err)
	}
	h.MustOp(admin, "placement.set", map[string]any{"app": lastApp, "node": n})

	d, raw := desired(t, h, tok)
	if len(d.Rejected) != 0 || len(d.Apps) != 5 {
		t.Fatalf("expected 5 accepted apps with 0 rejected, got %d/%d: %s", len(d.Apps), len(d.Rejected), raw)
	}
	wantNib := a.GetString("nib_app_id")
	found := false
	for _, app := range d.Apps {
		if app.AppID == wantNib {
			found = true
			if app.Resources.CPUWeight != 500 || app.Resources.CPUQuarters != 0 || app.Resources.VCPU != 2 {
				t.Fatalf("expected cpuWeight=500 cpuQuarters=0 vcpu=2, got %+v", app.Resources)
			}
		} else if app.Resources.CPUWeight != 100 || app.Resources.CPUQuarters != 0 {
			t.Fatalf("expected 1x cpuWeight=100 cpuQuarters=0, got %+v", app.Resources)
		}
	}
	if !found {
		t.Fatalf("missing 5x app %s in desired", wantNib)
	}
}

func TestPeakBasedRAMOversubscriptionAndAlwaysRunningCap(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	admin := h.Token(h.Owner())
	_, dev := h.User("ram@example.test", "developer")

	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	n, _, tok := h.Node("ram-node", hostA)
	sendPeak := func(committed int) {
		t.Helper()
		rep := reportOf(hostA)
		nib := rep["nibrunner"].(map[string]any)
		nib["reportedAt"] = now.Format(time.RFC3339)
		nib["capacity"] = map[string]any{"vcpuCount": 8, "memoryMib": 4096, "cacheBytes": 256 << 30}
		nib["allocatable"] = map[string]any{"vcpuCount": 6, "memoryMib": 4096 - committed, "cacheBytes": 256 << 30}
		nib["guestMemory"] = map[string]any{"at": now.Unix(), "used_mib": min(committed, 300), "committed_mib": committed, "running_vms": 2}
		if code, out := report(t, h, tok, rep); code != 200 {
			t.Fatalf("report %d: %v", code, out)
		}
	}

	// 85% of 4096 MiB is 3481 MiB. With 24h peak committed = 704 MiB, a 4x app
	// (1024 MiB guest -> 1216 MiB VMM footprint) leaves 1561 MiB peak headroom,
	// allowing on-request apps to oversubscribe static 4096 MiB RAM.
	sendPeak(704)
	for i := 0; i < 5; i++ {
		slug := "onreq-" + string(rune('a'+i))
		id := newAppWith(t, h, dev, slug, map[string]any{"vcpu": 1, "memory_mib": 1024, "desired_state": "on-request"})
		h.MustOp(admin, "placement.set", map[string]any{"app": id, "node": n})
	}

	// Raising 24h peak committed to 2500 MiB means 2500 + 1216 = 3716 > 3481 (85%),
	// so another 4x on-request placement is refused with node_too_small.
	now = now.Add(time.Minute)
	sendPeak(2500)
	overPeak := newAppWith(t, h, dev, "over-peak", map[string]any{"vcpu": 1, "memory_mib": 1024, "desired_state": "on-request"})
	wantError(t, h.Op(admin, "placement.set", map[string]any{"app": overPeak, "node": n}), 409, dropapi.CodeNodeTooSmall)

	// Always-running apps never oversubscribe static capacity even on a quiet node.
	n2, _, tok2 := h.Node("running-node", hostB)
	rep2 := reportOf(hostB)
	nib2 := rep2["nibrunner"].(map[string]any)
	nib2["reportedAt"] = now.Format(time.RFC3339)
	nib2["capacity"] = map[string]any{"vcpuCount": 8, "memoryMib": 2048, "cacheBytes": 256 << 30}
	nib2["allocatable"] = map[string]any{"vcpuCount": 8, "memoryMib": 2048, "cacheBytes": 256 << 30}
	nib2["guestMemory"] = map[string]any{"at": now.Unix(), "used_mib": 0, "committed_mib": 0, "running_vms": 0}
	if code, out := report(t, h, tok2, rep2); code != 200 {
		t.Fatalf("report %d: %v", code, out)
	}
	r1 := newAppWith(t, h, dev, "run-1", map[string]any{"vcpu": 1, "memory_mib": 1024, "desired_state": "running"})
	r2 := newAppWith(t, h, dev, "run-2", map[string]any{"vcpu": 1, "memory_mib": 1024, "desired_state": "running"})
	r3 := newAppWith(t, h, dev, "run-3", map[string]any{"vcpu": 1, "memory_mib": 512, "desired_state": "running"})
	h.MustOp(admin, "placement.set", map[string]any{"app": r1, "node": n2})
	h.MustOp(admin, "placement.set", map[string]any{"app": r2, "node": n2})
	wantError(t, h.Op(admin, "placement.set", map[string]any{"app": r3, "node": n2}), 409, dropapi.CodeNodeTooSmall)
}

func TestDiskHardLimitOnPlacementResizeAndAutoResize(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	admin := h.Token(h.Owner())
	_, dev := h.User("disk@example.test", "developer")

	now := time.Date(2026, 12, 5, 13, 0, 0, 0, time.UTC)
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	n, _, tok := h.Node("disk-node", hostA)
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "disk-node", "pool": "shared"})

	// 36 GiB total cacheBytes -> 12 GiB (12288 MiB) usable after the 24 GiB reserve.
	sendNode := func(freeGiB int64, apps ...map[string]any) {
		t.Helper()
		rep := reportOf(hostA, apps...)
		nib := rep["nibrunner"].(map[string]any)
		nib["reportedAt"] = now.Format(time.RFC3339)
		nib["versions"].(map[string]any)["localVolumeResize"] = true
		nib["versions"].(map[string]any)["cpuWeight"] = true
		nib["capacity"] = map[string]any{"vcpuCount": 8, "memoryMib": 16384, "cacheBytes": int64(36) << 30}
		nib["allocatable"] = map[string]any{"vcpuCount": 8, "memoryMib": 16384, "cacheBytes": freeGiB << 30}
		if code, out := report(t, h, tok, rep); code != 200 {
			t.Fatalf("report %d: %v", code, out)
		}
	}
	sendNode(20)

	// Place a 4x app (8 GiB disk + 1 GiB RAM snapshot = 9 GiB <= 12 GiB usable).
	first := deployedApp(t, h, dev, "disk-first", 1)
	a1 := appRecord(t, h, first)
	a1.Set("official_product", "atlas")
	a1.Set("memory_mib", 1024)
	a1.Set("disk_mib", 8192)
	if err := h.App.Save(a1); err != nil {
		t.Fatal(err)
	}
	h.MustOp(admin, "placement.set", map[string]any{"app": first, "node": n})

	// Even after archiving first, its volume still occupies 9 GiB on disk, so a
	// second 2x app (4 GiB + 0.5 GiB = 4.5 GiB -> 13.5 GiB > 12 GiB) is refused.
	h.MustOp(dev, "app.archive", map[string]any{"app": first})
	second := deployedApp(t, h, dev, "disk-second", 2)
	a2 := appRecord(t, h, second)
	a2.Set("memory_mib", 512)
	a2.Set("disk_mib", 4096)
	if err := h.App.Save(a2); err != nil {
		t.Fatal(err)
	}
	wantError(t, h.Op(admin, "placement.set", map[string]any{"app": second, "node": n}), 409, dropapi.CodeNodeTooSmall)

	// Restore first, then try manual resize to 6x (12 GiB + 1.5 GiB = 13.5 GiB > 12 GiB): refused.
	h.MustOp(dev, "app.restore", map[string]any{"app": first})
	wantError(t, h.Op(dev, "app.resize", map[string]any{"app": first, "multiplier": 6}), 409, "no_capacity")

	// Try 80% auto-scale on first (4x -> 5x needs 10 GiB + 1.25 GiB = 11.25 GiB <= 12 GiB,
	// BUT allocatable free disk is only 4 GiB < 10 GiB target): must NOT trigger auto-resize.
	now = now.Add(time.Minute)
	nibID := a1.GetString("nib_app_id")
	dep := nibID + "-dep-" + a1.GetString("deployment_seq")
	ar := appReport(nibID, dep, "running")
	total8GiB := int64(8192) << 20
	ar["volumeUsage"] = map[string]any{"totalBytes": total8GiB, "usedBytes": (total8GiB * 85) / 100, "measuredAt": now.Format(time.RFC3339Nano)}
	sendNode(4, ar)
	detail := h.MustOp(dev, "app.get", map[string]any{"app": first})["app"].(map[string]any)
	if detail["disk_resize"] != nil {
		t.Fatalf("auto-resize should be blocked when free disk < target size, got %+v", detail["disk_resize"])
	}
}

func TestPrivateTieredCreditBillingUnits(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, dev := h.User("tiered-billing@example.test", "developer")

	// Create two private_tiered apps: 3x (768 MiB, 1 vCPU) and 6x (1536 MiB, 2 vCPU).
	id3 := newApp(t, h, dev, "tiered-3x")
	a3 := appRecord(t, h, id3)
	a3.Set("private_tiered", true)
	a3.Set("vcpu", 1)
	a3.Set("memory_mib", 768)
	a3.Set("disk_mib", 6144)
	if err := h.App.Save(a3); err != nil {
		t.Fatal(err)
	}
	seedRelease(t, h, dev, id3, droptest.ELF(4096, 31), true)

	id6 := newApp(t, h, dev, "tiered-6x")
	a6 := appRecord(t, h, id6)
	a6.Set("private_tiered", true)
	a6.Set("vcpu", 2)
	a6.Set("memory_mib", 1536)
	a6.Set("disk_mib", 12288)
	if err := h.App.Save(a6); err != nil {
		t.Fatal(err)
	}
	seedRelease(t, h, dev, id6, droptest.ELF(4096, 32), true)

	checkUnits := func(id string, want int) {
		t.Helper()
		rec := appRecord(t, h, id)
		dep := rec.GetString("nib_app_id") + "-dep-" + rec.GetString("deployment_seq")
		var units int
		if err := h.App.DB().NewQuery("SELECT units FROM drop_credit_executions WHERE app={:app} AND deployment={:dep}").
			Bind(dbx.Params{"app": id, "dep": dep}).Row(&units); err != nil {
			t.Fatalf("query units for %s: %v", id, err)
		}
		if units != want {
			t.Fatalf("app %s: expected units=%d, got %d", id, want, units)
		}
	}
	checkUnits(id3, 3)
	checkUnits(id6, 6)

	// Verify credits.get reports state.active_rate = 3 + 6 = 9 and per-app tier_rate.
	credits := h.MustOp(dev, "credits.get", nil)
	state := credits["state"].(map[string]any)
	if got := int(num(state["active_rate"])); got != 9 {
		t.Fatalf("expected active_rate=9, got %d (%v)", got, credits)
	}
}
