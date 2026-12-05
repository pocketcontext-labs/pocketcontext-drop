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
