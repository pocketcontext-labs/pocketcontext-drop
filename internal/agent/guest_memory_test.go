package agent

import (
	"testing"
	"time"
)

func TestCompleteConcurrentMemory(t *testing.T) {
	now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	used := uint64(1 << 19)
	reading := guestCompute{UsedBytes: &used, TotalBytes: 1 << 30, MeasuredAt: now.Format(time.RFC3339)}
	r := &nibReported{State: "ready", ReportedAt: now.Format(time.RFC3339), Instances: []nibInstance{
		{State: "running", Compute: &reading}, {State: "running", Compute: &reading}, {State: "idle", Compute: &reading},
	}}
	m := guestMemory(r, now)
	// Fallback VMM footprint for two 1024 MiB guests: 2 * (1024 + 64 + 128) = 2432 MiB.
	if m == nil || m.RunningVMs != 2 || m.UsedMiB != 1 || m.CommittedMiB != 2432 || m.At != now.Unix() {
		t.Fatalf("aggregate: %+v", m)
	}
	// When capacity and allocatable are present, CommittedMiB reflects capacity - allocatable.
	r.Capacity = []byte(`{"vcpuCount":8,"memoryMib":16384,"cacheBytes":0}`)
	r.Allocatable = []byte(`{"vcpuCount":6,"memoryMib":13952,"cacheBytes":0}`)
	if m := guestMemory(r, now); m == nil || m.CommittedMiB != 2432 {
		t.Fatalf("capacity-allocatable committed: %+v", m)
	}
	old := reading
	old.MeasuredAt = now.Add(-time.Second).Format(time.RFC3339)
	r.Instances[0].Compute = &old
	if guestMemory(r, now) != nil {
		t.Fatal("combined different measurement passes")
	}
	r.Instances[0].Compute = nil
	if guestMemory(r, now) != nil {
		t.Fatal("lost guest counted as zero")
	}
	r.Instances = []nibInstance{}
	if m := guestMemory(r, now); m == nil || m.RunningVMs != 0 || m.UsedMiB != 0 {
		t.Fatalf("idle snapshot: %+v", m)
	}
	if guestMemory(r, now.Add(2*time.Minute)) != nil {
		t.Fatal("stale snapshot")
	}
	r.Instances = nil
	if guestMemory(r, now) != nil {
		t.Fatal("missing instances reported as idle")
	}
}

func TestAppMemoryTelemetry(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	inst := nibInstance{
		AppID:        "d-123456789012345",
		DeploymentID: "d-123456789012345-dep-2",
		State:        "idle",
		Memory: &nibTenantMemory{
			WorkingSetBytes:     90 << 20,
			WindowPeakBytes:     140 << 20,
			DeploymentPeakBytes: 180 << 20,
			LimitBytes:          213 << 20,
			OOMKills:            1,
			ThrashKills:         0,
			MajorFaults:         420,
			ActiveSampleSeconds: 600,
			MeasuredAt:          now,
		},
	}
	got := appMemoryTelemetry(inst)
	if got == nil {
		t.Fatal("expected cgroup_v2 telemetry even while idle")
	}
	if got.Source != "cgroup_v2" || got.CurrentMiB != 90 || got.PeakMiB != 140 || got.LimitMiB != 213 || got.OOMKills != 1 || got.ActiveSampleSeconds != 600 {
		t.Fatalf("unexpected telemetry: %+v", got)
	}

	// Fallback to /proc/meminfo compute reading on older NibRunner hosts.
	used := uint64(64 << 20)
	legacy := nibInstance{
		AppID:        "d-123456789012345",
		DeploymentID: "d-123456789012345-dep-2",
		State:        "running",
		Compute: &guestCompute{
			UsedBytes:  &used,
			TotalBytes: 245 << 20,
			MeasuredAt: now,
		},
	}
	fb := appMemoryTelemetry(legacy)
	if fb == nil || fb.Source != "guest_meminfo" || fb.CurrentMiB != 64 || fb.PeakMiB != 64 || fb.LimitMiB != 213 {
		t.Fatalf("unexpected fallback telemetry: %+v", fb)
	}
}
