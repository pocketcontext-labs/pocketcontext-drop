package dropapi

import (
	"encoding/json"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
)

const AgentJobsRoute = "/api/drop/agent/jobs"

const (
	MaxCronParamsBytes     = appspec.MaxCronParamsBytes
	MaxCronResponseBytes   = appspec.MaxCronResponseBytes
	DefaultCronTimeoutSec  = appspec.DefaultCronTimeoutSec
	MaxCronTimeoutSec      = appspec.MaxCronTimeoutSec
	MaxSchedulesPerApp     = appspec.MaxSchedulesPerApp
	MinCronIntervalFunded  = 60  // 1 minute
	MinCronIntervalDefault = 300 // 5 minutes
	MaxReportCronReceipts  = 64
)

// DesiredSchedule is one enabled cron webhook schedule synced to a node inside
// drop.desired/v1 so the node can evaluate and execute it autonomously even
// while the control plane is unreachable.
type DesiredSchedule struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	CronExpr   string `json:"cronExpr"`
	Timezone   string `json:"timezone"`
	JobName    string `json:"jobName"`
	ParamsJSON string `json:"paramsJson,omitempty"`
	TimeoutSec int    `json:"timeoutSec"`
}

// CronReceipt reports one completed node-scheduled cron webhook execution back
// to the control plane inside drop.report/v1.
type CronReceipt struct {
	ID           string `json:"id"`
	ScheduleID   string `json:"scheduleId"`
	AppID        string `json:"appId"`
	DeploymentID string `json:"deploymentId"`
	JobName      string `json:"jobName"`
	ScheduledAt  int64  `json:"scheduledAt"`
	FinishedAt   int64  `json:"finishedAt"`
	Success      bool   `json:"success"`
	StatusCode   int    `json:"statusCode,omitempty"`
	DurationMs   int64  `json:"durationMs,omitempty"`
	Error        string `json:"error,omitempty"`
}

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
// GET /api/drop/agent/jobs. Kind is "cron", "backup_capture", "backup_restore",
// "inbox_sync", or "inbox_action".
type AgentJob struct {
	ID             string `json:"id"`
	Kind           string `json:"kind"`
	AppID          string `json:"app_id"`
	InstanceID     string `json:"instance_id"`
	ScheduleID     string `json:"schedule_id,omitempty"`
	JobName        string `json:"job_name,omitempty"`
	ParamsJSON     string `json:"params_json,omitempty"`
	ScheduledAt    int64  `json:"scheduled_at,omitempty"`
	TimeoutSec     int    `json:"timeout_sec,omitempty"`
	BackupID       string `json:"backup_id,omitempty"`
	SourceApp      string `json:"source_app,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
	Bytes          int64  `json:"bytes,omitempty"`
	MaxBytes       int64  `json:"max_bytes,omitempty"`
	InboxPayload   string `json:"inbox_payload,omitempty"`
	SyncInboxAfter bool   `json:"sync_inbox_after,omitempty"`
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
	Success       bool            `json:"success"`
	StatusCode    int             `json:"status_code,omitempty"`
	DurationMs    int64           `json:"duration_ms,omitempty"`
	Bytes         int64           `json:"bytes,omitempty"`
	SHA256        string          `json:"sha256,omitempty"`
	Error         string          `json:"error,omitempty"`
	InboxSnapshot json.RawMessage `json:"inbox_snapshot,omitempty"`
	ActionResult  json.RawMessage `json:"action_result,omitempty"`
}
