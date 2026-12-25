package dropapi

// ControlPlaneMemory reports host physical memory on the control-plane machine.
type ControlPlaneMemory struct {
	TotalBytes     int64 `json:"total_bytes"`
	AvailableBytes int64 `json:"available_bytes"`
}

// ControlPlaneDisk reports filesystem capacity for the control-plane data volume.
type ControlPlaneDisk struct {
	TotalBytes     int64 `json:"total_bytes"`
	AvailableBytes int64 `json:"available_bytes"`
}

// ControlPlaneDatabase reports SQLite file sizes without exposing filesystem paths.
type ControlPlaneDatabase struct {
	MainBytes int64 `json:"main_bytes"`
	WalBytes  int64 `json:"wal_bytes"`
	ShmBytes  int64 `json:"shm_bytes"`
}

// ControlPlaneReplica reports the state of the Litestream durability barrier.
type ControlPlaneReplica struct {
	Enabled     bool   `json:"enabled"`
	LastSyncAt  string `json:"last_sync_at,omitempty"`
	LastSyncMs  int64  `json:"last_sync_ms,omitempty"`
	LastError   string `json:"last_error,omitempty"`
	LastErrorAt string `json:"last_error_at,omitempty"`
	SyncCount   int64  `json:"sync_count"`
	ErrorCount  int64  `json:"error_count"`
}

// ControlPlaneRealtime reports live push-connection counts on the control plane.
type ControlPlaneRealtime struct {
	SSEClients      int `json:"sse_clients"`
	WakeSubscribers int `json:"wake_subscribers"`
}

// ControlPlaneSubsystems summarizes internal subsystem configuration and health.
type ControlPlaneSubsystems struct {
	WebPushSubscriptions  int  `json:"web_push_subscriptions"`
	OpenPlatformIncidents int  `json:"open_platform_incidents"`
	PendingCleanupJobs    int  `json:"pending_cleanup_jobs"`
	SMTPConfigured        bool `json:"smtp_configured"`
	DNSConfigured         bool `json:"dns_configured"`
	PolarConfigured       bool `json:"polar_configured"`
	UsageConfigured       bool `json:"usage_configured"`
}

// ControlPlaneStatus is returned by control_plane.status (admin-only).
type ControlPlaneStatus struct {
	Status          string                 `json:"status"`
	Version         string                 `json:"version"`
	Commit          string                 `json:"commit,omitempty"`
	Edition         Edition                `json:"edition"`
	Domain          string                 `json:"domain,omitempty"`
	Hostname        string                 `json:"hostname,omitempty"`
	BootID          string                 `json:"boot_id,omitempty"`
	StartedAt       string                 `json:"started_at"`
	UptimeSeconds   int64                  `json:"uptime_seconds"`
	GoVersion       string                 `json:"go_version"`
	NumCPU          int                    `json:"num_cpu"`
	Goroutines      int                    `json:"goroutines"`
	ProcessRSSBytes int64                  `json:"process_rss_bytes,omitempty"`
	HeapAllocBytes  int64                  `json:"heap_alloc_bytes"`
	LoadAvg1        *float64               `json:"load_avg_1,omitempty"`
	HostMemory      *ControlPlaneMemory    `json:"host_memory,omitempty"`
	Disk            *ControlPlaneDisk      `json:"disk,omitempty"`
	Database        ControlPlaneDatabase   `json:"database"`
	Replica         ControlPlaneReplica    `json:"replica"`
	Realtime        ControlPlaneRealtime   `json:"realtime"`
	Subsystems      ControlPlaneSubsystems `json:"subsystems"`
}
