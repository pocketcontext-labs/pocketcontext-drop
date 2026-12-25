package dropapi

import "regexp"

// Node, placement and status operations (milestone M7). Nodes are the hosts
// that run apps; each runs one Drop agent that signs in as its node (an auth
// record of the nodes collection, never a users account) and talks only to
// the agent routes (agent.go).

// Node states. An active node takes placements; a draining node keeps its
// apps but takes no new ones; a disabled node cannot sign in or reach the
// agent routes (its apps stay placed until an admin moves them).
const (
	NodeActive   = "active"
	NodeDraining = "draining"
	NodeDisabled = "disabled"
)

// NodeNamePattern is a node's name, which is also its sign-in identity.
var NodeNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}$`)

// HostIDPattern is nibrunner's host identifier (reported.json hostId).
var HostIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$`)

// TunnelIDPattern is a Cloudflare Tunnel ID, lower-case, as cloudflared
// writes it in the tunnel's credentials file.
var TunnelIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// NodePasswordLength is the length of a generated node password.
const NodePasswordLength = 40

// NodeOnlineSeconds: a node that reported within this many seconds is online.
const NodeOnlineSeconds = 90

// NodePressure summarizes host capacity headroom and refusal signals for
// admins deciding when to rebalance apps or add another node.
type NodePressure struct {
	MemoryPeakMiB      int    `json:"memory_peak_mib,omitempty"`
	MemoryCapacityMiB  int    `json:"memory_capacity_mib,omitempty"`
	MemoryPeakPercent  int    `json:"memory_peak_percent"`
	MemoryAvailableMiB *int64 `json:"memory_available_mib,omitempty"`
	DiskUsedMiB        int64  `json:"disk_used_mib,omitempty"`
	DiskCapacityMiB    int64  `json:"disk_capacity_mib,omitempty"`
	DiskUsedPercent    int    `json:"disk_used_percent"`
	DiskReservedMiB    int64  `json:"disk_reserved_mib"`
	SlotsUsed          int    `json:"slots_used,omitempty"`
	SlotsTotal         int    `json:"slots_total,omitempty"`
	SlotsPercent       int    `json:"slots_percent,omitempty"`
	WakeRefusals24h    int64  `json:"wake_refusals_24h,omitempty"`
	StartRefusals24h   int64  `json:"start_refusals_24h,omitempty"`
}

// Node is a node as admins see it. Online is true when the agent reported in
// the last NodeOnlineSeconds. Capacity, Allocatable and Versions are
// nibrunner's, from the agent's reports; Apps counts the apps placed on it.
type Node struct {
	MemoryHistoryEnd  int64          `json:"memory_history_end"`
	MemoryHistory     []GuestMemory  `json:"memory_history"`
	ID                string         `json:"id"`
	Name              string         `json:"name"`
	HostID            string         `json:"host_id"`
	EC2InstanceID     string         `json:"ec2_instance_id"`
	PrivateIP         string         `json:"private_ip"`
	State             string         `json:"state"`
	DesiredSeq        int            `json:"desired_seq"`
	Online            bool           `json:"online"`
	LastHeartbeat     string         `json:"last_heartbeat"`
	LastReportAt      string         `json:"last_report_at"`
	HostState         string         `json:"host_state"`
	AgentVersion      string         `json:"agent_version"`
	AcceptedRevision  string         `json:"accepted_revision"`
	BootID            string         `json:"boot_id"`
	LastBootChangedAt string         `json:"last_boot_changed_at,omitempty"`
	Capacity          map[string]any `json:"capacity"`
	Allocatable       map[string]any `json:"allocatable"`
	Versions          map[string]any `json:"versions"`
	Pressure          *NodePressure  `json:"pressure,omitempty"`
	TunnelID          string         `json:"tunnel_id"`
	Apps              int            `json:"apps"`
	Created           string         `json:"created"`
}

// NodeListInput selects one page of nodes, by name.
type NodeListInput struct {
	Limit  int `json:"limit,omitempty"`
	Offset int `json:"offset,omitempty"`
}

// NodeList is a page of nodes.
type NodeList struct {
	Nodes   []Node `json:"nodes"`
	HasMore bool   `json:"has_more"`
}

// NodeCreateInput adds a node: its name (the agent's sign-in identity) and
// nibrunner's host id, optionally its EC2 instance id and private address
// (for people; Drop does not use them).
type NodeCreateInput struct {
	Name          string `json:"name"`
	HostID        string `json:"host_id"`
	EC2InstanceID string `json:"ec2_instance_id,omitempty"`
	PrivateIP     string `json:"private_ip,omitempty"`
}

// NodeRef names one node by id or name.
type NodeRef struct {
	Node string `json:"node"`
}

// NodeRotateSecretInput replaces a node's password; the old one and every
// token issued with it stop working.
type NodeRotateSecretInput NodeRef

// NodeSetStateInput changes a node's state (active, draining or disabled).
// Disabling also ends its current tokens.
type NodeSetStateInput struct {
	Node  string `json:"node"`
	State string `json:"state"`
}

// NodeDeleteInput permanently removes a disabled, offline node with no placed
// apps or pending maintenance work after confirming its exact name.
type NodeDeleteInput struct {
	Node        string `json:"node"`
	ConfirmName string `json:"confirm_name"`
}

// NodeDeleteResult is the answer of node.delete.
type NodeDeleteResult struct {
	Deleted bool   `json:"deleted"`
	Node    string `json:"node"`
	Name    string `json:"name"`
}

// NodeEvacuateInput evacuates placed apps from a node to an explicit target
// node or eligible active nodes. When DryRun is true, returns the planned actions
// without mutating state. Emergency mode reassigns apps off a disabled, offline
// (fenced) dead node and requires ConfirmNode == node.name and ConfirmFenced == true.
type NodeEvacuateInput struct {
	Node          string `json:"node"`
	TargetNode    string `json:"target_node,omitempty"`
	DryRun        bool   `json:"dry_run,omitempty"`
	Emergency     bool   `json:"emergency,omitempty"`
	ConfirmNode   string `json:"confirm_node,omitempty"`
	ConfirmFenced bool   `json:"confirm_fenced,omitempty"`
}

// NodeEvacuateItem describes the planned or executed action for one app on the
// source node during node.evacuate.
type NodeEvacuateItem struct {
	App            string `json:"app"`
	Slug           string `json:"slug"`
	Action         string `json:"action"`
	TargetNode     string `json:"target_node,omitempty"`
	TargetNodeName string `json:"target_node_name,omitempty"`
	MoveSeq        int    `json:"move_seq,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// NodeEvacuateSummary aggregates per-app actions for node.evacuate.
type NodeEvacuateSummary struct {
	Total           int `json:"total"`
	Moving          int `json:"moving"`
	Moved           int `json:"moved"`
	Reassigned      int `json:"reassigned"`
	ClearedArchived int `json:"cleared_archived"`
	Skipped         int `json:"skipped"`
}

// NodeEvacuateResult is the answer of node.evacuate.
type NodeEvacuateResult struct {
	Node      string              `json:"node"`
	NodeName  string              `json:"node_name"`
	NodeState string              `json:"node_state"`
	Mode      string              `json:"mode"`
	DryRun    bool                `json:"dry_run"`
	Drained   bool                `json:"drained,omitempty"`
	Summary   NodeEvacuateSummary `json:"summary"`
	Items     []NodeEvacuateItem  `json:"items"`
}

// NodeSecret is the answer of node.create and node.rotate_secret. Password
// is shown once and never stored in clear: give it to the agent as its
// node-secret credential (docs/agent-api.md). Identity and Collection are how
// the agent signs in (POST /api/collections/nodes/auth-with-password).
type NodeSecret struct {
	Node       Node   `json:"node"`
	Password   string `json:"password"`
	Identity   string `json:"identity"`
	Collection string `json:"collection"`
}

// NodeResult is the answer of node.set_state.
type NodeResult struct {
	Node Node `json:"node"`
}

// Placement is where one app runs. During a move (docs/hosting.md#moves)
// Node is still the source; MovingTo (and MovingToName) is the target,
// MoveSeq the move's number and MoveDeadline (RFC 3339) when it aborts
// without the source's fence.
type Placement struct {
	App          string `json:"app"`
	Node         string `json:"node"`
	NodeName     string `json:"node_name"`
	Generation   int    `json:"generation"`
	Updated      string `json:"updated"`
	MovingTo     string `json:"moving_to,omitempty"`
	MovingToName string `json:"moving_to_name,omitempty"`
	MoveSeq      int    `json:"move_seq,omitempty"`
	MoveDeadline string `json:"move_deadline,omitempty"`
}

// MoveTimeoutSeconds bounds a move: without the source node's fence in this
// time the control plane aborts it and the app stays on its source.
const MoveTimeoutSeconds = 120

// PlacementSetInput places an app (any account's, by id or slug) on a node
// (by id or name). The first placement is immediate. Placing an app that is
// on another node starts a fenced move (docs/hosting.md#moves): the source
// stops the app and confirms, then the target starts it, restoring its data
// from the app's replica; the source keeps its volume.
type PlacementSetInput struct {
	App  string `json:"app"`
	Node string `json:"node"`
}

// PlacementClearInput removes an app's placement: its node stops it and
// keeps its data.
type PlacementClearInput struct {
	App string `json:"app"`
}

// PlacementResult is the answer of placement.set: Moved is true when the app
// left another node (PreviousNode) at once (it had no release, so nothing
// could run there); Moving when a fenced move started (or was already under
// way to the same node) and completes only after the source's fence.
type PlacementResult struct {
	Placement    Placement `json:"placement"`
	Moved        bool      `json:"moved"`
	Moving       bool      `json:"moving,omitempty"`
	PreviousNode string    `json:"previous_node,omitempty"`
}

// PlacementClearResult is the answer of placement.clear.
type PlacementClearResult struct {
	App         string `json:"app"`
	ClearedNode string `json:"cleared_node"`
}

// StatusInput names one app.
type StatusInput struct {
	App       string `json:"app"`
	VerifyURL bool   `json:"verify_url,omitempty"`
}

// Phases of an app. The agent reports the node phases (ReportPhases); the
// status operation adds archived, no_release and unplaced, and turns a
// report into deploying while the node still runs an older deployment and
// into unknown when the node stopped reporting.
const (
	PhaseArchived  = "archived"
	PhaseNoRelease = "no_release"
	PhaseUnplaced  = "unplaced"
	PhasePending   = "pending"
	PhaseDeploying = "deploying"
	PhaseStopped   = "stopped"
	PhaseUnknown   = "unknown"
)

// Status is an app's runtime status. Node is the node's name, for admins
// only. ReportedDeploymentID is the deployment the node last reported, which
// differs from DeploymentID while a new deployment rolls out. ObservedAt is
// when the node first reported this phase; LastSeen when it last reported at
// all.
type Status struct {
	FirstRun             *FirstRun   `json:"first_run,omitempty"`
	LogTail              string      `json:"log_tail,omitempty"`
	URLReady             bool        `json:"url_ready,omitempty"`
	Restoring            bool        `json:"restoring,omitempty"`
	App                  string      `json:"app"`
	Phase                string      `json:"phase"`
	Message              string      `json:"message"`
	DesiredState         string      `json:"desired_state"`
	DeploymentID         string      `json:"deployment_id"`
	ReportedDeploymentID string      `json:"reported_deployment_id"`
	Hostname             string      `json:"hostname"`
	Placed               bool        `json:"placed"`
	Node                 string      `json:"node,omitempty"`
	RestartCount         int               `json:"restart_count"`
	LastExitCode         *int              `json:"last_exit_code"`
	LastHook             *StatusHookResult `json:"last_hook,omitempty"`
	ConvergedAt          string      `json:"converged_at"`
	ObservedAt           string      `json:"observed_at"`
	LastSeen             string      `json:"last_seen"`
	// Moving is true while the app moves to another node; admins also see
	// the target's name (MovingTo) and the deadline (RFC 3339).
	Moving       bool              `json:"moving,omitempty"`
	MovingTo     string            `json:"moving_to,omitempty"`
	MoveDeadline string            `json:"move_deadline,omitempty"`
	Memory       *AppMemorySummary `json:"memory,omitempty"`
}

// Error codes of nodes and placements.
const (
	CodeNodeExists      = "node_exists"
	CodeNodeUnavailable = "node_unavailable"
	CodeNodeTooSmall    = "node_too_small"
	CodeDiskLocked      = "disk_locked"
	CodeNodeDisabled    = "node_disabled"
	CodeHostMismatch    = "host_mismatch"
	CodeDesiredFailed   = "desired_unavailable"
	CodeMoveInProgress  = "move_in_progress"
)
