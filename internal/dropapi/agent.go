package dropapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/render"
)

// The agent API (milestone M7; manual docs/agent-api.md): what a node's
// agent reads and sends. The agent signs in as its node, pulls its whole
// desired document from AgentDesiredRoute (drop.desired/v1), turns it into
// render.Input after staging releases and resolving secret values, and sends
// its report to AgentReportRoute (drop.report/v1).

// CustomPublicIngress is advertised by agents that can stage encrypted custom
// builds and serve them with the standard public HTTP route.
const CustomPublicIngress = "customPublicIngress"

// NodeSchedulerCapability is advertised by agents that persist and execute
// cron schedules locally from drop.desired/v1 and report CronReceipts in
// drop.report/v1, independently of control-plane availability.
const NodeSchedulerCapability = "nodeScheduler"

// AppManageURLCapability is advertised by agents that accept the non-privileged
// appManageUrl field in drop.desired/v1 and render DROP_APP_MANAGE_URL.
const AppManageURLCapability = "appManageUrl"

// AppSupportURLCapability is advertised by agents that accept the non-privileged
// appSupportUrl field in drop.desired/v1 and render DROP_APP_SUPPORT_URL.
const AppSupportURLCapability = "appSupportUrl"

// ActionInboxCapability is advertised by agents that execute inbox_sync and
// inbox_action jobs against action_inbox_v1 guests over NibRunner vsock 51008.
const ActionInboxCapability = "actionInbox"

// Agent routes and the node collection.
const (
	AgentDesiredRoute = "/api/drop/agent/desired"
	AgentReportRoute  = "/api/drop/agent/report"
	NodeCollection    = "nodes"
	NodeAuthRoute     = "/api/collections/nodes/auth-with-password"
	NodeRefreshRoute  = "/api/collections/nodes/auth-refresh"
)

// Schemas of the two documents.
const (
	DesiredSchema = "drop.desired/v1"
	ReportSchema  = "drop.report/v1"
)

// MaxReportBytes bounds one report body; MaxReportApps the apps in it;
// MaxReportMessage a message (longer ones are cut).
const (
	MaxReportBytes   = 1 << 20
	MaxReportApps    = 256
	MaxReportMessage = 2000
)

// Desired is the drop.desired/v1 document: everything the node's
// desired.json must hold, for one node at one desiredSeq.
//
// Apps are the apps placed on the node that are not archived and have a
// current release, sorted by appId, in render.App form, except that secrets
// carry no value: the agent reads each one from SSM (parameter at version)
// and fills it in. An app the node ran before and that is not in Apps or
// Rejected is gone (archived, unplaced, moved or without a release): the
// agent renders it as a stopped tombstone. Rejected apps failed the server's
// own render check (the same validation as the node's); the agent keeps
// their previous entries unchanged (render.Input.Keep) and never tombstones
// them.
//
// ContentHash is the hex sha256 of this document's canonical JSON with
// desiredSeq, state and contentHash empty; desiredSeq goes up exactly when it
// changes. Limits are not sent: the agent applies its own (DROP_AGENT_*).
type Desired struct {
	Schema      string            `json:"schema"`
	Node        string            `json:"node"`
	NodeID      string            `json:"nodeId"`
	HostID      string            `json:"hostId"`
	State       string            `json:"state"`
	DesiredSeq  int64             `json:"desiredSeq"`
	ContentHash string            `json:"contentHash"`
	Apps        []DesiredApp      `json:"apps"`
	Deleted     []string          `json:"deleted,omitempty"`
	Rejected    []render.AppError `json:"rejected"`
	// Probes are the manifest probes this node runs (probes.go), sorted by
	// id; only nodes that advertise ManifestProbeCapability get any.
	Probes []ProbeJob `json:"probes,omitempty"`
}

// ComputeContentHash identifies the versioned content of this node's desired document.
// Keep these exclusions compatible with drop.desired/v1.
func (d Desired) ComputeContentHash() (string, error) {
	d.DesiredSeq, d.State, d.ContentHash = 0, "", ""
	raw, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// DesiredApp is one app of a desired document: render.App whose secrets
// have no value field.
type DesiredApp struct {
	S3Blocked        bool `json:"s3Blocked,omitzero"`
	OfflineBudgeted  bool `json:"offlineBudgeted,omitzero"`
	DeveloperPrivate bool `json:"developerPrivate,omitzero"`
	render.App
	Grant   *OfflineGrant   `json:"grant,omitempty"`
	Secrets []DesiredSecret `json:"secrets"`
	// Limits bound the app's S3 traffic through the node's host services
	// proxy (hostservices.go); nil gives the node's defaults.
	Limits *HostLimits `json:"limits,omitempty"`
	// Handoff is set, with DesiredState stopped, on the source node of a
	// move: the move's MoveSeq. The agent stops the app as usual, keeps its
	// S3 access until NibRunner reports the VM stopped, then cuts it and
	// reports Fence with the same seq (docs/hosting.md#moves).
	Handoff int64 `json:"handoff,omitzero"`
	// Schedules holds the app's enabled cron webhook schedules when the target
	// node advertises NodeSchedulerCapability.
	Schedules []DesiredSchedule `json:"schedules,omitempty"`
}

// DesiredSecret names one secret version; the agent reads its value from SSM
// at Parameter (awsx.SecretParameter's form) and Version.
type DesiredSecret struct {
	Name      string `json:"name"`
	Parameter string `json:"parameter"`
	Version   int64  `json:"version"`
}

// RenderApp returns the app as render.Input takes it, with the secret values
// the agent resolved (by name; a missing name gets an empty value, so the
// agent must resolve every secret first or keep the app's previous entry).
func (a DesiredApp) RenderApp(values map[string]string) render.App {
	out := a.App
	out.Secrets = make([]render.Secret, len(a.Secrets))
	for i, s := range a.Secrets {
		out.Secrets[i] = render.Secret{Name: s.Name, Parameter: s.Parameter, Version: s.Version, Value: values[s.Name]}
	}
	return out
}

// ReportPhases are the phases an agent may report for an app.
var ReportPhases = []string{
	"pending", "staging", "staging_failed", "secret_failed", "deploying", "starting",
	"running", "sleeping", "unhealthy", "stopped", "failed", "unknown",
}

// Report is the drop.report/v1 document an agent POSTs to AgentReportRoute
// every 30 seconds and after each write of desired.json. Unknown fields are
// refused.
//
// HostID must be the node's host id (409 host_mismatch otherwise: the agent
// is on the wrong host and must stop). DesiredSeq is the seq of the last
// desired document the agent applied; AcceptedRevision nibrunner's
// acceptedRevision. Nibrunner holds the host part of reported.json (nil when
// the agent could not read it); its cron, checkpoints and exports are never
// sent (cron holds tenant environment values). Apps are the agent's phase of
// each app it was given or still runs; apps not placed on this node are
// ignored. Tunnel is the ID of the node's own Cloudflare Tunnel, empty when
// the node has none; the control plane points the node's apps at it.
type Report struct {
	GrantReceipts    []GrantReceipt `json:"grantReceipts,omitempty"`
	Schema           string         `json:"schema"`
	HostID           string         `json:"hostId"`
	AgentVersion     string         `json:"agentVersion"`
	DesiredSeq       int64          `json:"desiredSeq"`
	AcceptedRevision string         `json:"acceptedRevision"`
	BootID           string         `json:"boot_id,omitempty"`
	Tunnel           string         `json:"tunnel,omitempty"`
	// DesiredHash is the contentHash of the desired document the agent last
	// applied (the one at DesiredSeq), empty before its first pull. With
	// DesiredSeq it tells the control plane whether the node applied a
	// document the server's database does not know, for example after the
	// database was restored from its replica (docs/hosting.md#resume-after-failover).
	DesiredHash string      `json:"desiredHash,omitempty"`
	Nibrunner   *HostReport `json:"nibrunner"`
	Deleted     []string    `json:"deleted,omitempty"`
	Apps        []AppReport `json:"apps"`
	// Probes answer the finished ProbeJobs of the applied desired document
	// (probes.go).
	Probes []ProbeResult `json:"probes,omitempty"`
	// CronReceipts carry completed node-scheduled cron webhook executions for
	// asynchronous control-plane reconciliation.
	CronReceipts []CronReceipt `json:"cronReceipts,omitempty"`
	// HostServices carries node-wide host-services health and SMTP/wake error
	// counters when host services are enabled on the node.
	HostServices *HostServicesReport `json:"hostServices,omitempty"`
	// InboxSnapshots carries event-driven drop.inbox/v1 snapshots pushed by
	// awake action_inbox_v1 guests over the node's host-services channel.
	InboxSnapshots []InboxReportSnapshot `json:"inboxSnapshots,omitempty"`
	// WakeRings carries coalesced guest wake_stream_v1 doorbell events
	// forwarded by host-services so Drop can send owner Web Push alerts.
	WakeRings []WakeRingReport `json:"wakeRings,omitempty"`
}

const (
	MaxReportWakeRings    = 32
	MaxWakeRingTopicBytes = 64
)

// WakeRingReport is one coalesced guest doorbell ring (/_drop/wake).
type WakeRingReport struct {
	AppID        string `json:"appId"`
	DeploymentID string `json:"deploymentId"`
	Topic        string `json:"topic,omitempty"`
	Count        int    `json:"count"`
	At           int64  `json:"at,omitempty"`
}

// HostReport is the host part of nibrunner's reported.json. Capacity and
// Allocatable are {vcpuCount, memoryMib, cacheBytes}; Versions
// {agent, firecracker, guestImage, zerofs}.
// GuestMemory is one complete node-wide measurement. The timestamp identifies
// the guest sampling pass; usedMiB is rounded up after summing all guests.
// GuestMemory is one complete node-wide measurement. The timestamp identifies
// the guest sampling pass; usedMiB is rounded up after summing all guests.
// UnmarshalJSON accepts both camelCase (agent wire) and snake_case (legacy/account API).
type GuestMemory struct {
	At           int64 `json:"at" db:"at"`
	UsedMiB      int   `json:"used_mib" db:"used_mib"`
	CommittedMiB int   `json:"committed_mib,omitempty" db:"committed_mib"`
	RunningVMs   int   `json:"running_vms" db:"running_vms"`
}

func (g *GuestMemory) UnmarshalJSON(data []byte) error {
	var raw struct {
		At           int64 `json:"at"`
		UsedMiB      *int  `json:"used_mib"`
		UsedMibCamel *int  `json:"usedMib"`
		Committed    *int  `json:"committed_mib"`
		CommittedCam *int  `json:"committedMib"`
		Running      *int  `json:"running_vms"`
		RunningCamel *int  `json:"runningVms"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	g.At = raw.At
	if raw.UsedMibCamel != nil {
		g.UsedMiB = *raw.UsedMibCamel
	} else if raw.UsedMiB != nil {
		g.UsedMiB = *raw.UsedMiB
	}
	if raw.CommittedCam != nil {
		g.CommittedMiB = *raw.CommittedCam
	} else if raw.Committed != nil {
		g.CommittedMiB = *raw.Committed
	}
	if raw.RunningCamel != nil {
		g.RunningVMs = *raw.RunningCamel
	} else if raw.Running != nil {
		g.RunningVMs = *raw.Running
	}
	return nil
}

// HostMetrics carries bounded numeric capacity and refusal telemetry scraped
// from NibRunner's local Prometheus endpoint (http://127.0.0.1:9100/metrics).
// No tenant data, app IDs, or log lines ever appear here.
type HostMetrics struct {
	SlotsUsed           int    `json:"slotsUsed,omitempty"`
	SlotsTotal          int    `json:"slotsTotal,omitempty"`
	MemoryAvailableMiB  *int64 `json:"memoryAvailableMib,omitempty"`
	WakeRefusalsNoRoom  int64  `json:"wakeRefusalsNoRoom,omitempty"`
	StartRefusalsNoRoom int64  `json:"startRefusalsNoRoom,omitempty"`
}

// Valid reports whether h holds bounded, non-negative counters.
func (h *HostMetrics) Valid() bool {
	if h == nil {
		return true
	}
	if h.SlotsUsed < 0 || h.SlotsTotal < 0 || h.SlotsTotal > 100000 || h.SlotsUsed > 100000 {
		return false
	}
	if h.SlotsTotal > 0 && h.SlotsUsed > h.SlotsTotal {
		return false
	}
	if h.MemoryAvailableMiB != nil && (*h.MemoryAvailableMiB < 0 || *h.MemoryAvailableMiB > 1<<30) {
		return false
	}
	if h.WakeRefusalsNoRoom < 0 || h.StartRefusalsNoRoom < 0 {
		return false
	}
	return true
}

type HostReport struct {
	GuestMemory *GuestMemory   `json:"guestMemory,omitempty"`
	Metrics     *HostMetrics   `json:"metrics,omitempty"`
	State       string         `json:"state"`
	Message     string         `json:"message"`
	ReportedAt  string         `json:"reportedAt"`
	Capacity    map[string]any `json:"capacity"`
	Allocatable map[string]any `json:"allocatable"`
	Versions    map[string]any `json:"versions"`
}

// Fence confirms that a node stopped a handed-off app and cut its S3
// access. Seq is the Handoff it answers. HookOutcome is the terminate hook's
// outcome (ok, error, timeout, unreachable), or none when no VM was running.
// The control plane completes the move only for its current seq and an ok
// (or none) outcome; anything else, or no fence before the deadline, aborts.
type Fence struct {
	Seq         int64  `json:"seq"`
	HookOutcome string `json:"hookOutcome"`
}

// Fence hook outcomes besides NibRunner's.
const FenceNoVM = "none"

// HookResult contains only bounded lifecycle metadata (agent wire format).
// Guest response bodies never leave the node.
type HookResult struct {
	Event      string `json:"event"`
	Outcome    string `json:"outcome"`
	Time       string `json:"time"`
	DurationMs int64  `json:"durationMs"`
}

// StatusHookResult is the snake_case account-API representation of HookResult.
type StatusHookResult struct {
	Event      string `json:"event"`
	Outcome    string `json:"outcome"`
	Time       string `json:"time"`
	DurationMs int64  `json:"duration_ms"`
}

// ToStatus converts an agent HookResult into the snake_case account-API shape.
func (h *HookResult) ToStatus() *StatusHookResult {
	if h == nil {
		return nil
	}
	return &StatusHookResult{Event: h.Event, Outcome: h.Outcome, Time: h.Time, DurationMs: h.DurationMs}
}

func (h *HookResult) Valid() bool {
	if h == nil {
		return true
	}
	_, err := time.Parse(time.RFC3339Nano, h.Time)
	return err == nil && len(h.Time) <= 40 && h.DurationMs >= 0 &&
		slices.Contains([]string{"suspend", "resume", "terminate"}, h.Event) &&
		slices.Contains([]string{"ok", "error", "timeout", "unreachable"}, h.Outcome)
}

// AppReport is the agent's view of one app: its phase (one of ReportPhases),
// a message for people (no secret or environment values), the deployment
// nibrunner runs, and nibrunner's restart count, last exit code and
// convergence time (RFC 3339, or empty).
type AwakeCounter struct {
	MeasuredSeconds int64 `json:"measuredSeconds"`
	BillableSeconds int64 `json:"billableSeconds"`
}

func (c *AwakeCounter) Valid() bool {
	return c == nil || c.MeasuredSeconds >= 0 && c.MeasuredSeconds <= 1<<32 && c.BillableSeconds >= 0 && c.BillableSeconds <= c.MeasuredSeconds
}

type ResizeObservation struct {
	DeploymentID string `json:"deploymentId"`
	render.ResizeReceipt
	SizeBytes int64 `json:"sizeBytes"`
}

type AppReport struct {
	LocalResize  *ResizeObservation `json:"localResize,omitempty"`
	VolumeUsage  *VolumeUsage       `json:"volumeUsage,omitempty"`
	FirstRun     *FirstRun          `json:"firstRun,omitempty"`
	LogTail      string             `json:"logTail,omitempty"`
	AwakeCounter *AwakeCounter      `json:"awakeCounter,omitempty"`
	LastHook     *HookResult        `json:"lastHook,omitempty"`
	// Fence is set once a Handoff app's VM is down and its S3 access is cut.
	Fence *Fence `json:"fence,omitempty"`
	// HeldDeploymentID is the deploymentId of the app's instance in the
	// desired.json the agent last wrote, empty when it has none.
	HeldDeploymentID string `json:"heldDeploymentId,omitempty"`
	// Live is false only when the node is sure no VM of the app runs or
	// will run: its desired.json asks for the app stopped (or does not name
	// it) and a fresh NibRunner report shows no running instance. Nil (older
	// agents) is read from the phase.
	Live *bool `json:"live,omitempty"`
	// Tombstone marks an entry that only states what the node still holds:
	// an app its last applied desired document no longer gives it (a stopped
	// tombstone in desired.json) or, before the agent's first successful
	// pull, an app of desired.json. The control plane never stores them as
	// the app's report.
	Tombstone    bool   `json:"tombstone,omitempty"`
	AppID        string `json:"appId"`
	DeploymentID string `json:"deploymentId"`
	Phase        string `json:"phase"`
	Message      string `json:"message"`
	RestartCount int    `json:"restartCount"`
	LastExitCode *int   `json:"lastExitCode"`
	ConvergedAt  string `json:"convergedAt"`

	// Usage is the host services proxy's counters of the app's deployment
	// (hostservices.go), when the app used it.
	Usage *HostUsage `json:"usage,omitempty"`

	// HTTPMetrics carries privacy-safe numeric HTTP response counters
	// aggregated on the node agent from NibRunner's http_log.
	HTTPMetrics *AppHTTPMetrics `json:"httpMetrics,omitempty"`

	// Memory carries privacy-safe per-app cgroup v2 memory telemetry
	// aggregated inside NibRunner for the current deployment.
	Memory *AppMemoryTelemetry `json:"memory,omitempty"`

	// RuntimeMetrics carries privacy-safe numeric runtime error counters
	// (Litestream, SQLite, panic) scanned on the host from NibRunner logs.
	RuntimeMetrics *AppRuntimeMetrics `json:"runtimeMetrics,omitempty"`
}

// ReportResult answers a report: the node's current desiredSeq and state, so
// an agent that missed a realtime event pulls again when desiredSeq is above
// the one it applied; Accepted counts the app reports taken and Ignored
// lists the appIds not placed on this node.
type ReportResult struct {
	ClosedGrants         []string `json:"closedGrants,omitempty"`
	AcceptedCronReceipts []string `json:"acceptedCronReceipts,omitempty"`
	AcceptedInbox        []string `json:"acceptedInbox,omitempty"`
	AcceptedWakeRings    []string `json:"acceptedWakeRings,omitempty"`
	DesiredSeq           int64    `json:"desiredSeq"`
	State                string   `json:"state"`
	Accepted             int      `json:"accepted"`
	Ignored              []string `json:"ignored"`
}

// LivePhases are the phases that count as a running VM when a report does
// not say Live (older agents).
var LivePhases = []string{"deploying", "starting", "running", "sleeping", "unhealthy", "unknown"}

// IsLive reports whether the node may run a VM of the app.
func (a AppReport) IsLive() bool {
	if a.Live != nil {
		return *a.Live
	}
	return slices.Contains(LivePhases, a.Phase)
}

// AgentVersionPattern bounds the agent version string.
var AgentVersionPattern = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)

// BootIDPattern bounds a node's Linux kernel boot UUID (or synthetic test ID).
var BootIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
