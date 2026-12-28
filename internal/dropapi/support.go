package dropapi

// Support ticket kinds and statuses.
const (
	SupportKindBug     = "bug"
	SupportKindHelp    = "help"
	SupportKindBilling = "billing"
	SupportKindFeature = "feature"

	SupportStatusOpen          = "open"
	SupportStatusWaitingOnUser = "waiting_on_user"
	SupportStatusResolved      = "resolved"
	SupportStatusClosed        = "closed"

	IncidentStatusOpen         = "open"
	IncidentStatusAcknowledged = "acknowledged"
	IncidentStatusResolved     = "resolved"

	IncidentSeverityWarning  = "warning"
	IncidentSeverityCritical = "critical"

	IncidentOriginPlatform = "platform"
	IncidentOriginCatalog  = "catalog"
	IncidentOriginCustom   = "custom"

	IncidentOriginFilterManaged = "managed"
	IncidentOriginFilterCustom  = "custom"
	IncidentOriginFilterAll     = "all"

	// WakeRoute is the wake_stream_v1 SSE doorbell path on Drop's control plane.
	WakeRoute = "/.well-known/drop/wake"

	// WakeTopicSupport rings when a user opens a support ticket or replies.
	WakeTopicSupport = "support"
	// WakeTopicIncidents rings when the control plane detects a new/reopened incident.
	WakeTopicIncidents = "incidents"
)

// SupportClientContext holds optional non-sensitive browser context captured
// transparently by the UI when opening a support ticket.
type SupportClientContext struct {
	Route     string `json:"route,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
	Viewport  string `json:"viewport,omitempty"`
	Source    string `json:"source,omitempty"`
}

type SupportDiagnosticsInput struct {
	App       string `json:"app,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

type SupportDiagnosticsResult struct {
	App         string         `json:"app,omitempty"`
	AppSlug     string         `json:"app_slug,omitempty"`
	AppName     string         `json:"app_name,omitempty"`
	Product     string         `json:"product,omitempty"`
	Diagnostics map[string]any `json:"diagnostics"`
}

type SupportCreateInput struct {
	Kind               string                `json:"kind"`
	Subject            string                `json:"subject"`
	Body               string                `json:"body"`
	App                string                `json:"app,omitempty"`
	IncludeDiagnostics *bool                 `json:"include_diagnostics,omitempty"`
	NotifyEmail        *bool                 `json:"notify_email,omitempty"`
	RequestID          string                `json:"request_id,omitempty"`
	ClientContext      *SupportClientContext `json:"client_context,omitempty"`
}

type SupportListInput struct {
	All    bool   `json:"all,omitempty"`
	Status string `json:"status,omitempty"`
	Kind   string `json:"kind,omitempty"`
	App    string `json:"app,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

type SupportGetInput struct {
	Ticket string `json:"ticket"`
}

type SupportReplyInput struct {
	Ticket       string `json:"ticket"`
	Body         string `json:"body"`
	InternalNote bool   `json:"internal_note,omitempty"`
	Status       string `json:"status,omitempty"`
}

type SupportUpdateInput struct {
	Ticket      string `json:"ticket"`
	Status      string `json:"status,omitempty"`
	NotifyEmail *bool  `json:"notify_email,omitempty"`
}

type SupportTicket struct {
	ID            string         `json:"id"`
	Owner         string         `json:"owner"`
	OwnerEmail    string         `json:"owner_email,omitempty"`
	App           string         `json:"app,omitempty"`
	AppSlug       string         `json:"app_slug,omitempty"`
	AppName       string         `json:"app_name,omitempty"`
	Product       string         `json:"product,omitempty"`
	Kind          string         `json:"kind"`
	Status        string         `json:"status"`
	Subject       string         `json:"subject"`
	Diagnostics   map[string]any `json:"diagnostics,omitempty"`
	RequestID     string         `json:"request_id,omitempty"`
	NotifyEmail   bool           `json:"notify_email"`
	MessageCount  int            `json:"message_count"`
	LastActor     string         `json:"last_actor"`
	LastMessageAt string         `json:"last_message_at"`
	Created       string         `json:"created"`
	Updated       string         `json:"updated"`
}

type SupportMessage struct {
	ID           string `json:"id"`
	Ticket       string `json:"ticket"`
	Author       string `json:"author"`
	AuthorEmail  string `json:"author_email,omitempty"`
	AuthorRole   string `json:"author_role"`
	Body         string `json:"body"`
	InternalNote bool   `json:"internal_note,omitempty"`
	Created      string `json:"created"`
}

type SupportCounts struct {
	Open          int `json:"open"`
	WaitingOnUser int `json:"waiting_on_user"`
	Resolved      int `json:"resolved"`
	Closed        int `json:"closed"`
}

type SupportListResult struct {
	Tickets []SupportTicket `json:"tickets"`
	HasMore bool            `json:"has_more"`
	Counts  SupportCounts   `json:"counts"`
}

type SupportAccountLimits struct {
	AppsCount        int  `json:"apps_count"`
	AppLimit         int  `json:"app_limit"`
	UnfundedAppLimit int  `json:"unfunded_app_limit"`
	FundedAppLimit   int  `json:"funded_app_limit"`
	AppLimitReached  bool `json:"app_limit_reached"`
	Funded           bool `json:"funded"`
}

type SupportLiveContext struct {
	AccountRole      string                `json:"account_role,omitempty"`
	AccountSuspended bool                  `json:"account_suspended,omitempty"`
	AccountLimits    *SupportAccountLimits `json:"account_limits,omitempty"`
	AppPhase         string                `json:"app_phase,omitempty"`
	AppMessage       string                `json:"app_message,omitempty"`
	NodeName         string                `json:"node_name,omitempty"`
	InstalledVersion string                `json:"installed_version,omitempty"`
}

type SupportTicketResult struct {
	Ticket      SupportTicket       `json:"ticket"`
	Messages    []SupportMessage    `json:"messages"`
	LiveContext *SupportLiveContext `json:"live_context,omitempty"`
}

type SupportReplyResult struct {
	Ticket      SupportTicket  `json:"ticket"`
	Message     SupportMessage `json:"message"`
	EmailQueued bool           `json:"email_queued,omitempty"`
}

// Incident types (unified Admin + Developer observability).
type IncidentListInput struct {
	Origin string `json:"origin,omitempty"`
	Status string `json:"status,omitempty"`
	Kind   string `json:"kind,omitempty"`
	App    string `json:"app,omitempty"`
	Node   string `json:"node,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

type IncidentUpdateInput struct {
	Incident string `json:"incident"`
	Status   string `json:"status"`
}

type Incident struct {
	ID             string         `json:"id"`
	DedupKey       string         `json:"dedup_key"`
	Origin         string         `json:"origin,omitempty"`
	Owner          string         `json:"owner,omitempty"`
	OwnerEmail     string         `json:"owner_email,omitempty"`
	Kind           string         `json:"kind"`
	Severity       string         `json:"severity"`
	Status         string         `json:"status"`
	App            string         `json:"app,omitempty"`
	AppSlug        string         `json:"app_slug,omitempty"`
	AppName        string         `json:"app_name,omitempty"`
	Product        string         `json:"product,omitempty"`
	ProductVersion string         `json:"product_version,omitempty"`
	Node           string         `json:"node,omitempty"`
	NodeName       string         `json:"node_name,omitempty"`
	Summary        string         `json:"summary"`
	Detail         map[string]any `json:"detail,omitempty"`
	Count          int            `json:"count"`
	FirstSeen      string         `json:"first_seen"`
	LastSeen       string         `json:"last_seen"`
	AckBy          string         `json:"ack_by,omitempty"`
	AckAt          string         `json:"ack_at,omitempty"`
	ResolvedBy     string         `json:"resolved_by,omitempty"`
	ResolvedAt     string         `json:"resolved_at,omitempty"`
}

type IncidentSummary struct {
	Open               int `json:"open"`
	Acknowledged       int `json:"acknowledged"`
	Resolved           int `json:"resolved"`
	Critical           int `json:"critical"`
	OfflineNodes       int `json:"offline_nodes"`
	DegradedApps       int `json:"degraded_apps"`
	RecentHTTP5xx      int `json:"recent_http_5xx"`
	StorageAlerts      int `json:"storage_alerts,omitempty"`
	PlatformAlerts     int `json:"platform_alerts,omitempty"`
	CustomOpen         int `json:"custom_open,omitempty"`
	CustomAcknowledged int `json:"custom_acknowledged,omitempty"`
	CustomResolved     int `json:"custom_resolved,omitempty"`
	CustomCritical     int `json:"custom_critical,omitempty"`
}

type IncidentListResult struct {
	Incidents []Incident      `json:"incidents"`
	HasMore   bool            `json:"has_more"`
	Summary   IncidentSummary `json:"summary"`
}

type IncidentResult struct {
	Incident Incident `json:"incident"`
}

// Admin Wake Stream & Wake Webhook operations.
type WakeTokenInput struct {
	Rotate bool     `json:"rotate,omitempty"`
	Topics []string `json:"topics,omitempty"`
}

type WakeTestInput struct {
	Topic string `json:"topic,omitempty"`
}

type WakeStatusResult struct {
	Mode                string   `json:"mode"`
	Configured          bool     `json:"configured"`
	WakePath            string   `json:"wake_path"`
	WakeHost            string   `json:"wake_host,omitempty"`
	SubscribersTotal    int      `json:"subscribers_total"`
	WildcardSubscribers int      `json:"wildcard_subscribers"`
	ConnectedTopics     []string `json:"connected_topics"`
	AvailableTopics     []string `json:"available_topics"`
}

type WakeTokenResult struct {
	Token       string   `json:"token"`
	WakePath    string   `json:"wake_path"`
	WakeHost    string   `json:"wake_host,omitempty"`
	Mode        string   `json:"mode"`
	Rotatable   bool     `json:"rotatable"`
	Topics      []string `json:"topics"`
	QueueID     string   `json:"queue_id"`
	Seq         uint64   `json:"seq"`
	Subscribers int      `json:"subscribers"`
}

type WakeTestResult struct {
	OK          bool   `json:"ok"`
	Topic       string `json:"topic,omitempty"`
	Seq         uint64 `json:"seq"`
	Subscribers int    `json:"subscribers"`
}

type WakeWebhookSetInput struct {
	Enabled     *bool     `json:"enabled,omitempty"`
	URL         *string   `json:"url,omitempty"`
	Secret      *string   `json:"secret,omitempty"`
	ClearSecret bool      `json:"clear_secret,omitempty"`
	Clear       bool      `json:"clear,omitempty"`
	Topics      *[]string `json:"topics,omitempty"`
}

type WakeWebhookTestInput struct {
	Topic string `json:"topic,omitempty"`
}

type WakeWebhookStatusResult struct {
	Enabled          bool     `json:"enabled"`
	URLConfigured    bool     `json:"url_configured"`
	ReceiverHost     string   `json:"receiver_host,omitempty"`
	SecretConfigured bool     `json:"secret_configured"`
	Topics           []string `json:"topics"`
	AvailableTopics  []string `json:"available_topics"`
	LastStatus       int      `json:"last_status,omitempty"`
	LastError        string   `json:"last_error,omitempty"`
	LastDeliveryAt   string   `json:"last_delivery_at,omitempty"`
	LastTestOK       bool     `json:"last_test_ok"`
	LastTestAt       string   `json:"last_test_at,omitempty"`
}

type WakeWebhookTestResult struct {
	OK         bool   `json:"ok"`
	StatusCode int    `json:"status_code,omitempty"`
	Error      string `json:"error,omitempty"`
}

// AppHTTPMetrics carries privacy-safe, purely numeric HTTP response counters
// aggregated on the node agent from NibRunner's per-app http_log. Never holds
// request paths, query strings, IP addresses, or payload data.
type AppHTTPMetrics struct {
	DeploymentID      string `json:"deploymentId"`
	Seq               int64  `json:"seq"`
	Total             int64  `json:"total"`
	Status4xx         int64  `json:"status4xx"`
	Status5xx         int64  `json:"status5xx"`
	Status502_503_504 int64  `json:"status502_503_504"`
}

func (m *AppHTTPMetrics) Valid() bool {
	if m == nil {
		return true
	}
	return m.Seq >= 0 && m.Seq <= 1<<40 &&
		m.Total >= 0 && m.Total <= 1<<40 &&
		m.Status4xx >= 0 && m.Status4xx <= m.Total &&
		m.Status5xx >= 0 && m.Status5xx <= m.Total &&
		m.Status502_503_504 >= 0 && m.Status502_503_504 <= m.Status5xx
}

// AppRuntimeMetrics carries privacy-safe, purely numeric runtime error counters
// aggregated on the node agent from NibRunner's per-app stdout/stderr JSONL
// logs. Never holds raw log lines, paths, or tenant data.
type AppRuntimeMetrics struct {
	DeploymentID     string `json:"deploymentId"`
	Seq              int64  `json:"seq"`
	LitestreamErrors int64  `json:"litestreamErrors,omitempty"`
	SQLiteErrors     int64  `json:"sqliteErrors,omitempty"`
	Panics           int64  `json:"panics,omitempty"`
}

func (m *AppRuntimeMetrics) Valid() bool {
	if m == nil {
		return true
	}
	return m.Seq >= 0 && m.Seq <= 1<<40 &&
		m.LitestreamErrors >= 0 && m.LitestreamErrors <= 1<<40 &&
		m.SQLiteErrors >= 0 && m.SQLiteErrors <= 1<<40 &&
		m.Panics >= 0 && m.Panics <= 1<<40
}
