package dropapi

import "time"

// Memory telemetry sources reported by node agents.
const (
	MemorySourceCgroupV2     = "cgroup_v2"
	MemorySourceGuestMeminfo = "guest_meminfo"
)

// Rightsizing recommendation statuses.
const (
	MemoryStatusUpsize           = "upsize"
	MemoryStatusDownsize         = "downsize"
	MemoryStatusRightSized       = "right_sized"
	MemoryStatusInsufficientData = "insufficient_data"
)

// AppMemoryTelemetry carries privacy-safe per-app memory readings and monotonic
// cgroup v2 counters from NibRunner's reported.json to the Drop control plane.
type AppMemoryTelemetry struct {
	DeploymentID        string `json:"deploymentId"`
	Source              string `json:"source"`
	CurrentMiB          int    `json:"currentMib"`
	PeakMiB             int    `json:"peakMib"`
	LimitMiB            int    `json:"limitMib"`
	OOMKills            int64  `json:"oomKills"`
	ThrashKills         int64  `json:"thrashKills"`
	MajorFaults         int64  `json:"majorFaults"`
	ActiveSampleSeconds int64  `json:"activeSampleSeconds"`
	MeasuredAt          string `json:"measuredAt"`
}

// Valid checks that an agent-reported per-app memory snapshot has bounded,
// non-negative values and a valid RFC 3339 timestamp.
func (m *AppMemoryTelemetry) Valid() bool {
	if m == nil {
		return true
	}
	if m.Source != MemorySourceCgroupV2 && m.Source != MemorySourceGuestMeminfo {
		return false
	}
	if m.CurrentMiB < 0 || m.CurrentMiB > 1<<20 || m.PeakMiB < 0 || m.PeakMiB > 1<<20 || m.LimitMiB < 0 || m.LimitMiB > 1<<20 {
		return false
	}
	const maxCounter = int64(1) << 50
	if m.OOMKills < 0 || m.OOMKills > maxCounter ||
		m.ThrashKills < 0 || m.ThrashKills > maxCounter ||
		m.MajorFaults < 0 || m.MajorFaults > maxCounter ||
		m.ActiveSampleSeconds < 0 || m.ActiveSampleSeconds > maxCounter {
		return false
	}
	if len(m.MeasuredAt) == 0 || len(m.MeasuredAt) > 40 {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, m.MeasuredAt)
	return err == nil
}

// AppMemoryRecommendation is the deterministic, explainable tier recommendation
// derived from real observed memory usage at the app's current tier.
type AppMemoryRecommendation struct {
	Status                string `json:"status"`
	CurrentTier           int    `json:"current_tier"`
	RecommendedTier       int    `json:"recommended_tier,omitempty"`
	SavingsCreditsPerHour int    `json:"savings_credits_per_hour,omitempty"`
	Reason                string `json:"reason"`
	ManifestTierHint      int    `json:"manifest_tier_hint,omitempty"`
	ManifestNote          string `json:"manifest_note,omitempty"`
}

// AppMemoryHour is one UTC hour bucket of per-app memory telemetry.
type AppMemoryHour struct {
	Hour                string `json:"hour"`
	TierMultiplier      int    `json:"tier_multiplier"`
	LimitMiB            int    `json:"limit_mib"`
	PeakMiB             int    `json:"peak_mib"`
	AvgMiB              int    `json:"avg_mib"`
	ActiveSampleSeconds int64  `json:"active_sample_seconds"`
	OOMKills            int64  `json:"oom_kills"`
	ThrashKills         int64  `json:"thrash_kills"`
	MajorFaults         int64  `json:"major_faults"`
}

// AppMemorySummary is the developer/admin view of one app's observed memory
// usage and rightsizing recommendation. Never returned to standard user accounts.
type AppMemorySummary struct {
	WindowDays          int                     `json:"window_days"`
	CurrentMiB          int                     `json:"current_mib"`
	PeakMiB             int                     `json:"peak_mib"`
	LimitMiB            int                     `json:"limit_mib"`
	PeakPercent         int                     `json:"peak_percent"`
	OOMKills            int64                   `json:"oom_kills"`
	ThrashKills         int64                   `json:"thrash_kills"`
	MajorFaults         int64                   `json:"major_faults"`
	ActiveSampleSeconds int64                   `json:"active_sample_seconds"`
	ObservedHours       int                     `json:"observed_hours"`
	MeasuredAt          string                  `json:"measured_at,omitempty"`
	Recommendation      AppMemoryRecommendation `json:"recommendation"`
	Hourly              []AppMemoryHour         `json:"hourly,omitempty"`
}
