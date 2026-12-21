package dropserver

import (
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func init() { register("user.directory", userDirectory) }

type directoryRow struct {
	Developer        bool   `db:"developer" json:"developer"`
	Owner            bool   `db:"owner" json:"owner"`
	Email            string `db:"email" json:"email"`
	Account          string `db:"account" json:"account"`
	Entry            string `db:"entry" json:"entry"`
	Invite           string `db:"invite" json:"invite"`
	Status           string `db:"status" json:"status"`
	Role             string `db:"role" json:"role"`
	Spaces           int    `db:"spaces" json:"apps"`
	Credits          int64  `db:"credits" json:"microcredits"`
	Usage30d         int64  `db:"usage_30d" json:"usage_30d,omitempty"`
	UnfundedAppLimit *int   `db:"unfunded_app_limit" json:"unfunded_app_limit,omitempty"`
	FundedAppLimit   *int   `db:"funded_app_limit" json:"funded_app_limit,omitempty"`
	Joined           string `db:"joined" json:"joined"`
	Total            int    `db:"total" json:"-"`
}

type directorySummary struct {
	Total     int `db:"total" json:"total"`
	Active    int `db:"active" json:"active"`
	Waiting   int `db:"waiting" json:"waiting"`
	Invited   int `db:"invited" json:"invited"`
	Suspended int `db:"suspended" json:"suspended"`
	Revoked   int `db:"revoked" json:"revoked"`
	Expired   int `db:"expired" json:"expired"`
}

func userDirectory(c *Ctx, in *dropapi.DirectoryInput) (any, error) {
	limit, _, err := page(in.Limit, 0)
	if err != nil {
		return nil, err
	}
	if in.Offset < 0 || len(in.Search) > 254 ||
		!slices.Contains([]string{"", "active", "suspended", "waiting", "invited", "revoked", "expired"}, in.Status) ||
		!slices.Contains([]string{"", "admin", "developer", "user"}, in.Role) ||
		!slices.Contains([]string{"", "yes", "no"}, in.Apps) ||
		!slices.Contains([]string{"", "yes", "no", "negative"}, in.Credits) {
		return nil, Invalid("filters", "Choose a supported directory filter.")
	}
	orderBy := "joined DESC, email ASC"
	switch strings.TrimSpace(in.Sort) {
	case "", "newest":
		orderBy = "joined DESC, email ASC"
	case "oldest":
		orderBy = "joined ASC, email ASC"
	case "email":
		orderBy = "email ASC"
	case "apps_desc":
		orderBy = "spaces DESC, email ASC"
	case "credits_asc":
		orderBy = "credits ASC, email ASC"
	case "credits_desc":
		orderBy = "credits DESC, email ASC"
	case "usage_desc":
		orderBy = "usage_30d DESC, email ASC"
	default:
		return nil, Invalid("sort", "Choose newest, oldest, email, apps_desc, credits_asc, credits_desc, or usage_desc.")
	}
	// Include direct invites, established accounts without waitlist records,
	// and verified applicants. Unverified mailbox challenges stay private.
	const directoryCTE = `WITH emails(email) AS (
	SELECT lower(email) FROM users WHERE verified=1 UNION SELECT email_lower FROM invites
	UNION SELECT email FROM drop_waitlist WHERE verified_at!=''),
	latest AS (SELECT id,email_lower,role,revoked_at,expires_at,created,
	row_number() OVER(PARTITION BY email_lower ORDER BY created DESC,id DESC) AS n FROM invites),
	workspaces AS (SELECT owner,COUNT(*) AS spaces FROM apps WHERE deleting=0 GROUP BY owner),
	directory AS (SELECT e.email,COALESCE(u.id,'') account,COALESCE(w.id,'') entry,COALESCE(i.id,'') invite,
	CASE WHEN u.suspended=1 THEN 'suspended' WHEN u.id IS NOT NULL THEN 'active' WHEN i.revoked_at!='' THEN 'revoked'
	WHEN i.expires_at<=strftime('%Y-%m-%d %H:%M:%fZ','now') THEN 'expired' WHEN i.id IS NOT NULL THEN 'invited' ELSE 'waiting' END status,
	COALESCE(u.role,i.role,'user') role,COALESCE(u.role,i.role,'user')='developer' developer,COALESCE(s.spaces,0) spaces,COALESCE(wallet.balance,0) credits,
	COALESCE((SELECT -SUM(l.delta) FROM drop_credit_ledger l WHERE l.owner=u.id AND l.delta<0 AND l.kind IN ('compute','s3','backup_storage','custom_domain') AND l.created>={:since30d}),0) usage_30d,
	wallet.unfunded_app_limit,wallet.funded_app_limit,
	COALESCE(w.verified_at,u.created,i.created) joined FROM emails e
	LEFT JOIN users u ON u.email=e.email COLLATE NOCASE AND u.verified=1
	LEFT JOIN drop_waitlist w ON w.email=e.email AND w.verified_at!=''
	LEFT JOIN latest i ON i.email_lower=e.email AND i.n=1
	LEFT JOIN workspaces s ON s.owner=u.id LEFT JOIN drop_credit_accounts wallet ON wallet.owner=u.id AND (u.role!='admin' OR ({:demoMode}=1 AND lower(u.email)!={:ownerEmail})))`

	const whereClause = `WHERE (instr(email,{:search}) OR instr(account,{:search}))
	AND (status={:status} OR {:status}='') AND (role={:role} OR {:role}='')
	AND ({:spaces}='' OR (spaces>0)=({:spaces}='yes'))
	AND ({:funds}='' OR ({:funds}='yes' AND credits>0) OR ({:funds}='no' AND credits<=0) OR ({:funds}='negative' AND credits<0))`

	demoModeInt := 0
	if isEnterpriseDemoEnabled(c.App) {
		demoModeInt = 1
	}
	since30d := agentStateOf(c.App).clock().Unix() - 30*86400

	var summary directorySummary
	if err := c.App.DB().NewQuery(directoryCTE + `
	SELECT COUNT(*) AS total,
	 COALESCE(SUM(CASE WHEN status='active' THEN 1 ELSE 0 END), 0) AS active,
	 COALESCE(SUM(CASE WHEN status='waiting' THEN 1 ELSE 0 END), 0) AS waiting,
	 COALESCE(SUM(CASE WHEN status='invited' THEN 1 ELSE 0 END), 0) AS invited,
	 COALESCE(SUM(CASE WHEN status='suspended' THEN 1 ELSE 0 END), 0) AS suspended,
	 COALESCE(SUM(CASE WHEN status='revoked' THEN 1 ELSE 0 END), 0) AS revoked,
	 COALESCE(SUM(CASE WHEN status='expired' THEN 1 ELSE 0 END), 0) AS expired
	 FROM directory`).Bind(dbx.Params{"viewer": c.Auth.Id, "demoMode": demoModeInt, "ownerEmail": accountsOf(c.App).owner, "since30d": since30d}).One(&summary); err != nil {
		return nil, err
	}

	params := dbx.Params{
		"viewer":     c.Auth.Id,
		"demoMode":   demoModeInt,
		"ownerEmail": accountsOf(c.App).owner,
		"since30d":   since30d,
		"search":     strings.ToLower(strings.TrimSpace(in.Search)),
		"status":     in.Status,
		"role":       in.Role,
		"spaces":     in.Apps,
		"funds":      in.Credits,
		"limit":      limit,
		"offset":     in.Offset,
	}

	var total int
	if err := c.App.DB().NewQuery(directoryCTE + " SELECT COUNT(*) FROM directory " + whereClause).Bind(params).Row(&total); err != nil {
		return nil, err
	}

	rows := []directoryRow{}
	err = c.App.DB().NewQuery(directoryCTE + `
	SELECT *, email={:ownerEmail} owner FROM directory ` + whereClause + `
	ORDER BY ` + orderBy + ` LIMIT {:limit} OFFSET {:offset}`).Bind(params).All(&rows)
	if err != nil {
		return nil, err
	}
	activationPaused := false
	if !servicesOf(c.App).LegalDocs.ready() {
		activationPaused, err = legalEnrollmentEnabled(c.App)
		if err != nil {
			return nil, err
		}
	}
	waitlistOn, err := waitlistEnabled(c.App)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"users":             rows,
		"total":             total,
		"summary":           summary,
		"activation_paused": activationPaused,
		"waitlist_enabled":  waitlistOn,
	}, nil
}
