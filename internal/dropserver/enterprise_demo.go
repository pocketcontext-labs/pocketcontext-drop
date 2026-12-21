package dropserver

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Edition and Enterprise environment variables. Standard (self-serve) is the
// default so production Drop instances never enable Enterprise metering, JIT
// corporate sign-in, or demo role switching unless explicitly configured.
const (
	EnvEdition              = "DROP_EDITION"
	EnvBillingMode          = "DROP_BILLING_MODE"
	EnvEnterpriseJITDomains = "DROP_ENTERPRISE_JIT_DOMAINS"
	EnvEnterpriseAppLimit   = "DROP_ENTERPRISE_APP_LIMIT"
	EnvEnterpriseOrgName    = "DROP_ENTERPRISE_ORG_NAME"

	DefaultEnterpriseDemoStartingCredits int64 = 5000
	DefaultEnterpriseDemoAppLimit              = 20
)

// ParseBillingMode parses DROP_BILLING_MODE ("prepaid" or "metered"). When
// unset, enterprise and enterprise_demo editions default to "metered", while
// standard defaults to "prepaid".
func ParseBillingMode(getenv func(string) string, edition dropapi.Edition) (dropapi.BillingMode, error) {
	raw := strings.ToLower(strings.TrimSpace(getenv(EnvBillingMode)))
	switch raw {
	case "":
		if edition == dropapi.EditionEnterprise || edition == dropapi.EditionEnterpriseDemo {
			return dropapi.BillingModeMetered, nil
		}
		return dropapi.BillingModePrepaid, nil
	case string(dropapi.BillingModePrepaid):
		return dropapi.BillingModePrepaid, nil
	case string(dropapi.BillingModeMetered):
		return dropapi.BillingModeMetered, nil
	default:
		return "", fmt.Errorf("%s must be prepaid or metered", EnvBillingMode)
	}
}

func isEnterpriseEdition(app core.App) bool {
	ed := servicesOf(app).Edition
	return ed == dropapi.EditionEnterprise || ed == dropapi.EditionEnterpriseDemo
}

func isMeteredBilling(app core.App) bool {
	return servicesOf(app).BillingMode == dropapi.BillingModeMetered
}

func meteredSQLFlag(app core.App) int {
	if isMeteredBilling(app) {
		return 1
	}
	return 0
}

// EnterpriseDemoConfig holds Enterprise and Enterprise Demo settings.
// Enabled is true only for the enterprise_demo edition.
type EnterpriseDemoConfig struct {
	Enabled         bool
	JITDomains      []string
	StartingCredits int64
	AppLimit        int
	OrgName         string
}

func init() {
	register("demo.set_role", demoSetRole)
}

// ValidJITDomain reports whether domain is a valid lower-case DNS domain with
// at least two labels suitable for corporate email allowlisting.
func ValidJITDomain(domain string) bool {
	return len(domain) >= 3 && len(domain) <= 253 && appDomainPattern.MatchString(domain)
}

// ParseEditionConfig parses and validates DROP_EDITION, DROP_BILLING_MODE, and
// Enterprise settings. It fails closed on malformed or inconsistent settings.
func ParseEditionConfig(getenv func(string) string) (dropapi.Edition, dropapi.BillingMode, EnterpriseDemoConfig, error) {
	rawEdition := strings.ToLower(strings.TrimSpace(getenv(EnvEdition)))
	var edition dropapi.Edition
	switch rawEdition {
	case "", string(dropapi.EditionStandard):
		edition = dropapi.EditionStandard
	case string(dropapi.EditionEnterprise):
		edition = dropapi.EditionEnterprise
	case string(dropapi.EditionEnterpriseDemo):
		edition = dropapi.EditionEnterpriseDemo
	default:
		return "", "", EnterpriseDemoConfig{}, fmt.Errorf("%s must be standard, enterprise, or enterprise_demo", EnvEdition)
	}

	billingMode, err := ParseBillingMode(getenv, edition)
	if err != nil {
		return "", "", EnterpriseDemoConfig{}, err
	}

	rawDomains := strings.TrimSpace(getenv(EnvEnterpriseJITDomains))
	rawAppLimit := strings.TrimSpace(getenv(EnvEnterpriseAppLimit))
	rawOrg := strings.TrimSpace(getenv(EnvEnterpriseOrgName))

	if edition == dropapi.EditionStandard {
		if rawDomains != "" || rawAppLimit != "" || rawOrg != "" {
			return "", "", EnterpriseDemoConfig{}, fmt.Errorf("%s, %s, and %s require %s=enterprise or enterprise_demo",
				EnvEnterpriseJITDomains, EnvEnterpriseAppLimit, EnvEnterpriseOrgName, EnvEdition)
		}
		return edition, billingMode, EnterpriseDemoConfig{}, nil
	}

	var domains []string
	if rawDomains != "" {
		seen := map[string]bool{}
		for _, part := range strings.Split(rawDomains, ",") {
			d := lowerASCII(strings.TrimSpace(part))
			if d == "" {
				continue
			}
			if !ValidJITDomain(d) {
				return "", "", EnterpriseDemoConfig{}, fmt.Errorf("%s contains invalid domain %q", EnvEnterpriseJITDomains, part)
			}
			if !seen[d] {
				seen[d] = true
				domains = append(domains, d)
			}
		}
		if len(domains) == 0 {
			return "", "", EnterpriseDemoConfig{}, fmt.Errorf("%s must contain at least one valid domain", EnvEnterpriseJITDomains)
		}
	}
	if edition == dropapi.EditionEnterpriseDemo && len(domains) == 0 {
		return "", "", EnterpriseDemoConfig{}, fmt.Errorf("%s=enterprise_demo requires %s (comma-separated corporate domains)", EnvEdition, EnvEnterpriseJITDomains)
	}

	appLimit := 0
	if edition == dropapi.EditionEnterpriseDemo {
		appLimit = DefaultEnterpriseDemoAppLimit
	}
	if rawAppLimit != "" {
		n, err := strconv.Atoi(rawAppLimit)
		if err != nil || n < 1 || n > 10_000 {
			return "", "", EnterpriseDemoConfig{}, fmt.Errorf("%s must be an integer from 1 to 10000", EnvEnterpriseAppLimit)
		}
		appLimit = n
	}

	if len(rawOrg) > 64 {
		return "", "", EnterpriseDemoConfig{}, fmt.Errorf("%s must be at most 64 characters", EnvEnterpriseOrgName)
	}
	for _, r := range rawOrg {
		if r < ' ' || r == 0x7f {
			return "", "", EnterpriseDemoConfig{}, fmt.Errorf("%s must not contain control characters", EnvEnterpriseOrgName)
		}
	}

	return edition, billingMode, EnterpriseDemoConfig{
		Enabled:         edition == dropapi.EditionEnterpriseDemo,
		JITDomains:      domains,
		StartingCredits: DefaultEnterpriseDemoStartingCredits,
		AppLimit:        appLimit,
		OrgName:         rawOrg,
	}, nil
}

// Normalized returns a copy with defaults and canonical lower-case domains.
func (c EnterpriseDemoConfig) Normalized() EnterpriseDemoConfig {
	out := c
	if out.Enabled {
		if out.StartingCredits <= 0 {
			out.StartingCredits = DefaultEnterpriseDemoStartingCredits
		}
		if out.AppLimit <= 0 {
			out.AppLimit = DefaultEnterpriseDemoAppLimit
		}
	}
	out.OrgName = strings.TrimSpace(out.OrgName)
	seen := map[string]bool{}
	domains := make([]string, 0, len(c.JITDomains))
	for _, raw := range c.JITDomains {
		d := lowerASCII(strings.TrimSpace(raw))
		if ValidJITDomain(d) && !seen[d] {
			seen[d] = true
			domains = append(domains, d)
		}
	}
	out.JITDomains = domains
	return out
}

// MatchEmail reports whether email belongs to one of the configured corporate
// JIT domains.
func (c EnterpriseDemoConfig) MatchEmail(email string) bool {
	if len(c.JITDomains) == 0 {
		return false
	}
	addr := lowerASCII(strings.TrimSpace(email))
	at := strings.LastIndexByte(addr, '@')
	if at <= 0 || at == len(addr)-1 {
		return false
	}
	domain := addr[at+1:]
	return slices.Contains(c.JITDomains, domain)
}

func isEnterpriseDemoEnabled(app core.App) bool {
	return servicesOf(app).Edition == dropapi.EditionEnterpriseDemo
}

func hasEnterpriseJITDomains(app core.App) bool {
	return isEnterpriseEdition(app) && len(servicesOf(app).EnterpriseDemo.JITDomains) > 0
}

func isEnterpriseJITEmail(app core.App, email string) bool {
	return hasEnterpriseJITDomains(app) && servicesOf(app).EnterpriseDemo.MatchEmail(email)
}

func isDemoJITEmail(app core.App, email string) bool {
	return isEnterpriseDemoEnabled(app) && servicesOf(app).EnterpriseDemo.MatchEmail(email)
}

func isDemoRoleSwitchEligible(app core.App, account *core.Record) bool {
	if account == nil || !isEnterpriseDemoEnabled(app) || isOwner(app, account) {
		return false
	}
	return isDemoJITEmail(app, account.Email())
}

func isDemoAdmin(app core.App, account *core.Record) bool {
	return isEnterpriseDemoEnabled(app) && account != nil && hostedAdmin(app, account) && !isOwner(app, account)
}

func hasWalletRecord(app core.App, ownerID string) bool {
	if ownerID == "" {
		return false
	}
	var exists bool
	if err := app.DB().NewQuery("SELECT EXISTS(SELECT 1 FROM drop_credit_accounts WHERE owner={:o})").
		Bind(dbx.Params{"o": ownerID}).Row(&exists); err != nil {
		return false
	}
	return exists
}

// accountIsWalletlessAdmin reports whether an account should be treated as an
// admin without a customer credit wallet. With Enterprise Demo Mode off, this
// is identical to hostedAdmin. With Enterprise Demo Mode on, non-owner demo
// accounts that already own a drop_credit_accounts row keep their wallet and
// existing apps accessible for placement, billing inspection, and adjustments
// even while temporarily switched to the admin view.
func accountIsWalletlessAdmin(app core.App, account *core.Record) bool {
	if account == nil {
		return true
	}
	if !isEnterpriseDemoEnabled(app) {
		return hostedAdmin(app, account)
	}
	if isOwner(app, account) {
		return true
	}
	if !hostedAdmin(app, account) {
		return false
	}
	return !hasWalletRecord(app, account.Id)
}

// seedDemoWallet ensures an Enterprise or Enterprise Demo account has a
// drop_credit_accounts row with its configured app limit (idempotent).
func seedDemoWallet(app core.App, userID string, cfg EnterpriseDemoConfig) error {
	cfg = cfg.Normalized()
	if (!cfg.Enabled && cfg.AppLimit <= 0) || userID == "" {
		return nil
	}
	lim := cfg.AppLimit
	if lim <= 0 {
		lim = DefaultEnterpriseDemoAppLimit
	}
	if _, err := app.DB().NewQuery(`INSERT OR IGNORE INTO drop_credit_accounts(owner, unfunded_app_limit, funded_app_limit)
		VALUES({:o}, {:lim}, {:lim})`).
		Bind(dbx.Params{"o": userID, "lim": lim}).Execute(); err != nil {
		return err
	}
	if _, err := app.DB().NewQuery(`UPDATE drop_credit_accounts
		SET unfunded_app_limit = MAX(unfunded_app_limit, {:lim}),
			funded_app_limit = MAX(funded_app_limit, {:lim}),
			paid = CASE WHEN {:metered}=1 THEN 1 ELSE paid END
		WHERE owner = {:o}`).
		Bind(dbx.Params{"o": userID, "lim": lim, "metered": meteredSQLFlag(app)}).Execute(); err != nil {
		return err
	}
	// Metered Enterprise mode measures pure consumption without a prepaid wallet
	// balance, so do not inject a synthetic starting-balance adjustment row.
	if isMeteredBilling(app) {
		return nil
	}
	targetMicros := cfg.StartingCredits * microcredits
	var balance int64
	if err := app.DB().NewQuery("SELECT balance FROM drop_credit_accounts WHERE owner={:o}").
		Bind(dbx.Params{"o": userID}).Row(&balance); err != nil {
		return err
	}
	if balance < targetMicros {
		delta := targetMicros - balance
		source := "demo_initial:" + userID
		if _, err := app.DB().NewQuery(`INSERT OR IGNORE INTO drop_credit_ledger(owner, app, kind, source, delta, created)
			VALUES({:o}, '', 'adjustment', {:s}, {:d}, {:t})`).
			Bind(dbx.Params{"o": userID, "s": source, "d": delta, "t": agentStateOf(app).clock().Unix()}).Execute(); err != nil {
			return err
		}
	}
	return nil
}

func demoSetRole(c *Ctx, in *dropapi.DemoSetRoleInput) (any, error) {
	cfg := servicesOf(c.App).EnterpriseDemo
	if !cfg.Enabled {
		return nil, Forbidden("Enterprise Demo mode is not enabled on this server.")
	}
	if c.Owner || !isDemoJITEmail(c.App, c.Auth.Email()) {
		return nil, Forbidden("Role switching is only available to Enterprise Demo accounts.")
	}
	if !validRole(in.Role) {
		return nil, Invalid("role", "Choose user, developer or admin.")
	}
	from := dropapi.Role(c.Auth.GetString("role"))
	if in.Role != from {
		if in.Role != dropapi.RoleAdmin && !hasWalletRecord(c.App, c.Auth.Id) {
			if err := seedDemoWallet(c.App, c.Auth.Id, cfg); err != nil {
				return nil, err
			}
		}
		c.Auth.Set("role", string(in.Role))
		// Intentionally do NOT call RefreshTokenKey() or invalidatePrivateAccountAccess():
		// Enterprise Demo role switching keeps browser/MCP sessions and existing
		// apps + drop_credit_accounts intact.
		if err := c.App.Save(c.Auth); err != nil {
			return nil, err
		}
		// Revoke unused one-time upload links belonging to the outgoing role.
		if from == dropapi.RoleDeveloper {
			for _, statement := range []string{
				"DELETE FROM upload_links WHERE created_by={:id} AND used_at=''",
				"DELETE FROM drop_private_build_links WHERE owner={:id}",
			} {
				if err := waitExec(c.App, statement, dbx.Params{"id": c.Auth.Id}); err != nil {
					return nil, err
				}
			}
		}
		if from == dropapi.RoleAdmin {
			if err := waitExec(c.App, "DELETE FROM drop_official_uploads WHERE owner={:id}", dbx.Params{"id": c.Auth.Id}); err != nil {
				return nil, err
			}
		}
	}
	c.Admin = c.Owner || in.Role == dropapi.RoleAdmin
	updatedMe, err := me(c)
	if err != nil {
		return nil, err
	}
	c.Event(Event{
		SubjectUser: c.Auth.Id,
		Detail: map[string]any{
			"email": c.Auth.Email(),
			"from":  from,
			"to":    in.Role,
		},
	})
	return dropapi.DemoSetRoleResult{
		Role:         in.Role,
		PreviousRole: from,
		Me:           updatedMe,
	}, nil
}
