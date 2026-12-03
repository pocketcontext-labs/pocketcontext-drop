package dropapi

const AgentJobsRoute = "/api/drop/agent/jobs"

const (
	MaxCronParamsBytes     = 4096
	MaxCronResponseBytes   = 4096
	DefaultCronTimeoutSec  = 60
	MaxCronTimeoutSec      = 300
	MaxSchedulesPerApp     = 10
	MinCronIntervalFunded  = 60  // 1 minute
	MinCronIntervalDefault = 300 // 5 minutes
)

type ScheduleListInput struct {
	App string `json:"app,omitempty"`
}

type ScheduleCreateInput struct {
	App        string         `json:"app"`
	Name       string         `json:"name"`
	CronExpr   string         `json:"cron_expr"`
	Timezone   string         `json:"timezone,omitempty"`
	Job        string         `json:"job,omitempty"`
	Params     map[string]any `json:"params,omitempty"`
	TimeoutSec int            `json:"timeout_sec,omitempty"`
	Enabled    *bool          `json:"enabled,omitempty"`
}

type ScheduleUpdateInput struct {
	Schedule   string         `json:"schedule"`
	CronExpr   string         `json:"cron_expr,omitempty"`
	Timezone   string         `json:"timezone,omitempty"`
	Job        string         `json:"job,omitempty"`
	Params     map[string]any `json:"params,omitempty"`
	TimeoutSec *int           `json:"timeout_sec,omitempty"`
	Enabled    *bool          `json:"enabled,omitempty"`
}

type ScheduleDeleteInput struct {
	Schedule string `json:"schedule"`
}

type ScheduleRunInput struct {
	Schedule string `json:"schedule"`
}

// AgentJob is one pending control-plane job dispatched to a node agent over
// GET /api/drop/agent/jobs. Kind is "cron", "backup_capture", or "backup_restore".
type AgentJob struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	AppID       string `json:"app_id"`
	InstanceID  string `json:"instance_id"`
	ScheduleID  string `json:"schedule_id,omitempty"`
	JobName     string `json:"job_name,omitempty"`
	ParamsJSON  string `json:"params_json,omitempty"`
	ScheduledAt int64  `json:"scheduled_at,omitempty"`
	TimeoutSec  int    `json:"timeout_sec,omitempty"`
	BackupID    string `json:"backup_id,omitempty"`
	SourceApp   string `json:"source_app,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	Bytes       int64  `json:"bytes,omitempty"`
	MaxBytes    int64  `json:"max_bytes,omitempty"`
}

type AgentJobsResult struct {
	Jobs []AgentJob `json:"jobs"`
}

type AgentJobUploadURLInput struct {
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type AgentJobURLResult struct {
	URL     string            `json:"url"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers,omitempty"`
}

type AgentJobResult struct {
	Success    bool   `json:"success"`
	StatusCode int    `json:"status_code,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	Bytes      int64  `json:"bytes,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
	Error      string `json:"error,omitempty"`
}
