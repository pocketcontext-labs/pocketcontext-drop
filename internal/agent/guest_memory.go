package agent

import (
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// NibRunner uses one measurement timestamp for all guests probed in a pass,
// but retains previous readings when a probe fails. Omit incomplete or mixed
// passes rather than interpreting unmeasured guests as unused memory.
func guestMemory(r *nibReported, now time.Time) *dropapi.GuestMemory {
	reported, err := time.Parse(time.RFC3339Nano, r.ReportedAt)
	if err != nil || reported.After(now) || now.Sub(reported) > StaleReport || r.State != "ready" || r.Instances == nil {
		return nil
	}
	var measuredAt time.Time
	var bytes uint64
	var fallbackCommitted int
	var count int
	for _, inst := range r.Instances {
		switch inst.State {
		case "idle", "stopped", "failed":
			continue
		case "running", "starting", "stopping", "unhealthy", "pending":
		default:
			return nil
		}
		c := inst.Compute
		if c == nil || c.UsedBytes == nil || *c.UsedBytes > c.TotalBytes || c.TotalBytes == 0 || c.TotalBytes > 1<<48 || count >= dropapi.MaxReportApps {
			return nil
		}
		at, err := time.Parse(time.RFC3339Nano, c.MeasuredAt)
		if err != nil || at.After(reported) || now.Sub(at) > StaleReport || (!measuredAt.IsZero() && !at.Equal(measuredAt)) {
			return nil
		}
		measuredAt = at
		bytes += *c.UsedBytes
		guestMiB := int((c.TotalBytes + (1 << 20) - 1) >> 20)
		fallbackCommitted += appspec.VMMemoryFootprintMiB(guestMiB)
		count++
	}
	if measuredAt.IsZero() {
		measuredAt = reported
	}
	var committedMiB int
	if count > 0 {
		_, capMem := r.capacity()
		_, allocMem := r.allocatable()
		if len(r.Capacity) > 0 && len(r.Allocatable) > 0 && capMem > allocMem {
			committedMiB = capMem - allocMem
		} else {
			committedMiB = fallbackCommitted
		}
	}
	return &dropapi.GuestMemory{
		At:           measuredAt.Unix(),
		UsedMiB:      int((bytes + (1 << 20) - 1) >> 20),
		CommittedMiB: committedMiB,
		RunningVMs:   count,
	}
}

func bytesToMiBCeil(b uint64) int {
	if b == 0 {
		return 0
	}
	const maxMiB = uint64(1 << 20)
	mib := (b + (1 << 20) - 1) >> 20
	if mib > maxMiB {
		mib = maxMiB
	}
	return int(mib)
}

func clampCounter(v uint64) int64 {
	const maxCounter = uint64(1) << 50
	if v > maxCounter {
		return int64(maxCounter)
	}
	return int64(v)
}

// appMemoryTelemetry converts one NibRunner instance's per-deployment cgroup v2
// memory telemetry (falling back to coarse guest /proc/meminfo on older hosts)
// into a validated drop.report/v1 AppMemoryTelemetry entry.
func appMemoryTelemetry(inst nibInstance) *dropapi.AppMemoryTelemetry {
	if m := inst.Memory; m != nil && m.MeasuredAt != "" {
		peakBytes := max(m.WindowPeakBytes, m.WorkingSetBytes)
		out := &dropapi.AppMemoryTelemetry{
			DeploymentID:        inst.DeploymentID,
			Source:              dropapi.MemorySourceCgroupV2,
			CurrentMiB:          bytesToMiBCeil(m.WorkingSetBytes),
			PeakMiB:             bytesToMiBCeil(peakBytes),
			LimitMiB:            bytesToMiBCeil(m.LimitBytes),
			OOMKills:            clampCounter(m.OOMKills),
			ThrashKills:         clampCounter(m.ThrashKills),
			MajorFaults:         clampCounter(m.MajorFaults),
			ActiveSampleSeconds: clampCounter(m.ActiveSampleSeconds),
			MeasuredAt:          m.MeasuredAt,
		}
		if out.Valid() {
			return out
		}
	}
	if c := inst.Compute; c != nil && c.UsedBytes != nil && c.TotalBytes > 0 && *c.UsedBytes <= c.TotalBytes && c.MeasuredAt != "" {
		used := bytesToMiBCeil(*c.UsedBytes)
		total := bytesToMiBCeil(c.TotalBytes)
		limit := max(64, total-32)
		if total < 96 {
			limit = total
		}
		out := &dropapi.AppMemoryTelemetry{
			DeploymentID: inst.DeploymentID,
			Source:       dropapi.MemorySourceGuestMeminfo,
			CurrentMiB:   used,
			PeakMiB:      used,
			LimitMiB:     limit,
			MeasuredAt:   c.MeasuredAt,
		}
		if out.Valid() {
			return out
		}
	}
	return nil
}
