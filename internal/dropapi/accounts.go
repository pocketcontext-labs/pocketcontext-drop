package dropapi

// Account and invite operations (milestone M3).

// Invite limits and defaults.
const (
	DefaultInviteDays    = 7
	MaxInviteDays        = 30
	MaxEmailLength       = 254
	DefaultListLimit     = 100
	MaxListLimit         = 500
	InviteStateOpen      = "open"
	InviteStateUsed      = "used"
	InviteStateRevoked   = "revoked"
	InviteStateExpired   = "expired"
	InviteListFilterAll  = "all"
	InviteListFilterOpen = "open"
)

// MeInput is the empty input of "me".
type MeInput struct{}

// MeBadges holds unread/actionable counts for sidebar navigation badges.
type MeBadges struct {
	SupportOpen          int `json:"support_open,omitempty"`
	SupportWaitingOnUser int `json:"support_waiting_on_user,omitempty"`
	IncidentsOpen        int `json:"incidents_open,omitempty"`
	InboxOpen            int `json:"inbox_open,omitempty"`
}

// EnterpriseDemoInfo describes active Drop Enterprise Demo settings for the
// signed-in account. Omitted completely on standard and production Enterprise
// instances.
type EnterpriseDemoInfo struct {
	Enabled       bool     `json:"enabled"`
	CanSwitchRole bool     `json:"can_switch_role"`
	DemoAdmin     bool     `json:"demo_admin,omitempty"`
	Domains       []string `json:"domains,omitempty"`
	OrgName       string   `json:"org_name,omitempty"`
}

// DemoSetRoleInput switches an Enterprise Demo account's active role without
// revoking its session or deleting its existing apps/credit account.
type DemoSetRoleInput struct {
	Role Role `json:"role"`
}

// DemoSetRoleResult returns the updated account view after demo.set_role.
type DemoSetRoleResult struct {
	Role         Role `json:"role"`
	PreviousRole Role `json:"previous_role"`
	Me           Me   `json:"me"`
}

// Edition identifies which of Drop's three product editions this server runs:
// standard (self-serve drop.pocketcontext.com), enterprise (production
// post-contract Drop Enterprise), or enterprise_demo (pre-contract evaluation
// demo with instant role switching).
type Edition string

const (
	EditionStandard       Edition = "standard"
	EditionEnterprise     Edition = "enterprise"
	EditionEnterpriseDemo Edition = "enterprise_demo"
)

// BillingMode selects how an instance accounts for resource usage.
// Prepaid is the default self-serve wallet model (balances, overdraft, Polar
// checkout, and automatic pauses). Metered is the Enterprise model (pure
// consumption measurement in credits under an organization agreement, with no
// wallet balance, overdraft, checkout, or credit holds).
type BillingMode string

const (
	BillingModePrepaid BillingMode = "prepaid"
	BillingModeMetered BillingMode = "metered"
)

// Me is the signed-in account. Admin is true for role admin.
type Me struct {
	AppDomain      string              `json:"app_domain,omitempty"`
	Edition        Edition             `json:"edition,omitempty"`
	OrgName        string              `json:"org_name,omitempty"`
	BillingMode    BillingMode         `json:"billing_mode,omitempty"`
	Credits        *MeCredits          `json:"credits,omitempty"`
	Badges         *MeBadges           `json:"badges,omitempty"`
	HiddenHelp     []string            `json:"hidden_help,omitempty"`
	EnterpriseDemo *EnterpriseDemoInfo `json:"enterprise_demo,omitempty"`
	Hosted         bool                `json:"hosted"`
	ID             string              `json:"id"`
	Email          string              `json:"email"`
	Role           Role                `json:"role"`
	Admin          bool                `json:"admin"`
	Owner          bool                `json:"owner"`
}

// UserPrefsSetInput replaces the signed-in user's dismissed help IDs.
type UserPrefsSetInput struct {
	HiddenHelp []string `json:"hidden_help"`
}

// UserPrefsResult is returned by prefs.get and prefs.set.
type UserPrefsResult struct {
	HiddenHelp []string `json:"hidden_help"`
}

// UserListInput selects one page of accounts, newest first.
type UserListInput struct {
	Limit  int `json:"limit,omitempty"`
	Offset int `json:"offset,omitempty"`
}

// User is an account as admins see it. SignedIn is false until the first
// sign-in (core prunes such accounts after 15 minutes).
type User struct {
	ID               string `json:"id"`
	Email            string `json:"email"`
	Role             Role   `json:"role"`
	Suspended        bool   `json:"suspended"`
	Owner            bool   `json:"owner"`
	SignedIn         bool   `json:"signed_in"`
	InvitedBy        string `json:"invited_by"`
	Created          string `json:"created"`
	UnfundedAppLimit *int   `json:"unfunded_app_limit,omitempty"`
	FundedAppLimit   *int   `json:"funded_app_limit,omitempty"`
}

// UserList is a page of accounts.
type UserList struct {
	Users   []User `json:"users"`
	HasMore bool   `json:"has_more"`
}

// UserSetInput changes one account, named by id or email. Absent fields stay.
type UserSetInput struct {
	User             string `json:"user"`
	Role             *Role  `json:"role,omitempty"`
	Suspended        *bool  `json:"suspended,omitempty"`
	UnfundedAppLimit *int   `json:"unfunded_app_limit,omitempty"`
	FundedAppLimit   *int   `json:"funded_app_limit,omitempty"`
}

// UserResult is the changed account.
type UserResult struct {
	User User `json:"user"`
}

// InviteCreateInput invites one address. Role defaults to user and ExpiresDays
// to DefaultInviteDays.
type InviteCreateInput struct {
	Email       string `json:"email"`
	Role        Role   `json:"role,omitempty"`
	ExpiresDays int    `json:"expires_days,omitempty"`
}

// Invite is one invite. State is derived: open, used, revoked or expired.
type Invite struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	Role      Role   `json:"role"`
	State     string `json:"state"`
	InvitedBy string `json:"invited_by"`
	ExpiresAt string `json:"expires_at"`
	UsedAt    string `json:"used_at"`
	UsedBy    string `json:"used_by"`
	RevokedAt string `json:"revoked_at"`
	Created   string `json:"created"`
}

// InviteCreateResult is the new invite and the sign-in URL the admin shares.
// The URL only opens the reader's sign-in with the address filled in; it
// carries no credential (the invitee signs in with the emailed code).
type InviteCreateResult struct {
	Invite    Invite `json:"invite"`
	SignInURL string `json:"sign_in_url"`
}

// InviteListInput selects invites: State "all" (default) or "open".
type InviteListInput struct {
	State  string `json:"state,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

// InviteList is a page of invites.
type InviteList struct {
	Invites []Invite `json:"invites"`
	HasMore bool     `json:"has_more"`
}

// InviteRevokeInput names the invite to revoke.
type InviteRevokeInput struct {
	Invite string `json:"invite"`
}

// InviteResult is the changed invite.
type InviteResult struct {
	Invite Invite `json:"invite"`
}
