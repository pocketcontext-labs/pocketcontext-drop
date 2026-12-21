package dropserver

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const microcredits int64 = 1_000_000

func init() {
	register("billing.accounts", creditsAccounts)
	register("billing.get", creditsGet)
	register("billing.buy", creditsBuy)
	register("billing.adjust", creditsAdjust)
	register("billing.configure", creditsConfigure)
}

func creditSettings(app core.App) (dropapi.CreditSettings, error) {
	var s dropapi.CreditSettings
	err := app.DB().NewQuery(`SELECT
		euro_micros_per_credit,
		pack,
		cap,
		starting,
		overdraft_limit,
		default_unfunded_app_limit,
		default_funded_app_limit,
		compute_microcredits_per_unit_hour,
		s3_class_a_microcredits_per_1k,
		s3_class_b_microcredits_per_1k,
		s3_egress_microcredits_per_gib,
		s3_storage_microcredits_per_gib_month,
		backup_microcredits_per_gib_month,
		custom_domain_daily_microcredits
		FROM drop_credit_settings WHERE id=1`).One(&s)
	return s, err
}

type creditAccount struct {
	Balance                int64 `db:"balance" json:"balance"`
	Available              int64 `db:"-" json:"available"`
	OverdraftLimit         int64 `db:"-" json:"overdraft_limit"`
	DailyCost              int64 `db:"-" json:"daily_cost"`
	AwakeRate              int64 `db:"-" json:"awake_rate"`
	ActiveRate             int64 `db:"-" json:"active_rate"`
	UsageToday             int64 `db:"-" json:"usage_today,omitempty"`
	Usage30d               int64 `db:"-" json:"usage_30d,omitempty"`
	UsageTotal             int64 `db:"-" json:"usage_total,omitempty"`
	LiveS3Today            int64 `db:"-" json:"live_s3_today,omitempty"`
	LiveS3Updated          int64 `db:"-" json:"live_s3_updated,omitempty"`
	NextExpiryAt           int64 `db:"-" json:"next_expiry_at,omitempty"`
	NextExpiryMicrocredits int64 `db:"-" json:"next_expiry_microcredits,omitempty"`
	Blocked                bool  `db:"blocked" json:"blocked,omitempty"`
	Paid                   bool  `db:"paid" json:"paid"`
	AppsCount              int    `db:"-" json:"apps_count"`
	AppLimit               int    `db:"-" json:"app_limit"`
	UnfundedAppLimit       int    `db:"unfunded_app_limit" json:"unfunded_app_limit"`
	FundedAppLimit         int    `db:"funded_app_limit" json:"funded_app_limit"`
	AppLimitReached        bool   `db:"-" json:"app_limit_reached,omitempty"`
	AppLimitMessage        string `db:"-" json:"app_limit_message,omitempty"`
	AppLimitNextStep       string `db:"-" json:"app_limit_next_step,omitempty"`
	MinTopUpLabel          string `db:"-" json:"min_top_up_label,omitempty"`
}

func balanceOf(app core.App, owner string) (creditAccount, error) {
	var a creditAccount
	if err := app.DB().NewQuery("SELECT balance,paid,blocked,unfunded_app_limit,funded_app_limit FROM drop_credit_accounts WHERE owner={:o}").Bind(dbx.Params{"o": owner}).One(&a); err != nil {
		return a, err
	}
	s, err := creditSettings(app)
	if err != nil {
		return a, err
	}
	if err := app.DB().NewQuery("SELECT COUNT(*) FROM apps WHERE owner={:o} AND deleting=0").Bind(dbx.Params{"o": owner}).Row(&a.AppsCount); err != nil {
		return a, err
	}
	if isMeteredBilling(app) {
		a.Paid = true
		a.Blocked = false
		a.OverdraftLimit = 0
		a.Available = 0
		a.AppLimit = max(a.FundedAppLimit, a.UnfundedAppLimit)
		if a.AppLimit <= 0 {
			a.AppLimit = max(s.DefaultFundedAppLimit, s.DefaultUnfundedAppLimit)
		}
		a.AppLimitReached, a.AppLimitMessage, a.AppLimitNextStep, a.MinTopUpLabel = appLimitGuidance(app, a, s)
		return a, nil
	}
	if a.Balance <= 0 {
		a.AppLimit = a.UnfundedAppLimit
	} else {
		a.AppLimit = a.FundedAppLimit
	}
	a.AppLimitReached, a.AppLimitMessage, a.AppLimitNextStep, a.MinTopUpLabel = appLimitGuidance(app, a, s)
	floor := -s.OverdraftLimit * microcredits
	a.OverdraftLimit = s.OverdraftLimit
	a.Blocked = a.Blocked || a.Balance <= floor
	if a.Blocked {
		a.Available = 0
	} else {
		a.Available = max(0, a.Balance-floor)
	}
	return a, nil
}

func pluralApps(n int) string {
	if n == 1 {
		return "app"
	}
	return "apps"
}

func minTopUpLabel(app core.App, s dropapi.CreditSettings) string {
	var minCents int64
	if polarCfg := servicesOf(app).Polar; polarCfg != nil {
		for _, p := range polarCfg.Packs() {
			if p.AmountCents > 0 && (minCents == 0 || p.AmountCents < minCents) {
				minCents = p.AmountCents
			}
		}
	}
	if minCents == 0 && s.Pack > 0 && s.EuroMicrosPerCredit > 0 {
		minCents = (s.Pack * s.EuroMicrosPerCredit) / 10_000
	}
	if minCents <= 0 {
		minCents = 500
	}
	return fmt.Sprintf("€%d.%02d", minCents/100, minCents%100)
}

func appLimitGuidance(app core.App, state creditAccount, s dropapi.CreditSettings) (reached bool, msg, nextStep, minTopUp string) {
	if isMeteredBilling(app) {
		limit := state.AppLimit
		if limit <= 0 {
			limit = max(state.FundedAppLimit, state.UnfundedAppLimit)
		}
		if state.AppsCount >= limit {
			return true, fmt.Sprintf("You've reached your account limit of %d %s. Delete an unused app or contact support to increase your limit.", limit, pluralApps(limit)), "delete_app", ""
		}
		return false, "", "", ""
	}
	minTopUp = minTopUpLabel(app, s)
	if state.Balance <= 0 {
		if state.AppsCount >= state.UnfundedAppLimit {
			reached = true
			if state.FundedAppLimit > state.UnfundedAppLimit {
				nextStep = "add_credits"
				if state.UnfundedAppLimit == 0 {
					msg = fmt.Sprintf("Add credits (from %s) to create apps. Accounts with a positive credit balance can create up to %d %s.", minTopUp, state.FundedAppLimit, pluralApps(state.FundedAppLimit))
				} else {
					msg = fmt.Sprintf("You've reached the limit of %d %s without credits. Add credits (from %s) to create up to %d %s, or delete an unused app.", state.UnfundedAppLimit, pluralApps(state.UnfundedAppLimit), minTopUp, state.FundedAppLimit, pluralApps(state.FundedAppLimit))
				}
				return
			}
			nextStep = "delete_app"
			msg = fmt.Sprintf("You've reached your account limit of %d %s. Delete an unused app or contact support to increase your limit.", state.UnfundedAppLimit, pluralApps(state.UnfundedAppLimit))
			return
		}
		return false, "", "", minTopUp
	}
	if state.AppsCount >= state.FundedAppLimit {
		return true, fmt.Sprintf("You've reached your account limit of %d %s. Delete an unused app or contact support to increase your limit.", state.FundedAppLimit, pluralApps(state.FundedAppLimit)), "delete_app", minTopUp
	}
	return false, "", "", minTopUp
}

func allowAppCreation(app core.App, owner string) error {
	state, err := balanceOf(app, owner)
	if err != nil {
		return err
	}
	if state.AppLimitReached {
		return Conflict(dropapi.CodeAppLimitReached, state.AppLimitMessage)
	}
	return nil
}

func accountUsageSummary(app core.App, owner string, now int64) (today, days30, total int64, err error) {
	utcNow := time.Unix(now, 0).UTC()
	startOfDay := time.Date(utcNow.Year(), utcNow.Month(), utcNow.Day(), 0, 0, 0, 0, time.UTC).Unix()
	since30d := now - 30*86400
	err = app.DB().NewQuery(`SELECT
	 COALESCE(SUM(CASE WHEN created>={:today} THEN -delta ELSE 0 END), 0),
	 COALESCE(SUM(CASE WHEN created>={:since30d} THEN -delta ELSE 0 END), 0),
	 COALESCE(SUM(-delta), 0)
	 FROM drop_credit_ledger
	 WHERE owner={:o} AND delta<0 AND kind IN ('compute','s3','backup_storage','custom_domain')`).
		Bind(dbx.Params{"o": owner, "today": startOfDay, "since30d": since30d}).Row(&today, &days30, &total)
	return today, days30, total, err
}

func accountBurnSummary(app core.App, owner string, now int64) (dailyCost, awakeRate, activeRate int64, err error) {
	const week int64 = 7 * 86400
	var recentSpend, firstDebit int64
	err = app.DB().NewQuery(`SELECT
	 COALESCE((SELECT -SUM(delta) FROM drop_credit_ledger WHERE owner={:o} AND delta<0 AND kind IN ('compute','backup_storage','s3','custom_domain') AND created>={:since}), 0),
	 COALESCE((SELECT MIN(created) FROM drop_credit_ledger WHERE owner={:o} AND delta<0 AND kind IN ('compute','backup_storage','s3','custom_domain')), 0)`).
		Bind(dbx.Params{"o": owner, "since": now - week}).Row(&recentSpend, &firstDebit)
	if err != nil {
		return 0, 0, 0, err
	}
	if recentSpend > 0 {
		days := int64(7)
		if firstDebit > 0 && now-firstDebit < week {
			days = max(int64(1), (now-firstDebit+86399)/86400)
		}
		dailyCost = recentSpend / days
	}
	err = app.DB().NewQuery(`SELECT
	 COALESCE(SUM(CASE WHEN m.awake=1 AND a.archived=0 AND a.deleting=0 AND a.admin_suspended=0 AND a.desired_state<>'stopped' THEN m.units ELSE 0 END), 0),
	 COALESCE(SUM(CASE WHEN a.archived=0 AND a.deleting=0 AND a.admin_suspended=0 AND a.desired_state<>'stopped' AND a.current_release<>'' THEN
	   COALESCE(e.units, CASE WHEN a.beta_digest<>'' OR a.private_tiered=1 THEN max(1, CAST(a.memory_mib/256 AS INTEGER)) ELSE a.vcpu END)
	 ELSE 0 END), 0)
	 FROM apps a
	 LEFT JOIN placements p ON p.app=a.id
	 LEFT JOIN drop_credit_executions e ON e.app=a.id AND e.deployment=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER)
	 LEFT JOIN drop_credit_meter m ON m.app=a.id AND m.node=p.node AND m.deployment=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER)
	 WHERE a.owner={:o}`).Bind(dbx.Params{"o": owner}).Row(&awakeRate, &activeRate)
	return dailyCost, awakeRate, activeRate, err
}

type creditEntry struct {
	ID      int64  `db:"id" json:"id"`
	Kind    string `db:"kind" json:"kind"`
	Delta   int64  `db:"delta" json:"delta"`
	App     string `db:"app" json:"app"`
	Created int64  `db:"created" json:"created"`
}

type creditApp struct {
	ID               string `db:"id" json:"id"`
	Name             string `db:"name" json:"name"`
	DeveloperPrivate bool   `db:"developer_private" json:"developer_private,omitempty"`
	AdminSuspended   bool   `db:"admin_suspended" json:"admin_suspended,omitempty"`
	Awake            bool   `db:"awake" json:"awake"`
	Rate         int64  `db:"rate" json:"rate"`
	TierRate     int64  `db:"tier_rate" json:"tier_rate"`
	Compute      int64  `db:"compute" json:"compute"`
	S3           int64  `db:"s3" json:"s3"`
	LiveS3       int64  `db:"-" json:"live_s3,omitempty"`
	Backup       int64  `db:"backup_storage" json:"backup_storage"`
	CustomDomain int64  `db:"custom_domain" json:"custom_domain,omitempty"`
}

func creditsGet(c *Ctx, in *dropapi.CreditViewInput) (any, error) {
	owner := in.Account
	if owner == "" {
		owner = c.Auth.Id
	}
	if owner != c.Auth.Id && !c.Admin {
		return nil, NotFound("Account")
	}
	account, err := c.App.FindRecordById("users", owner)
	if err != nil {
		return nil, NotFound("Account")
	}
	if in.Account == "" {
		if hostedAdmin(c.App, account) {
			return nil, NotFound("Account")
		}
	} else if accountIsWalletlessAdmin(c.App, account) {
		return nil, NotFound("Account")
	}
	now := agentStateOf(c.App).clock().Unix()
	metered := isMeteredBilling(c.App)
	if !metered {
		if err := expireOwnerCredits(c.App, owner, now); err != nil {
			return nil, err
		}
	}
	state, err := balanceOf(c.App, owner)
	if err != nil {
		return nil, err
	}
	lots := []CreditLot{}
	if !metered {
		lots, err = openCreditLots(c.App, owner)
		if err != nil {
			return nil, err
		}
		if len(lots) > 0 {
			nextExp := lots[0].ExpiresAt
			var expiringSum int64
			for _, lot := range lots {
				if lot.ExpiresAt != nextExp {
					break
				}
				expiringSum += lot.RemainingMicrocredits
			}
			state.NextExpiryAt = nextExp
			state.NextExpiryMicrocredits = expiringSum
		}
	}
	state.DailyCost, state.AwakeRate, state.ActiveRate, err = accountBurnSummary(c.App, owner, now)
	if err != nil {
		return nil, err
	}
	state.UsageToday, state.Usage30d, state.UsageTotal, err = accountUsageSummary(c.App, owner, now)
	if err != nil {
		return nil, err
	}
	s, err := creditSettings(c.App)
	if err != nil {
		return nil, err
	}
	entries := []creditEntry{}
	limit, offset, err := page(in.Limit, in.Offset)
	if err != nil {
		return nil, err
	}
	if in.Before < 0 {
		return nil, Invalid("before", "Choose a non-negative entry ID.")
	}
	kindGuard := "1=1"
	if metered {
		kindGuard = "kind IN ('compute','s3','backup_storage','custom_domain')"
	}
	params := dbx.Params{"o": owner, "before": in.Before,
		"kind": in.Kind, "q": strings.TrimSpace(strings.ToLower(in.Search)), "limit": limit + 1, "offset": offset}
	err = c.App.DB().NewQuery(`WITH visible AS (SELECT id,kind,delta,l.app AS app,
 created FROM drop_credit_ledger l WHERE owner={:o} AND ` + kindGuard + ` AND ({:before}=0 OR id<{:before}) AND ({:kind}='' OR kind={:kind}))
 SELECT v.* FROM visible v LEFT JOIN apps a ON a.id=v.app
 WHERE {:q}='' OR instr(lower(v.app),{:q})>0 OR instr(lower(a.name),{:q})>0 OR instr(lower(a.slug),{:q})>0 OR instr(lower(v.kind),{:q})>0
 OR instr(CASE v.kind WHEN 's3' THEN 's3 & egress storage' WHEN 'backup_storage' THEN 'backup storage' WHEN 'custom_domain' THEN 'custom domain' WHEN 'compute' THEN 'app runtime' WHEN 'expiry' THEN 'expired credits' WHEN 'refund' THEN 'refund' ELSE '' END,{:q})>0
 ORDER BY v.id DESC LIMIT {:limit} OFFSET {:offset}`).Bind(params).All(&entries)
	if err != nil {
		return nil, err
	}
	hasMore := len(entries) > limit
	if hasMore {
		entries = entries[:limit]
	}
	apps := []creditApp{}
	err = c.App.DB().NewQuery(`SELECT a.id,a.name,a.developer_private,a.admin_suspended,
 CASE WHEN m.awake=1 AND a.archived=0 AND a.admin_suspended=0 AND a.desired_state<>'stopped' THEN 1 ELSE 0 END AS awake,
 CASE WHEN m.awake=1 AND a.archived=0 AND a.admin_suspended=0 AND a.desired_state<>'stopped' THEN m.units ELSE 0 END AS rate,
 CASE WHEN a.archived=0 AND a.admin_suspended=0 AND a.desired_state<>'stopped' AND a.current_release<>'' THEN
   COALESCE(e.units, CASE WHEN a.beta_digest<>'' OR a.private_tiered=1 THEN max(1, CAST(a.memory_mib/256 AS INTEGER)) ELSE a.vcpu END)
 ELSE 0 END AS tier_rate,
 COALESCE(-SUM(CASE WHEN l.kind='compute' THEN l.delta END),0) AS compute,
 COALESCE(-SUM(CASE WHEN l.kind='s3' THEN l.delta END),0) AS s3,
 COALESCE(-SUM(CASE WHEN l.kind='backup_storage' THEN l.delta END),0) AS backup_storage,
 COALESCE(-SUM(CASE WHEN l.kind='custom_domain' THEN l.delta END),0) AS custom_domain
 FROM apps a
 LEFT JOIN placements p ON p.app=a.id
 LEFT JOIN drop_credit_executions e ON e.app=a.id AND e.deployment=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER)
 LEFT JOIN drop_credit_meter m ON m.app=a.id AND m.node=p.node AND m.deployment=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER)
 LEFT JOIN drop_credit_ledger l ON l.app=a.id AND l.owner=a.owner
 WHERE a.owner={:o} AND a.deleting=0 GROUP BY a.id ORDER BY a.name,a.id`).Bind(dbx.Params{"o": owner}).All(&apps)
	if err != nil {
		return nil, err
	}
	if len(apps) > 0 {
		ids := make([]string, len(apps))
		for i, a := range apps {
			ids[i] = a.ID
		}
		storedByApp, err := latestStoredByApps(c.App, ids)
		if err != nil {
			return nil, err
		}
		nowTime := agentStateOf(c.App).clock().UTC()
		for i := range apps {
			if est := liveS3EstimateForApp(c.App, apps[i].ID, storedByApp[apps[i].ID], nowTime, s); est != nil {
				apps[i].LiveS3 = est.EstimatedMicros
				state.LiveS3Today += est.EstimatedMicros
				if est.UpdatedAt > state.LiveS3Updated {
					state.LiveS3Updated = est.UpdatedAt
				}
			}
		}
	}
	ordersLimit := in.OrdersLimit
	if ordersLimit == 0 {
		ordersLimit = 10
	}
	if ordersLimit < 1 || ordersLimit > 50 {
		return nil, Invalid("orders_limit", "Choose between 1 and 50 orders per page.")
	}
	if in.OrdersOffset < 0 || in.OrdersOffset > 100_000 {
		return nil, Invalid("orders_offset", "Choose a non-negative orders offset.")
	}
	orders := []polarOrderView{}
	var ordersTotal int
	var ordersHasMore bool
	if !metered {
		orders, ordersTotal, ordersHasMore, err = customerPolarOrdersPage(c.App, owner, now, s, ordersLimit, in.OrdersOffset)
		if err != nil {
			return nil, err
		}
	}
	resp := map[string]any{
		"account":         owner,
		"state":           state,
		"settings":        s,
		"entries":         entries,
		"apps":            apps,
		"lots":            lots,
		"orders":          orders,
		"orders_total":    ordersTotal,
		"orders_has_more": ordersHasMore,
		"has_more":        hasMore,
	}
	if metered {
		resp["billing_mode"] = dropapi.BillingModeMetered
	}
	if polarCfg := servicesOf(c.App).Polar; polarCfg != nil && !metered && !isEnterpriseDemoEnabled(c.App) {
		type billingPack struct {
			Pack        string `json:"pack"`
			AmountCents int64  `json:"amount_cents"`
			Credits     int64  `json:"credits"`
		}
		packs := make([]billingPack, 0, len(polarCfg.Packs()))
		for _, p := range polarCfg.Packs() {
			micros, err := centsToMicrocredits(p.AmountCents, s)
			if err != nil {
				return nil, err
			}
			packs = append(packs, billingPack{
				Pack:        p.Slug,
				AmountCents: p.AmountCents,
				Credits:     micros / microcredits,
			})
		}
		resp["billing"] = map[string]any{
			"provider":    "polar",
			"environment": polarCfg.Environment,
			"packs":       packs,
		}
	}
	return resp, nil
}

func creditsConfigure(c *Ctx, in *dropapi.CreditConfigureInput) (any, error) {
	if in.EuroMicrosPerCredit == nil &&
		in.Pack == nil &&
		in.Cap == nil &&
		in.Starting == nil &&
		in.OverdraftLimit == nil &&
		in.DefaultUnfundedAppLimit == nil &&
		in.DefaultFundedAppLimit == nil &&
		in.ComputeMicrocreditsPerUnitHour == nil &&
		in.S3ClassAMicrocreditsPer1K == nil &&
		in.S3ClassBMicrocreditsPer1K == nil &&
		in.S3EgressMicrocreditsPerGiB == nil &&
		in.S3StorageMicrocreditsPerGiBMo == nil &&
		in.BackupMicrocreditsPerGiBMo == nil &&
		in.CustomDomainDailyMicrocredits == nil {
		return nil, Invalid("settings", "Change at least one credit setting.")
	}
	before, err := creditSettings(c.App)
	if err != nil {
		return nil, err
	}
	s := before
	if in.EuroMicrosPerCredit != nil {
		s.EuroMicrosPerCredit = *in.EuroMicrosPerCredit
	}
	if in.Pack != nil {
		s.Pack = *in.Pack
	}
	if in.Cap != nil {
		s.Cap = *in.Cap
	}
	if in.Starting != nil {
		s.Starting = *in.Starting
	}
	if in.OverdraftLimit != nil {
		s.OverdraftLimit = *in.OverdraftLimit
	}
	if in.DefaultUnfundedAppLimit != nil {
		s.DefaultUnfundedAppLimit = *in.DefaultUnfundedAppLimit
	}
	if in.DefaultFundedAppLimit != nil {
		s.DefaultFundedAppLimit = *in.DefaultFundedAppLimit
	}
	if in.ComputeMicrocreditsPerUnitHour != nil {
		s.ComputeMicrocreditsPerUnitHour = *in.ComputeMicrocreditsPerUnitHour
	}
	if in.S3ClassAMicrocreditsPer1K != nil {
		s.S3ClassAMicrocreditsPer1K = *in.S3ClassAMicrocreditsPer1K
	}
	if in.S3ClassBMicrocreditsPer1K != nil {
		s.S3ClassBMicrocreditsPer1K = *in.S3ClassBMicrocreditsPer1K
	}
	if in.S3EgressMicrocreditsPerGiB != nil {
		s.S3EgressMicrocreditsPerGiB = *in.S3EgressMicrocreditsPerGiB
	}
	if in.S3StorageMicrocreditsPerGiBMo != nil {
		s.S3StorageMicrocreditsPerGiBMo = *in.S3StorageMicrocreditsPerGiBMo
	}
	if in.BackupMicrocreditsPerGiBMo != nil {
		s.BackupMicrocreditsPerGiBMo = *in.BackupMicrocreditsPerGiBMo
	}
	if in.CustomDomainDailyMicrocredits != nil {
		s.CustomDomainDailyMicrocredits = *in.CustomDomainDailyMicrocredits
	}
	if s.Pack < 1 || s.Pack > s.Cap || s.Cap > 1_000_000 || s.Starting < 0 || s.Starting > s.Cap || s.OverdraftLimit < 0 || s.OverdraftLimit > 1_000_000 || s.EuroMicrosPerCredit < 1 || s.EuroMicrosPerCredit > 1_000_000 {
		return nil, Invalid("settings", "Choose positive credit values, a non-negative overdraft limit, and a pack and initial grant within the cap.")
	}
	if s.ComputeMicrocreditsPerUnitHour < 0 || s.ComputeMicrocreditsPerUnitHour > 1_000_000_000 ||
		s.S3ClassAMicrocreditsPer1K < 0 || s.S3ClassAMicrocreditsPer1K > 1_000_000_000 ||
		s.S3ClassBMicrocreditsPer1K < 0 || s.S3ClassBMicrocreditsPer1K > 1_000_000_000 {
		return nil, Invalid("settings", "Choose non-negative compute and S3 request tariffs up to 1,000 credits.")
	}
	if s.S3EgressMicrocreditsPerGiB < 0 || s.S3EgressMicrocreditsPerGiB > 10_000_000_000 ||
		s.S3StorageMicrocreditsPerGiBMo < 0 || s.S3StorageMicrocreditsPerGiBMo > 10_000_000_000 ||
		s.BackupMicrocreditsPerGiBMo < 0 || s.BackupMicrocreditsPerGiBMo > 10_000_000_000 {
		return nil, Invalid("settings", "Choose non-negative egress, storage, and backup tariffs up to 10,000 credits.")
	}
	if s.CustomDomainDailyMicrocredits < 0 || s.CustomDomainDailyMicrocredits > 10_000_000_000 {
		return nil, Invalid("custom_domain_daily_microcredits", "Choose a custom domain daily price between 0 and 10,000 credits (10,000,000,000 microcredits).")
	}
	if s.DefaultUnfundedAppLimit < 0 || s.DefaultUnfundedAppLimit > 10_000 {
		return nil, Invalid("default_unfunded_app_limit", "Choose a default unfunded app limit between 0 and 10,000.")
	}
	if s.DefaultFundedAppLimit < 1 || s.DefaultFundedAppLimit > 10_000 {
		return nil, Invalid("default_funded_app_limit", "Choose a default funded app limit between 1 and 10,000.")
	}
	if s.DefaultUnfundedAppLimit > s.DefaultFundedAppLimit {
		return nil, Invalid("default_unfunded_app_limit", "The default unfunded app limit cannot exceed the default funded app limit.")
	}
	_, err = c.App.DB().Update("drop_credit_settings", dbx.Params{
		"pack":                                  s.Pack,
		"cap":                                   s.Cap,
		"starting":                              s.Starting,
		"overdraft_limit":                       s.OverdraftLimit,
		"euro_micros_per_credit":                s.EuroMicrosPerCredit,
		"default_unfunded_app_limit":            s.DefaultUnfundedAppLimit,
		"default_funded_app_limit":              s.DefaultFundedAppLimit,
		"compute_microcredits_per_unit_hour":    s.ComputeMicrocreditsPerUnitHour,
		"s3_class_a_microcredits_per_1k":        s.S3ClassAMicrocreditsPer1K,
		"s3_class_b_microcredits_per_1k":        s.S3ClassBMicrocreditsPer1K,
		"s3_egress_microcredits_per_gib":        s.S3EgressMicrocreditsPerGiB,
		"s3_storage_microcredits_per_gib_month": s.S3StorageMicrocreditsPerGiBMo,
		"backup_microcredits_per_gib_month":     s.BackupMicrocreditsPerGiBMo,
		"custom_domain_daily_microcredits":      s.CustomDomainDailyMicrocredits,
	}, dbx.HashExp{"id": 1}).Execute()
	if err != nil {
		return nil, err
	}
	// Re-evaluate blocked state if overdraft_limit tightened. Accounts already
	// blocked stay blocked until their balance returns strictly above 0.
	floor := -s.OverdraftLimit * microcredits
	if _, err := c.App.DB().NewQuery("UPDATE drop_credit_accounts SET blocked=1 WHERE balance<={:f}").Bind(dbx.Params{"f": floor}).Execute(); err != nil {
		return nil, err
	}
	var newlyBlocked []string
	if err := c.App.DB().NewQuery(`SELECT DISTINCT a.owner FROM apps a
		JOIN drop_credit_accounts c ON c.owner=a.owner
		WHERE c.blocked=1 AND a.archived=0 AND a.desired_state!='stopped'`).Column(&newlyBlocked); err != nil {
		return nil, err
	}
	for _, owner := range newlyBlocked {
		state, err := balanceOf(c.App, owner)
		if err != nil {
			return nil, err
		}
		if err := enforceCredits(c.App, owner, state); err != nil {
			return nil, err
		}
	}
	// Release holds for accounts that are not blocked.
	var heldOwners []string
	if err := c.App.DB().NewQuery("SELECT DISTINCT a.owner FROM drop_credit_holds h JOIN apps a ON a.id=h.app").Column(&heldOwners); err != nil {
		return nil, err
	}
	resumed := false
	for _, owner := range heldOwners {
		state, err := balanceOf(c.App, owner)
		if err != nil {
			return nil, err
		}
		if !state.Blocked {
			if err := resumeCreditHolds(c.App, owner); err != nil {
				return nil, err
			}
			resumed = true
		}
	}
	if resumed {
		if err := syncDesiredSeqs(c.App); err != nil {
			return nil, err
		}
	}
	c.Event(Event{Detail: map[string]any{"before": before, "after": s}})
	return s, nil
}

func creditsBuy(c *Ctx, _ *dropapi.MeInput) (any, error) {
	if isMeteredBilling(c.App) {
		return nil, Conflict("metered_billing", "Credit purchases are disabled in metered Enterprise mode.")
	}
	if isEnterpriseDemoEnabled(c.App) {
		return nil, Conflict("enterprise_demo_mode", "Credit purchases are disabled in Enterprise Demo mode.")
	}
	svc := servicesOf(c.App)
	if svc.Polar != nil {
		return nil, Conflict("polar_billing_enabled", "Simulated credit purchases are disabled while Polar billing is active. Use billing.checkout.")
	}
	if !svc.AllowSimulatedCredits {
		return nil, &dropapi.Error{
			Status:  http.StatusServiceUnavailable,
			Code:    "billing_unavailable",
			Message: "Billing is not configured on this server.",
		}
	}
	s, err := creditSettings(c.App)
	if err != nil {
		return nil, err
	}
	return creditChange(c, c.Auth.Id, "purchase", s.Pack*microcredits, s)
}

func creditsAdjust(c *Ctx, in *dropapi.CreditAdjustment) (any, error) {
	if isMeteredBilling(c.App) {
		return nil, Conflict("metered_billing", "Credit balance adjustments are disabled in metered Enterprise mode.")
	}
	if account, err := c.App.FindRecordById("users", in.Account); err != nil || accountIsWalletlessAdmin(c.App, account) {
		return nil, NotFound("Account")
	}
	s, err := creditSettings(c.App)
	if err != nil {
		return nil, err
	}
	floor := -s.OverdraftLimit * microcredits
	delta := in.Microcredits
	if target := in.TargetMicrocredits; target != nil {
		if delta != 0 || *target < floor || *target > s.Cap*microcredits {
			return nil, Invalid("target_microcredits", "Choose a balance between the overdraft limit and the credit cap.")
		}
		state, err := balanceOf(c.App, in.Account)
		if err != nil {
			return nil, err
		}
		delta = *target - state.Balance
	}
	return creditChange(c, in.Account, "adjustment", delta, s)
}

func creditChange(c *Ctx, owner, kind string, delta int64, s dropapi.CreditSettings) (any, error) {
	if c.creditKey == "" {
		return nil, Invalid("idempotency_key", "Supply a unique idempotency key for this transaction.")
	}
	now := agentStateOf(c.App).clock().Unix()
	if err := reconcileAndExpireCreditsTx(c.App, owner, now); err != nil {
		return nil, err
	}
	state, err := balanceOf(c.App, owner)
	if err != nil {
		return nil, err
	}
	var found int
	if err := c.App.DB().NewQuery("SELECT COUNT(*) FROM drop_credit_ledger WHERE source={:s}").Bind(dbx.Params{"s": c.creditKey}).Row(&found); err != nil {
		return nil, err
	}
	if found > 0 {
		return nil, Conflict(dropapi.CodeIdempotencyConflict, "This credit transaction was already applied.")
	}
	floor := -s.OverdraftLimit * microcredits
	capLimit := s.Cap * microcredits
	if delta == 0 || (delta < 0 && delta < floor-state.Balance) {
		return nil, Invalid("microcredits", "The adjustment must change the balance and stay at or above the overdraft limit.")
	}
	if delta > 0 && delta > capLimit-state.Balance {
		return nil, Conflict("credit_cap", fmt.Sprintf("This transaction would exceed the balance cap of %d credits.", s.Cap))
	}
	if err := appendCredit(c.App, owner, "", kind, c.creditKey, delta); err != nil {
		return nil, err
	}
	if err := reconcileAndExpireCreditsTx(c.App, owner, now); err != nil {
		return nil, err
	}
	if err := settleWalletChange(c.App, owner, state); err != nil {
		return nil, err
	}
	c.Event(Event{SubjectUser: owner, Detail: map[string]any{"microcredits": delta}})
	return balanceOf(c.App, owner)
}

func appendCredit(tx core.App, owner, app, kind, source string, delta int64) error {
	return appendCreditAt(tx, owner, app, kind, source, delta, agentStateOf(tx).clock().Unix())
}

func appendCreditAt(tx core.App, owner, app, kind, source string, delta, created int64) error {
	_, err := tx.DB().Insert("drop_credit_ledger", dbx.Params{"owner": owner, "app": app, "kind": kind, "source": source, "delta": delta, "created": created}).Execute()
	return err
}

func creditsAccounts(c *Ctx, in *dropapi.CreditAccountListInput) (any, error) {
	limit, offset, err := page(in.Limit, in.Offset)
	if err != nil {
		return nil, err
	}
	type summary struct {
		ID               string `db:"id" json:"id"`
		Email            string `db:"email" json:"email"`
		Balance          int64  `db:"balance" json:"balance"`
		Blocked          bool   `db:"blocked" json:"blocked,omitempty"`
		Overdraft        bool   `db:"overdraft" json:"overdraft,omitempty"`
		Disputed         int    `db:"disputed" json:"disputed,omitempty"`
		Purchases        int64  `db:"purchases" json:"purchases"`
		S3Spend30        int64  `db:"s3_30d" json:"s3_30d,omitempty"`
		UsageToday       int64  `db:"usage_today" json:"usage_today,omitempty"`
		Usage30d         int64  `db:"usage_30d" json:"usage_30d,omitempty"`
		UsageTotal       int64  `db:"usage_total" json:"usage_total,omitempty"`
		AppsCount        int    `db:"apps_count" json:"apps_count"`
		UnfundedAppLimit int    `db:"unfunded_app_limit" json:"unfunded_app_limit"`
		FundedAppLimit   int    `db:"funded_app_limit" json:"funded_app_limit"`
	}
	type fleetSummary struct {
		TotalAccounts     int   `db:"total_accounts" json:"total_accounts"`
		BlockedAccounts   int   `db:"blocked_accounts" json:"blocked_accounts"`
		OverdraftAccounts int   `db:"overdraft_accounts" json:"overdraft_accounts"`
		DisputedAccounts  int   `db:"disputed_accounts" json:"disputed_accounts"`
		TotalApps         int   `db:"total_apps" json:"total_apps,omitempty"`
		UsageToday        int64 `db:"usage_today" json:"usage_today,omitempty"`
		Usage30d          int64 `db:"usage_30d" json:"usage_30d,omitempty"`
		UsageTotal        int64 `db:"usage_total" json:"usage_total,omitempty"`
		Compute30d        int64 `db:"compute_30d" json:"compute_30d,omitempty"`
		S330d             int64 `db:"s3_30d" json:"s3_30d,omitempty"`
		Backup30d         int64 `db:"backup_30d" json:"backup_30d,omitempty"`
		CustomDomain30d   int64 `db:"custom_domain_30d" json:"custom_domain_30d,omitempty"`
	}
	rows := []summary{}
	query := strings.ToLower(strings.TrimSpace(in.Search))
	if len(query) > 254 {
		return nil, Invalid("search", "Search by email, account ID, or Polar order ID (up to 254 bytes).")
	}
	statusFilter := strings.ToLower(strings.TrimSpace(in.Status))
	var statusClause string
	switch statusFilter {
	case "", "all":
		statusClause = "1=1"
	case "blocked":
		statusClause = "(c.blocked=1 OR c.balance<=-(SELECT overdraft_limit*1000000 FROM drop_credit_settings WHERE id=1))"
	case "overdraft":
		statusClause = "c.balance<0"
	case "positive":
		statusClause = "c.balance>0"
	case "paid":
		statusClause = "c.paid=1"
	case "disputed":
		statusClause = "EXISTS(SELECT 1 FROM credit_transactions ct WHERE ct.owner=u.id AND ct.disputed=1)"
	default:
		return nil, Invalid("status", "Choose all, blocked, overdraft, positive, paid, or disputed.")
	}
	orderBy := "u.email, u.id"
	switch strings.TrimSpace(in.Sort) {
	case "", "email":
		orderBy = "u.email, u.id"
	case "balance_asc":
		orderBy = "c.balance ASC, u.email, u.id"
	case "blocked":
		orderBy = "blocked DESC, c.balance ASC, u.email, u.id"
	case "s3_30d":
		orderBy = "s3_30d DESC, c.balance ASC, u.email, u.id"
	case "purchases_desc":
		orderBy = "purchases DESC, u.email, u.id"
	case "usage_30d_desc":
		orderBy = "usage_30d DESC, u.email, u.id"
	case "usage_total_desc":
		orderBy = "usage_total DESC, u.email, u.id"
	case "apps_desc":
		orderBy = "apps_count DESC, u.email, u.id"
	default:
		return nil, Invalid("sort", "Choose email, balance_asc, blocked, s3_30d, purchases_desc, usage_30d_desc, usage_total_desc, or apps_desc.")
	}
	now := agentStateOf(c.App).clock().Unix()
	metered := isMeteredBilling(c.App)
	if !metered {
		if err := ExpireAllCredits(c.App, now); err != nil {
			return nil, err
		}
	}
	utcNow := time.Unix(now, 0).UTC()
	startOfDay := time.Date(utcNow.Year(), utcNow.Month(), utcNow.Day(), 0, 0, 0, 0, time.UTC).Unix()
	since30d := now - 30*86400

	demoOn := isEnterpriseDemoEnabled(c.App)
	ownerEmail := accountsOf(c.App).owner
	roleGuard := `u.role!='admin'`
	if demoOn {
		roleGuard = `lower(u.email)!={:ownerEmail}`
	}

	var fleet fleetSummary
	err = c.App.DB().NewQuery(`SELECT
	 COUNT(*) AS total_accounts,
	 COALESCE(SUM(CASE WHEN c.blocked=1 OR c.balance<=-(SELECT overdraft_limit*1000000 FROM drop_credit_settings WHERE id=1) THEN 1 ELSE 0 END), 0) AS blocked_accounts,
	 COALESCE(SUM(CASE WHEN c.balance<0 THEN 1 ELSE 0 END), 0) AS overdraft_accounts,
	 COALESCE(SUM(CASE WHEN EXISTS(SELECT 1 FROM credit_transactions ct WHERE ct.owner=u.id AND ct.disputed=1) THEN 1 ELSE 0 END), 0) AS disputed_accounts,
	 COALESCE((SELECT COUNT(*) FROM apps a JOIN users au ON au.id=a.owner WHERE a.deleting=0 AND ` + strings.ReplaceAll(roleGuard, "u.", "au.") + `), 0) AS total_apps,
	 COALESCE((SELECT -SUM(l.delta) FROM drop_credit_ledger l JOIN users lu ON lu.id=l.owner WHERE l.delta<0 AND l.kind IN ('compute','s3','backup_storage','custom_domain') AND l.created>={:today} AND ` + strings.ReplaceAll(roleGuard, "u.", "lu.") + `), 0) AS usage_today,
	 COALESCE((SELECT -SUM(l.delta) FROM drop_credit_ledger l JOIN users lu ON lu.id=l.owner WHERE l.delta<0 AND l.kind IN ('compute','s3','backup_storage','custom_domain') AND l.created>={:since} AND ` + strings.ReplaceAll(roleGuard, "u.", "lu.") + `), 0) AS usage_30d,
	 COALESCE((SELECT -SUM(l.delta) FROM drop_credit_ledger l JOIN users lu ON lu.id=l.owner WHERE l.delta<0 AND l.kind IN ('compute','s3','backup_storage','custom_domain') AND ` + strings.ReplaceAll(roleGuard, "u.", "lu.") + `), 0) AS usage_total,
	 COALESCE((SELECT -SUM(l.delta) FROM drop_credit_ledger l JOIN users lu ON lu.id=l.owner WHERE l.delta<0 AND l.kind='compute' AND l.created>={:since} AND ` + strings.ReplaceAll(roleGuard, "u.", "lu.") + `), 0) AS compute_30d,
	 COALESCE((SELECT -SUM(l.delta) FROM drop_credit_ledger l JOIN users lu ON lu.id=l.owner WHERE l.delta<0 AND l.kind='s3' AND l.created>={:since} AND ` + strings.ReplaceAll(roleGuard, "u.", "lu.") + `), 0) AS s3_30d,
	 COALESCE((SELECT -SUM(l.delta) FROM drop_credit_ledger l JOIN users lu ON lu.id=l.owner WHERE l.delta<0 AND l.kind='backup_storage' AND l.created>={:since} AND ` + strings.ReplaceAll(roleGuard, "u.", "lu.") + `), 0) AS backup_30d,
	 COALESCE((SELECT -SUM(l.delta) FROM drop_credit_ledger l JOIN users lu ON lu.id=l.owner WHERE l.delta<0 AND l.kind='custom_domain' AND l.created>={:since} AND ` + strings.ReplaceAll(roleGuard, "u.", "lu.") + `), 0) AS custom_domain_30d
	 FROM users u JOIN drop_credit_accounts c ON c.owner=u.id
	 WHERE ` + roleGuard).Bind(dbx.Params{"ownerEmail": ownerEmail, "today": startOfDay, "since": since30d}).One(&fleet)
	if err != nil {
		return nil, err
	}

	whereClause := roleGuard + ` AND ` + statusClause + ` AND ({:q}='' OR instr(lower(u.email),{:q})>0 OR instr(lower(u.id),{:q})>0 OR EXISTS(SELECT 1 FROM credit_transactions ct WHERE ct.owner=u.id AND instr(lower(ct.order_id),{:q})>0))`

	var total int
	if err := c.App.DB().NewQuery(`SELECT COUNT(*) FROM users u JOIN drop_credit_accounts c ON c.owner=u.id WHERE ` + whereClause).
		Bind(dbx.Params{"q": query, "ownerEmail": ownerEmail}).Row(&total); err != nil {
		return nil, err
	}

	err = c.App.DB().NewQuery(`SELECT u.id, u.email, c.balance,
	 CASE WHEN c.blocked=1 OR c.balance<=-(SELECT overdraft_limit*1000000 FROM drop_credit_settings WHERE id=1) THEN 1 ELSE 0 END AS blocked,
	 CASE WHEN c.balance<0 THEN 1 ELSE 0 END AS overdraft,
	 (SELECT COUNT(*) FROM credit_transactions ct WHERE ct.owner=u.id AND ct.disputed=1) AS disputed,
	 COALESCE((SELECT sum(l.delta) FROM drop_credit_ledger l WHERE l.owner=u.id AND l.kind='purchase'),0) AS purchases,
	 COALESCE((SELECT -sum(l.delta) FROM drop_credit_ledger l WHERE l.owner=u.id AND l.kind='s3' AND l.delta<0 AND l.created>={:since}),0) AS s3_30d,
	 COALESCE((SELECT -sum(l.delta) FROM drop_credit_ledger l WHERE l.owner=u.id AND l.delta<0 AND l.kind IN ('compute','s3','backup_storage','custom_domain') AND l.created>={:today}),0) AS usage_today,
	 COALESCE((SELECT -sum(l.delta) FROM drop_credit_ledger l WHERE l.owner=u.id AND l.delta<0 AND l.kind IN ('compute','s3','backup_storage','custom_domain') AND l.created>={:since}),0) AS usage_30d,
	 COALESCE((SELECT -sum(l.delta) FROM drop_credit_ledger l WHERE l.owner=u.id AND l.delta<0 AND l.kind IN ('compute','s3','backup_storage','custom_domain')),0) AS usage_total,
	 (SELECT COUNT(*) FROM apps a WHERE a.owner=u.id AND a.deleting=0) AS apps_count,
	 c.unfunded_app_limit, c.funded_app_limit
	 FROM users u JOIN drop_credit_accounts c ON c.owner=u.id
	 WHERE ` + whereClause + `
	 ORDER BY `+orderBy+` LIMIT {:l} OFFSET {:o}`).
		Bind(dbx.Params{"l": limit + 1, "o": offset, "q": query, "today": startOfDay, "since": since30d, "ownerEmail": ownerEmail}).All(&rows)
	if err != nil {
		return nil, err
	}
	s, err := creditSettings(c.App)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"accounts": rows[:min(limit, len(rows))],
		"total":    total,
		"has_more": len(rows) > limit,
		"summary":  fleet,
		"settings": s,
	}
	if metered {
		out["billing_mode"] = dropapi.BillingModeMetered
	}
	return out, nil
}

func settleWalletChange(tx core.App, owner string, before creditAccount) error {
	after, err := balanceOf(tx, owner)
	if err != nil {
		return err
	}
	if before.Blocked && !after.Blocked {
		if err := resumeCreditHolds(tx, owner); err != nil {
			return err
		}
		return syncDesiredSeqs(tx)
	}
	if !before.Blocked && after.Blocked {
		return enforceCredits(tx, owner, after)
	}
	return nil
}
