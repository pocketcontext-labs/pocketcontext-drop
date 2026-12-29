package dropapi

// App and secret operations (milestone M5a). The value rules (ranges, names,
// the environment) are internal/appspec's, shared with the node's renderer.

// Name and slug rules of an app.
const (
	MaxAppName = 80
	// SlugRule describes SlugPattern for people.
	SlugRule = "3-32 lowercase letters, digits and hyphens, starting with a letter and not ending with a hyphen"
	// MaxEnvJSONBytes bounds an app's plain environment as stored JSON.
	MaxEnvJSONBytes = 32 << 10
	// MaxSecretBytes is the largest secret value (SSM's standard tier).
	MaxSecretBytes = 4096
)

// SlugPattern is the slug of an app: its hostname is <slug>.<app domain>.
const SlugPattern = `^[a-z][a-z0-9-]{1,30}[a-z0-9]$`

// ReservedSlugs are slugs nobody may take (Drop's own and infrastructure names).
var ReservedSlugs = []string{"drop", "drop-dev", "crew-dev", "www", "api", "mail", "canary"}

// Where a secret value was set: through the reader or the CLI ("ui"), or
// through the MCP tool drop_write ("mcp"; its value passed through an
// assistant's conversation, so the reader marks it with Replace).
const (
	SetViaUI  = "ui"
	SetViaMCP = "mcp"
)

// App is one app as its owner (or an admin) sees it. DeploymentID is
// <nib_app_id>-dep-<deployment_seq>; the deployment number goes up whenever
// the instance configuration changes (see docs/ops.md). Env holds plain values
// only: secrets are listed by name with secret.list and never returned.
type AppDiskResize struct {
	Multiplier     int    `json:"multiplier"`
	Outcome        string `json:"outcome"`
	Auto           bool   `json:"auto,omitempty"`
	FromMultiplier int    `json:"from_multiplier,omitempty"`
	UsedPercent    int    `json:"used_percent,omitempty"`
}

// AppAutoResize records the most recent completed automatic disk upscale
// so the UI can explain why the app's resource tier increased.
type AppAutoResize struct {
	FromMultiplier int   `json:"from_multiplier"`
	ToMultiplier   int   `json:"to_multiplier"`
	UsedPercent    int   `json:"used_percent"`
	At             int64 `json:"at"`
}

// WorkspaceDiskResize and WorkspaceAutoResize are deprecated aliases for AppDiskResize/AppAutoResize.
type WorkspaceDiskResize = AppDiskResize
type WorkspaceAutoResize = AppAutoResize

// AppCreditSummary breaks down credits spent by one app across compute, S3 &
// egress, and backup storage, plus today's ephemeral live S3 estimate.
type AppCreditSummary struct {
	Compute             int64 `json:"compute"`
	S3                  int64 `json:"s3"`
	LiveS3Today         int64 `json:"live_s3_today,omitempty"`
	BackupStorage       int64 `json:"backup_storage"`
	CustomDomain        int64 `json:"custom_domain,omitempty"`
	Total               int64 `json:"total"`
	EuroMicrosPerCredit int64 `json:"euro_micros_per_credit"`
}

// AppS3Summary summarizes one app's month-to-date S3 storage and transfer
// (ingress + egress) from existing usage tables and today's live proxy counters.
type AppS3Summary struct {
	Month             string `json:"month"`
	StoredBytes       int64  `json:"stored_bytes"`
	CurrentBytes      int64  `json:"current_bytes"`
	NoncurrentBytes   int64  `json:"noncurrent_bytes"`
	InventoryDay      string `json:"inventory_day,omitempty"`
	BytesIn           int64  `json:"bytes_in"`
	BytesOut          int64  `json:"bytes_out"`
	ClassA            int64  `json:"class_a"`
	ClassB            int64  `json:"class_b"`
	LiveBytesInToday  int64  `json:"live_bytes_in_today,omitempty"`
	LiveBytesOutToday int64  `json:"live_bytes_out_today,omitempty"`
	Metered           bool   `json:"metered"`
}

type App struct {
	DiskResize          *AppDiskResize  `json:"disk_resize,omitempty"`
	AutoResize          *AppAutoResize  `json:"auto_resize,omitempty"`
	VolumeUsage         *AppVolumeUsage `json:"volume_usage,omitempty"`
	DiskResizeSupported   bool                 `json:"disk_resize_supported,omitempty"`
	BackupSupported       bool                 `json:"backup_supported,omitempty"`
	CustomDomainSupported   bool                 `json:"custom_domain_supported,omitempty"`
	CustomDomain            *CustomDomainSummary `json:"custom_domain,omitempty"`
	CustomDomainNotice      string               `json:"custom_domain_notice,omitempty"`
	CustomDomainPlaceholder string               `json:"custom_domain_placeholder,omitempty"`
	IdentityLoginPath     string               `json:"identity_login_path,omitempty"`
	Restoring            bool                 `json:"restoring,omitempty"`
	CronSupported        bool                 `json:"cron_supported,omitempty"`
	ActionInboxSupported bool                 `json:"action_inbox_supported,omitempty"`
	InboxOpenCount       int                  `json:"inbox_open_count,omitempty"`
	PrivateTiered       bool                 `json:"private_tiered,omitempty"`
	DeveloperPrivate    bool                 `json:"developer_private,omitempty"`
	MinimumMultiplier  int    `json:"minimum_multiplier,omitempty"`
	InstalledVersion   string `json:"installed_version,omitempty"`
	Product            string `json:"product,omitempty"`
	TargetSHA256       string `json:"target_sha256,omitempty"`
	Kind               string `json:"kind"`
	CrewOwnerEmail     string `json:"crew_owner_email,omitempty"`
	SignInEmailEnabled bool   `json:"sign_in_email_enabled"`
	// ReplicaSyncInterval is a managed app's Litestream sync interval ("1s");
	// empty on ordinary apps and on managed apps that keep the guest's default.
	ReplicaSyncInterval string `json:"replica_sync_interval,omitempty"`

	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Slug           string            `json:"slug"`
	Owner          string            `json:"owner"`
	OwnerEmail     string            `json:"owner_email"`
	NibAppID       string            `json:"nib_app_id"`
	VolumeID       string            `json:"volume_id"`
	Hostname       string            `json:"hostname"`
	DesiredState   string            `json:"desired_state"`
	IdleTimeoutMs  int               `json:"idle_timeout_ms"`
	VCPU           int               `json:"vcpu"`
	MemoryMiB      int               `json:"memory_mib"`
	DiskMiB        int               `json:"disk_mib"`
	HTTPPort       int               `json:"http_port"`
	HookPort       int               `json:"hook_port"`
	ExecutableName string            `json:"executable_name"`
	Args           []string          `json:"args"`
	Env            map[string]string `json:"env"`
	HealthKind     string            `json:"health_kind"`
	HealthPath     string            `json:"health_path"`
	DeploymentSeq  int               `json:"deployment_seq"`
	DeploymentID   string            `json:"deployment_id"`
	// CurrentRelease is the id of the release the app runs (release.deploy),
	// empty before its first deploy.
	CurrentRelease string `json:"current_release"`
	// DiskLocked is true once the app has been placed on a node: its disk
	// size can no longer change.
	DiskLocked           bool   `json:"disk_locked"`
	Archived             bool   `json:"archived"`
	ArchivedAt           string `json:"archived_at"`
	AdminSuspended       bool   `json:"admin_suspended,omitempty"`
	AdminSuspendedReason string `json:"admin_suspended_reason,omitempty"`
	AdminSuspendedAt     string `json:"admin_suspended_at,omitempty"`
	AdminSuspendedBy     string `json:"admin_suspended_by,omitempty"`
	Created              string `json:"created"`
	Updated              string `json:"updated"`
}

// AppRef names one app by id or slug.
type AppRef struct {
	App string `json:"app"`
}

type AppDeleteInput struct {
	App         string `json:"app"`
	ConfirmSlug string `json:"confirm_slug"`
}

// AppListInput selects one page of apps, newest first: the caller's own, or
// with All (admins only) everyone's. Archived lists archived apps instead.
type AppListInput struct {
	IncludeArchived bool `json:"include_archived,omitempty"`
	All             bool `json:"all,omitempty"`
	Archived        bool `json:"archived,omitempty"`
	Limit           int  `json:"limit,omitempty"`
	Offset          int  `json:"offset,omitempty"`
}

// Quota is the caller's retained disk allowance in MiB. Local admins
// are Unlimited.
type Quota struct {
	Used      int  `json:"used"`
	Limit     int  `json:"limit"`
	Unlimited bool `json:"unlimited"`
}

// AppList is a page of apps and the caller's quota.
type AppList struct {
	Apps    []App `json:"apps"`
	HasMore bool  `json:"has_more"`
	Quota   Quota `json:"quota"`
}

// AppDirectoryInput searches, filters, sorts, and paginates all apps across
// accounts for the high-cardinality admin Apps directory.
type AppDirectoryInput struct {
	Search   string `json:"search,omitempty"`
	Category string `json:"category,omitempty"` // "", "catalog", "custom"
	Status   string `json:"status,omitempty"`   // "", "active", "suspended", "degraded", "running", "sleeping", "stopped", "unplaced", "archived", "incidents"
	Product  string `json:"product,omitempty"`
	Node     string `json:"node,omitempty"`  // node ID, node name, or "unplaced"
	Owner    string `json:"owner,omitempty"` // exact owner account ID or email
	Sort     string `json:"sort,omitempty"`  // "", "newest", "oldest", "name", "owner", "size_desc", "incidents_desc"
	Limit    int    `json:"limit,omitempty"`
	Offset   int    `json:"offset,omitempty"`
}

// AppDirectoryRow is one compact row returned by app.directory.
type AppDirectoryRow struct {
	ID                   string `db:"id" json:"id"`
	Name                 string `db:"name" json:"name"`
	Slug                 string `db:"slug" json:"slug"`
	Owner                string `db:"owner" json:"owner"`
	OwnerEmail           string `db:"owner_email" json:"owner_email"`
	OwnerSuspended       bool   `db:"owner_suspended" json:"owner_suspended,omitempty"`
	DeveloperPrivate     bool   `db:"developer_private" json:"developer_private"`
	Product              string `db:"product" json:"product,omitempty"`
	InstalledVersion     string `db:"installed_version" json:"installed_version,omitempty"`
	DesiredState         string `db:"desired_state" json:"desired_state"`
	Phase                string `db:"phase" json:"phase"`
	Node                 string `db:"node" json:"node,omitempty"`
	NodeName             string `db:"node_name" json:"node_name,omitempty"`
	VCPU                 int    `db:"vcpu" json:"vcpu"`
	MemoryMiB            int    `db:"memory_mib" json:"memory_mib"`
	DiskMiB              int    `db:"disk_mib" json:"disk_mib"`
	Archived             bool   `db:"archived" json:"archived"`
	AdminSuspended       bool   `db:"admin_suspended" json:"admin_suspended,omitempty"`
	AdminSuspendedReason string `db:"admin_suspended_reason" json:"admin_suspended_reason,omitempty"`
	AdminSuspendedAt     string `db:"admin_suspended_at" json:"admin_suspended_at,omitempty"`
	AdminSuspendedBy     string `db:"admin_suspended_by" json:"admin_suspended_by,omitempty"`
	OpenIncidents        int    `db:"open_incidents" json:"open_incidents"`
	Created              string `db:"created" json:"created"`
}

// AppDirectorySummary aggregates fleet-wide app counts and filter facets.
type AppDirectorySummary struct {
	Total         int      `db:"total" json:"total"`
	Catalog       int      `db:"catalog" json:"catalog"`
	Custom        int      `db:"custom" json:"custom"`
	Suspended     int      `db:"suspended" json:"suspended"`
	Degraded      int      `db:"degraded" json:"degraded"`
	WithIncidents int      `db:"with_incidents" json:"with_incidents"`
	Archived      int      `db:"archived" json:"archived"`
	Products      []string `json:"products,omitempty"`
	Nodes         []string `json:"nodes,omitempty"`
}

// AppDirectoryResult is one page of the admin Apps directory.
type AppDirectoryResult struct {
	Apps    []AppDirectoryRow   `json:"apps"`
	Total   int                 `json:"total"`
	Summary AppDirectorySummary `json:"summary"`
}

// AppGetInput names the app to read.
type AppGetInput struct {
	App               string `json:"app"`
	DeletionInventory bool   `json:"deletion_inventory,omitempty"`
}

type AppDeletionsInput struct {
	App    string `json:"app,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

type DeletionReceipt struct {
	App          string `db:"app" json:"app"`
	Slug         string `db:"slug" json:"slug"`
	Completed    bool   `db:"completed" json:"completed"`
	WaitingNodes int    `db:"waiting_nodes" json:"waiting_nodes"`
}

type DeletionInventory struct {
	ReleaseCount int    `json:"release_count"`
	ReplicaMode  string `json:"replica_mode"`
}

// AppDetail is one app with the names of its secrets, credit breakdown, and S3 summary.
type AppDetail struct {
	DeletionInventory *DeletionInventory `json:"deletion_inventory,omitempty"`
	Credits           *AppCreditSummary  `json:"credits,omitempty"`
	S3Summary         *AppS3Summary      `json:"s3_summary,omitempty"`
	Memory            *AppMemorySummary  `json:"memory,omitempty"`
	App               App                `json:"app"`
	Secrets           []Secret           `json:"secrets"`
}

// AppCreateInput creates an app. Absent settings take the defaults:
// on-request, 300000 ms idle timeout, 1 vCPU, 512 MiB memory, 1024 MiB disk,
// port 8080, executable "server", no arguments or environment, a tcp health
// check.
type AppCreateInput struct {
	Name           string            `json:"name"`
	Slug           string            `json:"slug"`
	DesiredState   string            `json:"desired_state,omitempty"`
	IdleTimeoutMs  *int              `json:"idle_timeout_ms,omitempty"`
	VCPU           *int              `json:"vcpu,omitempty"`
	MemoryMiB      *int              `json:"memory_mib,omitempty"`
	DiskMiB        *int              `json:"disk_mib,omitempty"`
	HTTPPort       *int              `json:"http_port,omitempty"`
	HookPort       *int              `json:"hook_port,omitempty"`
	ExecutableName string            `json:"executable_name,omitempty"`
	Args           []string          `json:"args,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	HealthKind     string            `json:"health_kind,omitempty"`
	HealthPath     string            `json:"health_path,omitempty"`
}

// EnvChange sets and removes plain environment variables. A name may not be
// in both.
type EnvChange struct {
	Set   map[string]string `json:"set,omitempty"`
	Unset []string          `json:"unset,omitempty"`
}

// AppRenameInput changes an app's display title without changing its slug,
// hostname or deployment.
type AppRenameInput struct {
	App  string `json:"app"`
	Name string `json:"name"`
}

// AppSetInput changes an app's settings. Absent fields stay; Args replaces
// the arguments. The slug cannot change.
type AppSetInput struct {
	App            string     `json:"app"`
	Name           *string    `json:"name,omitempty"`
	DesiredState   *string    `json:"desired_state,omitempty"`
	IdleTimeoutMs  *int       `json:"idle_timeout_ms,omitempty"`
	VCPU           *int       `json:"vcpu,omitempty"`
	MemoryMiB      *int       `json:"memory_mib,omitempty"`
	DiskMiB        *int       `json:"disk_mib,omitempty"`
	HTTPPort       *int       `json:"http_port,omitempty"`
	HookPort       *int       `json:"hook_port,omitempty"`
	ExecutableName *string    `json:"executable_name,omitempty"`
	Args           *[]string  `json:"args,omitempty"`
	Env            *EnvChange `json:"env,omitempty"`
	HealthKind     *string    `json:"health_kind,omitempty"`
	HealthPath     *string    `json:"health_path,omitempty"`

	SignInEmailEnabled *bool `json:"sign_in_email_enabled,omitempty"`
	// ReplicaSyncInterval is a Crew app's Litestream sync interval, a Go
	// duration of whole seconds from "1s" to "300s" (default "1s"), handed
	// to the guest as DROP_REPLICA_SYNC_INTERVAL.
	ReplicaSyncInterval *string `json:"replica_sync_interval,omitempty"`
}

// AppResult is a created or changed app.
type AppResult struct {
	App App `json:"app"`
}

// AppSetResult is the changed app and whether its deployment number went up.
type AppSetResult struct {
	App              App  `json:"app"`
	DeploymentBumped bool `json:"deployment_bumped"`
}

// AppSuspendInput suspends (stops and locks) or unsuspends a single app.
type AppSuspendInput struct {
	App       string `json:"app"`
	Suspended *bool  `json:"suspended"`
	Reason    string `json:"reason,omitempty"`
}

// Inputs of the operations that only name an app.
type (
	AppStartInput   = AppRef
	AppStopInput    = AppRef
	AppArchiveInput = AppRef
	AppRestoreInput = AppRef
	SecretListInput = AppRef
)

// Secret is one secret's name and metadata. The value is never returned.
type Secret struct {
	Name      string `json:"name"`
	Version   int    `json:"version"`
	Length    int    `json:"length"`
	SetVia    string `json:"set_via"`
	UpdatedBy string `json:"updated_by"`
	Updated   string `json:"updated"`
}

// SecretList is an app's secrets, by name.
type SecretList struct {
	Secrets []Secret `json:"secrets"`
}

// SecretSetInput stores a secret value (1-4096 bytes) as a new version.
type SecretSetInput struct {
	App   string `json:"app"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

// SecretSetResult is the secret's metadata and the app's new deployment.
type SecretSetResult struct {
	Secret           Secret `json:"secret"`
	DeploymentBumped bool   `json:"deployment_bumped"`
	DeploymentID     string `json:"deployment_id"`
}

// SecretDeleteInput removes a secret and all its versions.
type SecretDeleteInput struct {
	App  string `json:"app"`
	Name string `json:"name"`
}

// SecretDeleteResult names the removed secret and the app's new deployment.
type SecretDeleteResult struct {
	Deleted          string `json:"deleted"`
	DeploymentBumped bool   `json:"deployment_bumped"`
	DeploymentID     string `json:"deployment_id"`
}
