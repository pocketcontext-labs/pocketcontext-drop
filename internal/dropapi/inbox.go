package dropapi

import "encoding/json"

// Action Inbox wire contract (action_inbox_v1 / drop.inbox/v1).
const (
	InboxSnapshotSchema     = "drop.inbox/v1"
	MaxInboxSnapshotBytes   = 128 << 10
	MaxInboxActionBytes     = 32 << 10
	MaxInboxItems           = 50
	MaxInboxTitleBytes      = 200
	MaxInboxDescBytes       = 500
	MaxInboxErrBytes        = 1000
	MaxInboxStepLabel       = 120
	MaxInboxSummaryBytes    = 4 << 10
	MaxInboxCommentBytes    = 2000
	MaxReportInboxSnapshots = 8
	MaxReportInboxBytes     = 512 << 10
)

// InboxReportSnapshot carries one guest-pushed drop.inbox/v1 snapshot from the
// node agent to the control plane inside drop.report/v1.
type InboxReportSnapshot struct {
	AppID        string          `json:"appId"`
	DeploymentID string          `json:"deploymentId"`
	Revision     string          `json:"revision,omitempty"`
	Snapshot     json.RawMessage `json:"snapshot"`
}

// InboxCounts summarizes open actionable items by kind.
type InboxCounts struct {
	Approvals      int `json:"approvals"`
	NeedsAttention int `json:"needs_attention"`
	Failed         int `json:"failed"`
	Total          int `json:"total"`
}

// InboxGuestItem is one item reported by an action_inbox_v1 guest on GET /control/inbox.
type InboxGuestItem struct {
	ItemID       string          `json:"item_id"`
	Kind         string          `json:"kind"`
	Status       string          `json:"status"`
	Title        string          `json:"title"`
	Description  string          `json:"description,omitempty"`
	RunID        string          `json:"run_id,omitempty"`
	StepID       string          `json:"step_id,omitempty"`
	StepLabel    string          `json:"step_label,omitempty"`
	CreatedAt    string          `json:"created_at"`
	UpdatedAt    string          `json:"updated_at"`
	Summary      json.RawMessage `json:"summary,omitempty"`
	ApproveText  string          `json:"approve_text,omitempty"`
	RejectText   string          `json:"reject_text,omitempty"`
	ErrorMessage string          `json:"error_message,omitempty"`
	DeepLinkPath string          `json:"deep_link_path"`
	Actions      []string        `json:"actions"`
}

// InboxSnapshot is the bounded JSON document returned by a guest on GET /control/inbox.
type InboxSnapshot struct {
	Schema      string           `json:"schema"`
	App         string           `json:"app"`
	AppName     string           `json:"app_name"`
	GeneratedAt string           `json:"generated_at"`
	Revision    string           `json:"revision"`
	Counts      InboxCounts      `json:"counts"`
	Items       []InboxGuestItem `json:"items"`
}

// InboxActionRequest is sent to a guest's POST /control/inbox/action endpoint.
type InboxActionRequest struct {
	ItemID         string `json:"item_id"`
	Kind           string `json:"kind"`
	Action         string `json:"action"`
	Comment        string `json:"comment,omitempty"`
	ActorEmail     string `json:"actor_email,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// InboxActionResponse is returned by a guest's POST /control/inbox/action endpoint.
type InboxActionResponse struct {
	OK     bool            `json:"ok"`
	ItemID string          `json:"item_id"`
	Kind   string          `json:"kind,omitempty"`
	Action string          `json:"action"`
	Result json.RawMessage `json:"result,omitempty"`
	Inbox  *InboxSnapshot  `json:"inbox,omitempty"`
}

// InboxListInput filters the caller's cached inbox projection (zero-wake).
type InboxListInput struct {
	App    string `json:"app,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

// InboxSyncInput requests a live sync of one or all action_inbox_v1 apps.
type InboxSyncInput struct {
	App string `json:"app,omitempty"`
}

// InboxActInput performs an inline action on one inbox item.
type InboxActInput struct {
	App     string `json:"app"`
	ItemID  string `json:"item_id"`
	Kind    string `json:"kind"`
	Action  string `json:"action"`
	Comment string `json:"comment,omitempty"`
}

// InboxItem is an enriched cached inbox item returned by Drop operations.
type InboxItem struct {
	AppID         string          `json:"app_id"`
	AppSlug       string          `json:"app_slug"`
	AppName       string          `json:"app_name"`
	AppHostname   string          `json:"app_hostname"`
	ItemID        string          `json:"item_id"`
	Kind          string          `json:"kind"`
	Status        string          `json:"status"`
	Title         string          `json:"title"`
	Description   string          `json:"description,omitempty"`
	Summary       json.RawMessage `json:"summary,omitempty"`
	RunID         string          `json:"run_id,omitempty"`
	StepID        string          `json:"step_id,omitempty"`
	StepLabel     string          `json:"step_label,omitempty"`
	ErrorMessage  string          `json:"error_message,omitempty"`
	ApproveText   string          `json:"approve_text,omitempty"`
	RejectText    string          `json:"reject_text,omitempty"`
	DeepLinkPath  string          `json:"deep_link_path"`
	DeepLinkURL   string          `json:"deep_link_url"`
	Actions       []string        `json:"actions"`
	ItemCreatedAt string          `json:"item_created_at"`
	ItemUpdatedAt string          `json:"item_updated_at"`
	SyncedAt      int64           `json:"synced_at"`
}

// InboxAppSummary summarizes one action_inbox_v1-capable app owned by the caller.
type InboxAppSummary struct {
	ID             string `json:"id"`
	Slug           string `json:"slug"`
	Name           string `json:"name"`
	Hostname       string `json:"hostname"`
	Phase          string `json:"phase"`
	LastSyncedAt   int64  `json:"last_synced_at,omitempty"`
	LastRevision   string `json:"last_revision,omitempty"`
	SyncError      string `json:"sync_error,omitempty"`
	PendingCount   int    `json:"pending_count"`
	AttentionCount int    `json:"attention_count"`
	FailedCount    int    `json:"failed_count"`
}

// InboxListResult is returned by inbox.list.
type InboxListResult struct {
	Counts  InboxCounts       `json:"counts"`
	Items   []InboxItem       `json:"items"`
	Apps    []InboxAppSummary `json:"apps"`
	HasMore bool              `json:"has_more,omitempty"`
}

// InboxSyncResult is returned by inbox.sync.
type InboxSyncResult struct {
	Counts  InboxCounts       `json:"counts"`
	Items   []InboxItem       `json:"items"`
	Apps    []InboxAppSummary `json:"apps"`
	HasMore bool              `json:"has_more,omitempty"`
	JobIDs  []string          `json:"job_ids"`
	Pending []string          `json:"pending,omitempty"`
}

// InboxActResult is returned by inbox.act.
type InboxActResult struct {
	OK      bool              `json:"ok"`
	Pending bool              `json:"pending,omitempty"`
	JobID   string            `json:"job_id"`
	AppID   string            `json:"app_id"`
	ItemID  string            `json:"item_id"`
	Kind    string            `json:"kind"`
	Action  string            `json:"action"`
	Result  json.RawMessage   `json:"result,omitempty"`
	Counts  InboxCounts       `json:"counts"`
	Items   []InboxItem       `json:"items"`
	Apps    []InboxAppSummary `json:"apps"`
	HasMore bool              `json:"has_more,omitempty"`
}
