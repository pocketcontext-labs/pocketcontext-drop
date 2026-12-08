package dropserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dnsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const (
	featureCustomDomain                = "custom_domain_v1"
	customDomainPausedRetentionDays    = 30
	customDomainPausedRetentionSeconds = customDomainPausedRetentionDays * 86400
	customDomainPendingTTLSeconds      = 7 * 86400
	customDomainMaintenanceEvery       = 60 * time.Second
	devFakeCustomHostnamesKey          = "dropDevFakeCustomHostnames"
)

var customHostnamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

func init() {
	register("custom_domain.get", customDomainGet)
	register("custom_domain.set", customDomainSet)
	register("custom_domain.check", customDomainCheck)
	register("custom_domain.delete", customDomainDelete)
}

type customDomainRow struct {
	ID                    string `db:"id"`
	App                   string `db:"app"`
	Owner                 string `db:"owner"`
	Hostname              string `db:"hostname"`
	State                 string `db:"state"`
	DCVMethod             string `db:"dcv_method"`
	DCVTarget             string `db:"dcv_target"`
	CNAMETarget           string `db:"cname_target"`
	CloudflareID          string `db:"cloudflare_id"`
	CFStatus              string `db:"cf_status"`
	SSLStatus             string `db:"ssl_status"`
	EdgeErrors            string `db:"edge_errors"`
	Created               int64  `db:"created"`
	ActivatedAt           int64  `db:"activated_at"`
	BilledThrough         int64  `db:"billed_through"`
	GraceUntil            int64  `db:"grace_until"`
	PriceEuroCents        int64  `db:"price_euro_cents"`
	ProviderCostEuroCents int64  `db:"provider_cost_euro_cents"`
	Updated               int64  `db:"updated"`
}

func customDomainProvider(app core.App) (dnsx.CustomHostnameProvider, string) {
	s := servicesOf(app)
	if s.CustomHostnames != nil {
		if _, ok := s.CustomHostnames.(*dnsx.FakeCustomHostnames); ok {
			return s.CustomHostnames, "dev_fake"
		}
		return s.CustomHostnames, "cloudflare"
	}
	if z := currentDNS(app); z != nil {
		if p, ok := z.(dnsx.CustomHostnameProvider); ok {
			if _, isFake := p.(*dnsx.FakeCustomHostnames); isFake {
				return p, "dev_fake"
			}
			return p, "cloudflare"
		}
	}
	if s.CustomDomainDevFake {
		p := app.Store().GetOrSet(devFakeCustomHostnamesKey, func() any {
			return dnsx.NewFakeCustomHostnames(true)
		}).(*dnsx.FakeCustomHostnames)
		return p, "dev_fake"
	}
	return nil, "unavailable"
}

func customDomainCNAMETarget(app core.App) string {
	s := servicesOf(app)
	if t := strings.TrimSpace(strings.ToLower(s.CustomDomainCNAMETarget)); t != "" {
		return strings.TrimSuffix(t, ".")
	}
	return strings.TrimSpace(strings.ToLower(s.AppDomain))
}

func manifestDeclaresCustomDomain(m dropapi.AppManifest) bool {
	return slices.Contains(m.Requires, featureCustomDomain) || slices.Contains(m.Optional, featureCustomDomain)
}

func appSupportsCustomDomain(app core.App, workspace *core.Record) (bool, string) {
	// Generic developer builds handle their own HTTP Host routing.
	if workspace.GetString("crew_enrollment") == "" && workspace.GetString("official_product") == "" {
		return true, ""
	}
	m, _, err := appRuntimeManifest(app, workspace)
	if err != nil || m.Schema == "" {
		return false, "Deploy a release declaring custom_domain_v1 to attach a custom domain."
	}
	if !manifestDeclaresCustomDomain(m) {
		return false, "This app release does not declare custom_domain_v1 support yet. Upgrade to a compatible release first."
	}
	return true, ""
}

func activeCustomDomainForApp(app core.App, appID string) string {
	var host string
	err := app.DB().NewQuery(`SELECT hostname FROM drop_custom_domains WHERE app={:a} AND state='active'`).
		Bind(dbx.Params{"a": appID}).Row(&host)
	if err != nil {
		return ""
	}
	return host
}

func customDomainSummaryForApp(app core.App, appID string) *dropapi.CustomDomainSummary {
	var row struct {
		Hostname   string `db:"hostname"`
		State      string `db:"state"`
		GraceUntil int64  `db:"grace_until"`
	}
	err := app.DB().NewQuery(`SELECT hostname, state, grace_until FROM drop_custom_domains WHERE app={:a} AND state!='deleting'`).
		Bind(dbx.Params{"a": appID}).One(&row)
	if err != nil || row.Hostname == "" {
		return nil
	}
	return &dropapi.CustomDomainSummary{
		Hostname:   row.Hostname,
		State:      row.State,
		GraceUntil: row.GraceUntil,
	}
}

func findCustomDomainRow(app core.App, appID string) (*customDomainRow, error) {
	var row customDomainRow
	err := app.DB().NewQuery(`SELECT * FROM drop_custom_domains WHERE app={:a} AND state!='deleting'`).
		Bind(dbx.Params{"a": appID}).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func validateCustomHostname(app core.App, raw string) (string, error) {
	cleaned := strings.TrimSpace(raw)
	if strings.Contains(cleaned, "://") {
		if u, err := url.Parse(cleaned); err == nil && u.Hostname() != "" {
			cleaned = u.Hostname()
		}
	} else if slash := strings.IndexAny(cleaned, "/?#"); slash >= 0 {
		cleaned = cleaned[:slash]
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(cleaned), "."))
	if host == "" || len(host) > 253 || !customHostnamePattern.MatchString(host) || net.ParseIP(host) != nil {
		return "", Invalid("hostname", "Enter a valid lowercase domain name such as links.example.com.")
	}
	s := servicesOf(app)
	appDomain := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s.AppDomain), "."))
	if appDomain != "" && (host == appDomain || strings.HasSuffix(host, "."+appDomain)) {
		return "", Invalid("hostname", fmt.Sprintf("Platform domains under %s cannot be added as custom domains.", appDomain))
	}
	controlDomain := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(accountsOf(app).domain), "."))
	if controlDomain != "" && (host == controlDomain || strings.HasSuffix(host, "."+controlDomain)) {
		return "", Invalid("hostname", "The control plane domain cannot be added as a custom domain.")
	}
	for _, blocked := range []string{"localhost", ".localhost", ".local", ".internal", ".invalid"} {
		if host == blocked || strings.HasSuffix(host, blocked) {
			return "", Invalid("hostname", "Enter a public DNS domain name.")
		}
	}
	return host, nil
}

func collapseCloudflareState(ch dnsx.CustomHostname) (state string, errs []string) {
	errs = append(errs, ch.VerificationErrors...)
	errs = append(errs, ch.SSLValidationErrors...)
	if ch.Status == "active" && ch.SSLStatus == "active" {
		return "active", errs
	}
	switch ch.Status {
	case "blocked", "moved", "deleted":
		return "failed", errs
	}
	switch ch.SSLStatus {
	case "initializing_timed_out", "validation_timed_out", "issuance_timed_out", "deployment_timed_out", "deletion_timed_out", "expired":
		return "failed", errs
	}
	return "pending", errs
}

func customDomainMonthlyMicrocredits(priceEuroCents int64, s dropapi.CreditSettings) int64 {
	if priceEuroCents <= 0 || s.EuroMicrosPerCredit <= 0 {
		return 0
	}
	num := new(big.Int).Mul(big.NewInt(priceEuroCents), big.NewInt(10_000*microcredits))
	return new(big.Int).Quo(num, big.NewInt(s.EuroMicrosPerCredit)).Int64()
}

// customDomainPeriodCost computes the exact pro-rata microcredit cost for one
// custom domain across UTC calendar month boundaries.
func customDomainPeriodCost(priceEuroCents, from, until int64, s dropapi.CreditSettings) *big.Rat {
	cost := new(big.Rat)
	if priceEuroCents <= 0 || s.EuroMicrosPerCredit <= 0 || from >= until {
		return cost
	}
	// Monthly microcredits = (priceEuroCents * 10_000 * 1_000_000) / EuroMicrosPerCredit
	monthly := new(big.Rat).SetFrac(
		new(big.Int).Mul(big.NewInt(priceEuroCents), big.NewInt(10_000*microcredits)),
		big.NewInt(s.EuroMicrosPerCredit),
	)
	for from < until {
		t := time.Unix(from, 0).UTC()
		boundary := time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		end := min(until, boundary.Unix())
		daysInMonth := int64(boundary.AddDate(0, 0, -1).Day())
		seg := new(big.Rat).Mul(monthly, big.NewRat(end-from, daysInMonth*86400))
		cost.Add(cost, seg)
		from = end
	}
	return cost
}

type cachedNSProvider struct {
	info      *dropapi.DNSProviderInfo
	expiresAt time.Time
}

var dnsProviderCache sync.Map // key: apex domain -> cachedNSProvider
var verifiedCustomOrigin sync.Map // key: cloudflare_id -> custom_origin_server

func customOriginServerForApp(app core.App, workspace *core.Record) string {
	if workspace == nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(appHostname(workspace, servicesOf(app).AppDomain))), ".")
}

func createCustomHostnameWithOrigin(ctx context.Context, app core.App, provider dnsx.CustomHostnameProvider, hostname, dcvMethod, origin string) (dnsx.CustomHostname, error) {
	created, err := provider.CreateCustomHostname(ctx, hostname, dcvMethod, origin)
	if err == nil {
		if origin != "" && strings.EqualFold(created.CustomOriginServer, origin) {
			verifiedCustomOrigin.Store(created.ID, origin)
		}
		return created, nil
	}
	if origin != "" {
		app.Logger().Warn("Cloudflare custom hostname create with custom_origin_server failed; retrying with fallback origin",
			"hostname", hostname, "origin", origin, "error", err)
		return provider.CreateCustomHostname(ctx, hostname, dcvMethod, "")
	}
	return dnsx.CustomHostname{}, err
}

func ensureCustomOriginSynced(ctx context.Context, app core.App, provider dnsx.CustomHostnameProvider, workspace *core.Record, row *customDomainRow) {
	if provider == nil || workspace == nil || row == nil || row.CloudflareID == "" {
		return
	}
	wantOrigin := customOriginServerForApp(app, workspace)
	if wantOrigin == "" {
		return
	}
	if cached, ok := verifiedCustomOrigin.Load(row.CloudflareID); ok && cached == wantOrigin {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ch, err := provider.GetCustomHostname(callCtx, row.CloudflareID)
	if err != nil {
		return
	}
	if strings.EqualFold(strings.TrimSpace(ch.CustomOriginServer), wantOrigin) {
		verifiedCustomOrigin.Store(row.CloudflareID, wantOrigin)
		return
	}
	updated, uerr := provider.UpdateCustomHostnameOrigin(callCtx, row.CloudflareID, wantOrigin)
	if uerr != nil {
		app.Logger().Warn("Could not set custom_origin_server on Cloudflare custom hostname",
			"hostname", row.Hostname, "origin", wantOrigin, "error", uerr)
		// Avoid retrying every 60s when the Cloudflare plan rejects custom_origin_server.
		verifiedCustomOrigin.Store(row.CloudflareID, wantOrigin)
		return
	}
	app.Logger().Info("Updated Cloudflare custom hostname origin server",
		"hostname", row.Hostname, "origin", updated.CustomOriginServer)
	verifiedCustomOrigin.Store(row.CloudflareID, wantOrigin)
}

func detectDNSProvider(ctx context.Context, app core.App, apex string) *dropapi.DNSProviderInfo {
	apex = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(apex), "."))
	if apex == "" {
		return nil
	}
	s := servicesOf(app)
	useCache := s.LookupNS == nil
	if useCache {
		if v, ok := dnsProviderCache.Load(apex); ok {
			entry := v.(cachedNSProvider)
			if time.Now().Before(entry.expiresAt) {
				return entry.info
			}
		}
	}
	var nsHosts []string
	if s.LookupNS != nil {
		dctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		defer cancel()
		nsHosts, _ = s.LookupNS(dctx, apex)
	} else {
		dctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		defer cancel()
		if recs, err := net.DefaultResolver.LookupNS(dctx, apex); err == nil {
			for _, r := range recs {
				if r != nil && r.Host != "" {
					nsHosts = append(nsHosts, r.Host)
				}
			}
		}
	}
	detected := dnsx.IdentifyDNSProvider(nsHosts, apex)
	var info *dropapi.DNSProviderInfo
	if detected != nil {
		info = &dropapi.DNSProviderInfo{
			ID:                detected.ID,
			Name:              detected.Name,
			SupportsApexCNAME: detected.SupportsApexCNAME,
			ProxyNote:         detected.ProxyNote,
			ApexNote:          detected.ApexNote,
			Nameservers:       detected.Nameservers,
		}
	}
	if useCache {
		dnsProviderCache.Store(apex, cachedNSProvider{info: info, expiresAt: time.Now().Add(10 * time.Minute)})
	}
	return info
}

func buildCustomDomainDetail(ctx context.Context, app core.App, row *customDomainRow, dnsChecks map[string]struct {
	ok       bool
	observed string
}) *dropapi.CustomDomainDetail {
	if row == nil {
		return nil
	}
	var edgeErrs []string
	_ = json.Unmarshal([]byte(row.EdgeErrors), &edgeErrs)
	apex := dnsx.ApexDomain(row.Hostname)
	isApex := apex != "" && strings.EqualFold(apex, row.Hostname)
	providerInfo := detectDNSProvider(ctx, app, apex)

	records := []dropapi.CustomDomainDNSRecord{}
	if row.CNAMETarget != "" {
		rec := dropapi.CustomDomainDNSRecord{
			Type:         "CNAME",
			Name:         row.Hostname,
			RelativeName: dnsx.RelativeRecordName(row.Hostname, apex),
			Target:       row.CNAMETarget,
			Purpose:      "Route traffic to your app",
		}
		if res, ok := dnsChecks[row.Hostname]; ok {
			v := res.ok
			rec.Verified = &v
			rec.Observed = res.observed
		}
		records = append(records, rec)
	}
	if row.DCVMethod == "txt" && row.DCVTarget != "" {
		acmeName := "_acme-challenge." + row.Hostname
		rec := dropapi.CustomDomainDNSRecord{
			Type:         "CNAME",
			Name:         acmeName,
			RelativeName: dnsx.RelativeRecordName(acmeName, apex),
			Target:       row.DCVTarget,
			Purpose:      "Automatic TLS certificate validation & renewal",
		}
		if res, ok := dnsChecks[acmeName]; ok {
			v := res.ok
			rec.Verified = &v
			rec.Observed = res.observed
		}
		records = append(records, rec)
	}
	var lines []string
	for _, r := range records {
		hostHint := r.RelativeName
		if hostHint != "" && hostHint != r.Name {
			lines = append(lines, fmt.Sprintf("%s  Host/Name: %s (full: %s)  ->  Target: %s", r.Type, hostHint, r.Name, r.Target))
		} else {
			lines = append(lines, fmt.Sprintf("%s  Host/Name: %s  ->  Target: %s", r.Type, r.Name, r.Target))
		}
	}
	prompt := ""
	if len(lines) > 0 {
		providerLine := "Ask me who my DNS provider is, then guide me step-by-step"
		if providerInfo != nil && providerInfo.Name != "" {
			providerLine = fmt.Sprintf("My DNS provider appears to be %s. Confirm this with me and guide me step-by-step", providerInfo.Name)
		}
		prompt = "I want to connect my custom domain " + row.Hostname + " to my app on PocketContext Drop. Required DNS records:\n\n" +
			strings.Join(lines, "\n") +
			"\n\n" + providerLine + " to add these records safely without breaking existing email or DNS records. Remind me to leave Cloudflare proxy OFF (DNS only / gray cloud) if I use Cloudflare DNS. If this is a root (apex) domain and my provider does not support root CNAME/ALIAS flattening, explain how to use a subdomain (like go." + apex + ") or move authoritative DNS to Cloudflare Free while keeping my current registrar."
	}
	return &dropapi.CustomDomainDetail{
		ID:                    row.ID,
		App:                   row.App,
		Hostname:              row.Hostname,
		ApexDomain:            apex,
		IsApex:                isApex,
		State:                 row.State,
		DCVMethod:             row.DCVMethod,
		CNAMETarget:           row.CNAMETarget,
		DCVTarget:             row.DCVTarget,
		CFStatus:              row.CFStatus,
		SSLStatus:             row.SSLStatus,
		EdgeErrors:            edgeErrs,
		RequiredRecords:       records,
		DNSProvider:           providerInfo,
		DNSSetupPrompt:        prompt,
		Created:               row.Created,
		ActivatedAt:           row.ActivatedAt,
		BilledThrough:         row.BilledThrough,
		GraceUntil:            row.GraceUntil,
		PriceEuroCents:        row.PriceEuroCents,
		ProviderCostEuroCents: row.ProviderCostEuroCents,
	}
}

func buildCustomDomainView(ctx context.Context, app core.App, workspace *core.Record, row *customDomainRow, dnsChecks map[string]struct {
	ok       bool
	observed string
}) (dropapi.CustomDomainView, error) {
	s, err := creditSettings(app)
	if err != nil {
		return dropapi.CustomDomainView{}, err
	}
	supported, reason := appSupportsCustomDomain(app, workspace)
	provider, mode := customDomainProvider(app)
	return dropapi.CustomDomainView{
		Domain:                buildCustomDomainDetail(ctx, app, row, dnsChecks),
		Supported:             supported,
		UnsupportedReason:     reason,
		ProviderAvailable:     provider != nil,
		ProviderMode:          mode,
		CNAMETarget:           customDomainCNAMETarget(app),
		MonthlyPriceEuroCents: s.CustomDomainMonthlyEuroCents,
		ProviderCostEuroCents: s.CustomDomainProviderCostEuroCents,
		MonthlyMicrocredits:   customDomainMonthlyMicrocredits(s.CustomDomainMonthlyEuroCents, s),
		GraceDays:             customDomainPausedRetentionDays,
	}, nil
}

func customDomainNextDayQuote(tx core.App, owner string, priceEuroCents, periodStart int64, settings dropapi.CreditSettings) (int64, string, error) {
	cost := customDomainPeriodCost(priceEuroCents, periodStart, periodStart+86400, settings)
	var saved string
	err := tx.DB().NewQuery(`SELECT fraction FROM drop_custom_domain_carry WHERE owner={:o}`).
		Bind(dbx.Params{"o": owner}).Row(&saved)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, "", err
	}
	if saved != "" {
		rem, ok := new(big.Rat).SetString(saved)
		if !ok {
			return 0, "", errors.New("invalid custom domain credit fraction")
		}
		cost.Add(cost, rem)
	}
	whole := new(big.Int).Quo(cost.Num(), cost.Denom())
	cost.Sub(cost, new(big.Rat).SetInt(whole))
	return whole.Int64(), cost.RatString(), nil
}

func hasCustomDomainDayCredits(state creditAccount, needed int64) bool {
	if state.Blocked {
		return false
	}
	if needed <= 0 {
		return state.Balance > 0
	}
	return state.Balance >= needed
}

func requireCustomDomainDayFunds(app core.App, owner string, priceEuroCents, now int64) error {
	if err := reconcileAndExpireCreditsTx(app, owner, now); err != nil {
		return err
	}
	state, err := balanceOf(app, owner)
	if err != nil {
		return err
	}
	settings, err := creditSettings(app)
	if err != nil {
		return err
	}
	if priceEuroCents < 0 {
		priceEuroCents = settings.CustomDomainMonthlyEuroCents
	}
	needed, _, err := customDomainNextDayQuote(app, owner, priceEuroCents, now, settings)
	if err != nil {
		return err
	}
	if !hasCustomDomainDayCredits(state, needed) {
		return Conflict("custom_domain_credits_required", "At least 1 day of positive credits (~3.3 credits) is required to connect a custom domain (100 credits/month, prepaid daily; overdraft cannot be used).")
	}
	return nil
}

// chargeCustomDomainPrepaidDayTx debits one 24-hour prepaid period [periodStart, periodStart+86400)
// from real positive credits (never overdraft). Returns ok=false if the owner cannot afford a full day.
func chargeCustomDomainPrepaidDayTx(tx core.App, owner, appID, domainID string, priceEuroCents, periodStart int64) (paidUntil int64, ok bool, err error) {
	if err := reconcileAndExpireCreditsTx(tx, owner, periodStart); err != nil {
		return 0, false, err
	}
	state, err := balanceOf(tx, owner)
	if err != nil {
		return 0, false, err
	}
	settings, err := creditSettings(tx)
	if err != nil {
		return 0, false, err
	}
	if priceEuroCents < 0 {
		priceEuroCents = settings.CustomDomainMonthlyEuroCents
	}
	whole, nextCarry, err := customDomainNextDayQuote(tx, owner, priceEuroCents, periodStart, settings)
	if err != nil {
		return 0, false, err
	}
	if !hasCustomDomainDayCredits(state, whole) {
		return 0, false, nil
	}
	if err := waitExec(tx, `INSERT INTO drop_custom_domain_carry(owner,fraction) VALUES({:o},{:f})
		ON CONFLICT(owner) DO UPDATE SET fraction=excluded.fraction`,
		dbx.Params{"o": owner, "f": nextCarry}); err != nil {
		return 0, false, err
	}
	if whole > 0 {
		key := fmt.Sprintf("custom_domain:prepaid:%s:%d", domainID, periodStart)
		if err := appendCreditAt(tx, owner, appID, "custom_domain", key, -whole, periodStart); err != nil {
			return 0, false, err
		}
		if err := settleWalletChange(tx, owner, state); err != nil {
			return 0, false, err
		}
	}
	return periodStart + 86400, true, nil
}

func customDomainGet(c *Ctx, in *dropapi.CustomDomainGetInput) (any, error) {
	workspace, err := c.findApp(in.App, false)
	if err != nil {
		return nil, err
	}
	row, err := findCustomDomainRow(c.App, workspace.Id)
	if err != nil {
		return nil, err
	}
	var dnsChecks map[string]struct {
		ok       bool
		observed string
	}
	if row != nil && (row.State == "pending" || row.State == "active") {
		dnsChecks = checkDNSRecords(c.Request.Context(), c.App, row)
	}
	return buildCustomDomainView(c.Request.Context(), c.App, workspace, row, dnsChecks)
}

func customDomainSet(c *Ctx, in *dropapi.CustomDomainSetInput) (any, error) {
	workspace, err := c.writableApp(in.App)
	if err != nil {
		return nil, err
	}
	supported, reason := appSupportsCustomDomain(c.App, workspace)
	if !supported {
		return nil, Conflict("custom_domain_unsupported", reason)
	}
	now := agentStateOf(c.App).clock().Unix()
	provider, mode := customDomainProvider(c.App)
	if provider == nil {
		return nil, ServiceUnavailable("custom_domains_unavailable", "Custom domains are not configured on this Drop server yet.")
	}
	hostname, err := validateCustomHostname(c.App, in.Hostname)
	if err != nil {
		return nil, err
	}
	cnameTarget := customDomainCNAMETarget(c.App)
	if cnameTarget == "" {
		return nil, ServiceUnavailable("custom_domains_unavailable", "App domain is not configured on this Drop server.")
	}

	// Check existing domain on this app or another app.
	existing, err := findCustomDomainRow(c.App, workspace.Id)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		if existing.Hostname != hostname {
			return nil, Conflict("custom_domain_exists", fmt.Sprintf("This app already has custom domain %s. Remove it before attaching a different domain.", existing.Hostname))
		}
		if existing.State == "failed" {
			return nil, Conflict("custom_domain_failed", "This custom domain failed validation. Remove it and add it again.")
		}
		if existing.State == "paused" {
			if existing.BilledThrough <= now {
				if err := requireCustomDomainDayFunds(c.App, workspace.GetString("owner"), existing.PriceEuroCents, now); err != nil {
					return nil, err
				}
			}
			if err := resumeCustomDomainTx(c.Request.Context(), c.App, provider, workspace, existing, now); err != nil {
				return nil, err
			}
			c.Event(Event{App: workspace.Id, Detail: map[string]any{"hostname": hostname, "resumed": true}})
			dnsChecks := checkDNSRecords(c.Request.Context(), c.App, existing)
			return buildCustomDomainView(c.Request.Context(), c.App, workspace, existing, dnsChecks)
		}
		if existing.State == "pending" && existing.CloudflareID != "" {
			callCtx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
			defer cancel()
			ch, rerr := provider.RevalidateCustomHostname(callCtx, existing.CloudflareID, existing.DCVMethod)
			if rerr == nil {
				if err := updateCustomDomainFromEdge(c.Request.Context(), c.App, provider, existing, ch, now); err != nil {
					return nil, err
				}
			}
		}
		c.Event(Event{App: workspace.Id, Detail: map[string]any{"hostname": hostname, "reassert": true}})
		return buildCustomDomainView(c.Request.Context(), c.App, workspace, existing, nil)
	}

	var taken int
	if err := c.App.DB().NewQuery(`SELECT COUNT(*) FROM drop_custom_domains WHERE hostname={:h}`).
		Bind(dbx.Params{"h": hostname}).Row(&taken); err != nil {
		return nil, err
	}
	if taken > 0 {
		return nil, Conflict("domain_taken", "That custom domain is already in use by another app.")
	}

	settings, err := creditSettings(c.App)
	if err != nil {
		return nil, err
	}
	if err := requireCustomDomainDayFunds(c.App, workspace.GetString("owner"), settings.CustomDomainMonthlyEuroCents, now); err != nil {
		return nil, err
	}
	dcvMethod := dnsx.DCVMethodFor(hostname)

	callCtx, cancel := context.WithTimeout(c.Request.Context(), 12*time.Second)
	defer cancel()
	originServer := customOriginServerForApp(c.App, workspace)
	created, err := createCustomHostnameWithOrigin(callCtx, c.App, provider, hostname, dcvMethod, originServer)
	if err != nil {
		return nil, &dropapi.Error{
			Status:  http.StatusBadGateway,
			Code:    "custom_domain_edge_error",
			Message: "Could not register the custom domain with Cloudflare for SaaS. Check zone permissions or try again.",
		}
	}
	dcvTarget := ""
	if dcvMethod == "txt" {
		if uuid, uerr := provider.DCVDelegationUUID(callCtx); uerr == nil && uuid != "" {
			dcvTarget = dnsx.DCVDelegationTarget(hostname, uuid)
		}
	}
	state, edgeErrs := collapseCloudflareState(created)
	edgeErrsJSON, _ := json.Marshal(edgeErrs)
	var activatedAt int64
	if state == "active" {
		activatedAt = now
	}
	row := &customDomainRow{
		ID:                    security.RandomString(15),
		App:                   workspace.Id,
		Owner:                 workspace.GetString("owner"),
		Hostname:              hostname,
		State:                 state,
		DCVMethod:             dcvMethod,
		DCVTarget:             dcvTarget,
		CNAMETarget:           cnameTarget,
		CloudflareID:          created.ID,
		CFStatus:              created.Status,
		SSLStatus:             created.SSLStatus,
		EdgeErrors:            string(edgeErrsJSON),
		Created:               now,
		ActivatedAt:           activatedAt,
		BilledThrough:         0,
		GraceUntil:            0,
		PriceEuroCents:        settings.CustomDomainMonthlyEuroCents,
		ProviderCostEuroCents: settings.CustomDomainProviderCostEuroCents,
		Updated:               now,
	}
	var insufficientFunds bool
	txErr := c.App.RunInTransaction(func(tx core.App) error {
		paidUntil, ok, cerr := chargeCustomDomainPrepaidDayTx(tx, row.Owner, row.App, row.ID, row.PriceEuroCents, now)
		if cerr != nil {
			return cerr
		}
		if !ok {
			insufficientFunds = true
			return errors.New("insufficient_credits")
		}
		row.BilledThrough = paidUntil
		if _, err := tx.DB().Insert("drop_custom_domains", dbx.Params{
			"id":                       row.ID,
			"app":                      row.App,
			"owner":                    row.Owner,
			"hostname":                 row.Hostname,
			"state":                    row.State,
			"dcv_method":               row.DCVMethod,
			"dcv_target":               row.DCVTarget,
			"cname_target":             row.CNAMETarget,
			"cloudflare_id":            row.CloudflareID,
			"cf_status":                row.CFStatus,
			"ssl_status":               row.SSLStatus,
			"edge_errors":              row.EdgeErrors,
			"created":                  row.Created,
			"activated_at":             row.ActivatedAt,
			"billed_through":           row.BilledThrough,
			"grace_until":              row.GraceUntil,
			"price_euro_cents":         row.PriceEuroCents,
			"provider_cost_euro_cents": row.ProviderCostEuroCents,
			"updated":                  row.Updated,
		}).Execute(); err != nil {
			return err
		}
		if state == "active" {
			return bumpAppDeploymentForCustomDomain(tx, workspace)
		}
		return nil
	})
	if txErr != nil {
		// Clean up Cloudflare hostname if the prepaid charge or DB insert failed.
		_ = provider.DeleteCustomHostname(callCtx, created.ID)
		if insufficientFunds {
			return nil, Conflict("custom_domain_credits_required", "At least 1 day of positive credits (~3.3 credits) is required to connect a custom domain (100 credits/month, prepaid daily; overdraft cannot be used).")
		}
		return nil, Conflict("domain_taken", "That custom domain could not be reserved.")
	}
	dnsChecks := checkDNSRecords(c.Request.Context(), c.App, row)
	c.Event(Event{App: workspace.Id, Detail: map[string]any{"hostname": hostname, "state": state, "dcv_method": dcvMethod, "provider_mode": mode, "billed_through": row.BilledThrough}})
	return buildCustomDomainView(c.Request.Context(), c.App, workspace, row, dnsChecks)
}

func resolverForAddr(addr string) *net.Resolver {
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 2 * time.Second}
			return d.DialContext(ctx, network, addr)
		},
	}
}

func checkDNSRecords(ctx context.Context, app core.App, row *customDomainRow) map[string]struct {
	ok       bool
	observed string
} {
	out := map[string]struct {
		ok       bool
		observed string
	}{}
	if row == nil {
		return out
	}
	s := servicesOf(app)
	lookup := s.LookupCNAME
	if lookup == nil {
		// Query the domain's authoritative nameserver directly first to avoid
		// local stub-resolver negative NXDOMAIN caching (often 30 min on SOA).
		var authAddrs []string
		if info := detectDNSProvider(ctx, app, dnsx.ApexDomain(row.Hostname)); info != nil {
			for _, ns := range info.Nameservers {
				ns = strings.TrimSuffix(strings.TrimSpace(ns), ".")
				if ns != "" {
					authAddrs = append(authAddrs, net.JoinHostPort(ns, "53"))
				}
			}
		}
		lookup = func(ctx context.Context, host string) (string, error) {
			for _, addr := range authAddrs {
				if c, err := resolverForAddr(addr).LookupCNAME(ctx, host); err == nil {
					return c, nil
				}
			}
			if c, err := resolverForAddr("1.1.1.1:53").LookupCNAME(ctx, host); err == nil {
				return c, nil
			}
			return net.DefaultResolver.LookupCNAME(ctx, host)
		}
	}
	lookupIP := s.LookupIP
	if lookupIP == nil {
		lookupIP = func(ctx context.Context, host string) ([]string, error) {
			if ips, err := resolverForAddr("1.1.1.1:53").LookupHost(ctx, host); err == nil && len(ips) > 0 {
				return ips, nil
			}
			return net.DefaultResolver.LookupHost(ctx, host)
		}
	}
	checkOne := func(name, want string, allowFlattenedIP bool) {
		if name == "" || want == "" {
			return
		}
		dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		got, err := lookup(dctx, name)
		normGot := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(got), "."))
		normWant := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(want), "."))
		if err == nil && normGot == normWant {
			out[name] = struct {
				ok       bool
				observed string
			}{ok: true, observed: normGot}
			return
		}
		// Apex CNAME flattening / ALIAS / Cloudflare-proxied records return A/AAAA IPs
		// matching cname_target instead of a visible CNAME chain.
		if allowFlattenedIP {
			hostIPs, errA := lookupIP(dctx, name)
			wantIPs, errB := lookupIP(dctx, normWant)
			if errA == nil && errB == nil && len(hostIPs) > 0 && len(wantIPs) > 0 {
				wantSet := map[string]bool{}
				for _, ip := range wantIPs {
					wantSet[ip] = true
				}
				for _, ip := range hostIPs {
					if wantSet[ip] {
						out[name] = struct {
							ok       bool
							observed string
						}{ok: true, observed: normWant + " (flattened)"}
						return
					}
				}
			}
		}
		if err != nil || normGot == name {
			out[name] = struct {
				ok       bool
				observed string
			}{ok: false, observed: ""}
			return
		}
		out[name] = struct {
			ok       bool
			observed string
		}{ok: false, observed: normGot}
	}
	checkOne(row.Hostname, row.CNAMETarget, true)
	if row.DCVMethod == "txt" && row.DCVTarget != "" {
		checkOne("_acme-challenge."+row.Hostname, row.DCVTarget, false)
	}
	return out
}

func customDomainCheck(c *Ctx, in *dropapi.CustomDomainCheckInput) (any, error) {
	workspace, err := c.findApp(in.App, true)
	if err != nil {
		return nil, err
	}
	row, err := findCustomDomainRow(c.App, workspace.Id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, NotFound("Custom domain")
	}
	provider, _ := customDomainProvider(c.App)
	now := agentStateOf(c.App).clock().Unix()
	if row.State == "paused" && provider != nil && !workspace.GetBool("archived") && !workspace.GetBool("deleting") {
		if canResume, _ := canAffordCustomDomainRow(c.App, row, now); canResume {
			if err := resumeCustomDomainTx(c.Request.Context(), c.App, provider, workspace, row, now); err != nil {
				return nil, err
			}
		}
	} else if (row.State == "pending" || row.State == "active") && row.BilledThrough <= now {
		if err := renewOrPauseCustomDomain(c.Request.Context(), c.App, provider, workspace, row, now); err != nil {
			return nil, err
		}
	}
	if provider != nil && row.CloudflareID != "" && (row.State == "pending" || row.State == "active") {
		callCtx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
		defer cancel()
		var ch dnsx.CustomHostname
		var perr error
		if row.State == "pending" && now-row.Created >= 45 {
			ch, perr = provider.RevalidateCustomHostname(callCtx, row.CloudflareID, row.DCVMethod)
		} else {
			ch, perr = provider.GetCustomHostname(callCtx, row.CloudflareID)
		}
		if perr == nil {
			wasActive := row.State == "active"
			if err := updateCustomDomainFromEdge(c.Request.Context(), c.App, provider, row, ch, now); err != nil {
				return nil, err
			}
			if !wasActive && row.State == "active" {
				if err := bumpAppDeploymentForCustomDomain(c.App, workspace); err != nil {
					return nil, err
				}
			}
		}
	}
	dnsChecks := checkDNSRecords(c.Request.Context(), c.App, row)
	c.Event(Event{App: workspace.Id, Detail: map[string]any{"hostname": row.Hostname, "state": row.State}})
	return buildCustomDomainView(c.Request.Context(), c.App, workspace, row, dnsChecks)
}

func customDomainDelete(c *Ctx, in *dropapi.CustomDomainDeleteInput) (any, error) {
	workspace, err := c.findApp(in.App, true)
	if err != nil {
		return nil, err
	}
	row, err := findCustomDomainRow(c.App, workspace.Id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, NotFound("Custom domain")
	}
	now := agentStateOf(c.App).clock().Unix()
	wasActive := row.State == "active"
	cfID := row.CloudflareID
	hostname := row.Hostname
	edgeDeleted := true
	if provider, _ := customDomainProvider(c.App); provider != nil && cfID != "" {
		callCtx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
		derr := provider.DeleteCustomHostname(callCtx, cfID)
		cancel()
		if derr != nil {
			edgeDeleted = false
			c.App.Logger().Warn("Custom hostname delete on edge failed; queued for retry", "app", workspace.Id, "hostname", hostname)
		}
	}
	if edgeDeleted {
		if _, err := c.App.DB().Delete("drop_custom_domains", dbx.HashExp{"id": row.ID}).Execute(); err != nil {
			return nil, err
		}
	} else {
		// Keep row in state='deleting' so maintainCustomDomains retries Cloudflare DELETE until it succeeds.
		if err := waitExec(c.App, `UPDATE drop_custom_domains SET state='deleting', updated={:u} WHERE id={:id}`,
			dbx.Params{"u": now, "id": row.ID}); err != nil {
			return nil, err
		}
	}
	if wasActive {
		if err := bumpAppDeploymentForCustomDomain(c.App, workspace); err != nil {
			return nil, err
		}
	}
	c.Event(Event{App: workspace.Id, Detail: map[string]any{"hostname": hostname}})
	return map[string]any{"deleted": true, "hostname": hostname}, nil
}

func updateCustomDomainFromEdge(ctx context.Context, tx core.App, provider dnsx.CustomHostnameProvider, row *customDomainRow, ch dnsx.CustomHostname, now int64) error {
	state, edgeErrs := collapseCloudflareState(ch)
	edgeErrsJSON, _ := json.Marshal(edgeErrs)
	row.State = state
	row.CFStatus = ch.Status
	row.SSLStatus = ch.SSLStatus
	row.EdgeErrors = string(edgeErrsJSON)
	row.Updated = now
	if state == "active" && row.ActivatedAt == 0 {
		row.ActivatedAt = now
	}
	// Delete failed hostnames from Cloudflare immediately so they stop incurring provider cost.
	if state == "failed" && provider != nil && row.CloudflareID != "" {
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		derr := provider.DeleteCustomHostname(callCtx, row.CloudflareID)
		cancel()
		if derr == nil {
			row.CloudflareID = ""
		}
	}
	return waitExec(tx, `UPDATE drop_custom_domains
		SET state={:s}, cloudflare_id={:cfid}, cf_status={:cf}, ssl_status={:ssl}, edge_errors={:e},
		    activated_at={:act}, billed_through={:bt}, updated={:u}
		WHERE id={:id}`, dbx.Params{
		"s": row.State, "cfid": row.CloudflareID, "cf": row.CFStatus, "ssl": row.SSLStatus, "e": row.EdgeErrors,
		"act": row.ActivatedAt, "bt": row.BilledThrough, "u": row.Updated, "id": row.ID,
	})
}

func bumpAppDeploymentForCustomDomain(tx core.App, workspace *core.Record) error {
	workspace.Set("deployment_seq", workspace.GetInt("deployment_seq")+1)
	if err := tx.Save(workspace); err != nil {
		return err
	}
	return syncDesiredSeqs(tx)
}

func cleanupAppCustomDomain(app core.App, appID string) error {
	row, err := findCustomDomainRow(app, appID)
	if err != nil || row == nil {
		return err
	}
	now := agentStateOf(app).clock().Unix()
	cfID := row.CloudflareID
	edgeDeleted := true
	if provider, _ := customDomainProvider(app); provider != nil && cfID != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if derr := provider.DeleteCustomHostname(ctx, cfID); derr != nil {
			edgeDeleted = false
		}
		cancel()
	}
	if edgeDeleted {
		_, err = app.DB().Delete("drop_custom_domains", dbx.HashExp{"id": row.ID}).Execute()
		return err
	}
	return waitExec(app, `UPDATE drop_custom_domains SET state='deleting', updated={:u} WHERE id={:id}`,
		dbx.Params{"u": now, "id": row.ID})
}

func pauseAppCustomDomain(ctx context.Context, app core.App, workspace *core.Record) error {
	row, err := findCustomDomainRow(app, workspace.Id)
	if err != nil || row == nil {
		return err
	}
	if row.State != "pending" && row.State != "active" {
		return nil
	}
	provider, _ := customDomainProvider(app)
	now := agentStateOf(app).clock().Unix()
	return pauseCustomDomainTx(ctx, app, provider, workspace, row, now, "custom_domain.paused_archived")
}

func canAffordCustomDomainRow(app core.App, row *customDomainRow, now int64) (bool, error) {
	if err := reconcileAndExpireCreditsTx(app, row.Owner, now); err != nil {
		return false, err
	}
	state, err := balanceOf(app, row.Owner)
	if err != nil {
		return false, err
	}
	if row.BilledThrough > now {
		return !state.Blocked && state.Balance > 0, nil
	}
	settings, err := creditSettings(app)
	if err != nil {
		return false, err
	}
	needed, _, err := customDomainNextDayQuote(app, row.Owner, row.PriceEuroCents, now, settings)
	if err != nil {
		return false, err
	}
	return hasCustomDomainDayCredits(state, needed), nil
}

func renewOrPauseCustomDomain(ctx context.Context, app core.App, provider dnsx.CustomHostnameProvider, workspace *core.Record, row *customDomainRow, now int64) error {
	var renewed bool
	err := app.RunInTransaction(func(tx core.App) error {
		paidUntil, ok, cerr := chargeCustomDomainPrepaidDayTx(tx, row.Owner, row.App, row.ID, row.PriceEuroCents, now)
		if cerr != nil {
			return cerr
		}
		if !ok {
			return nil
		}
		renewed = true
		row.BilledThrough = paidUntil
		row.GraceUntil = 0
		row.Updated = now
		return waitExec(tx, `UPDATE drop_custom_domains SET billed_through={:bt}, grace_until=0, updated={:u} WHERE id={:id}`,
			dbx.Params{"bt": paidUntil, "u": now, "id": row.ID})
	})
	if err != nil {
		return err
	}
	if renewed {
		return nil
	}
	return pauseCustomDomainTx(ctx, app, provider, workspace, row, now, "custom_domain.paused_unpaid")
}

func pauseCustomDomainTx(ctx context.Context, app core.App, provider dnsx.CustomHostnameProvider, workspace *core.Record, row *customDomainRow, now int64, eventAction string) error {
	wasActive := row.State == "active"
	cfID := row.CloudflareID
	if provider != nil && cfID != "" {
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		derr := provider.DeleteCustomHostname(callCtx, cfID)
		cancel()
		if derr == nil {
			cfID = ""
		} else {
			app.Logger().Warn("Custom hostname delete on pause failed; will retry", "app", row.App, "hostname", row.Hostname)
		}
	} else {
		cfID = ""
	}
	if eventAction == "" {
		eventAction = "custom_domain.paused_unpaid"
	}
	row.State = "paused"
	row.CloudflareID = cfID
	row.CFStatus = "paused"
	row.SSLStatus = "paused"
	row.EdgeErrors = "[]"
	row.GraceUntil = now + customDomainPausedRetentionSeconds
	row.Updated = now
	return app.RunInTransaction(func(tx core.App) error {
		if err := waitExec(tx, `UPDATE drop_custom_domains
			SET state='paused', cloudflare_id={:cfid}, cf_status='paused', ssl_status='paused',
			    edge_errors='[]', grace_until={:g}, updated={:u}
			WHERE id={:id}`, dbx.Params{"cfid": row.CloudflareID, "g": row.GraceUntil, "u": now, "id": row.ID}); err != nil {
			return err
		}
		if wasActive && workspace != nil {
			if err := bumpAppDeploymentForCustomDomain(tx, workspace); err != nil {
				return err
			}
		}
		return WriteEvent(tx, EventRecord{
			Action:      eventAction,
			App:         row.App,
			SubjectUser: row.Owner,
			Detail:      map[string]any{"hostname": row.Hostname, "retain_until": row.GraceUntil},
		})
	})
}

func resumeCustomDomainTx(ctx context.Context, app core.App, provider dnsx.CustomHostnameProvider, workspace *core.Record, row *customDomainRow, now int64) error {
	if provider == nil {
		return ServiceUnavailable("custom_domains_unavailable", "Custom domain provider is unavailable.")
	}
	needsCharge := row.BilledThrough <= now
	if needsCharge {
		if err := requireCustomDomainDayFunds(app, row.Owner, row.PriceEuroCents, now); err != nil {
			return err
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	// If a previous pause failed to delete an older Cloudflare hostname, clean it up first.
	if row.CloudflareID != "" {
		_ = provider.DeleteCustomHostname(callCtx, row.CloudflareID)
	}
	originServer := customOriginServerForApp(app, workspace)
	created, err := createCustomHostnameWithOrigin(callCtx, app, provider, row.Hostname, row.DCVMethod, originServer)
	if err != nil {
		return &dropapi.Error{
			Status:  http.StatusBadGateway,
			Code:    "custom_domain_edge_error",
			Message: "Could not re-register the custom domain with Cloudflare for SaaS.",
		}
	}
	if row.DCVMethod == "txt" && row.DCVTarget == "" {
		if uuid, uerr := provider.DCVDelegationUUID(callCtx); uerr == nil && uuid != "" {
			row.DCVTarget = dnsx.DCVDelegationTarget(row.Hostname, uuid)
		}
	}
	nextState, edgeErrs := collapseCloudflareState(created)
	edgeErrsJSON, _ := json.Marshal(edgeErrs)
	var insufficientFunds bool
	txErr := app.RunInTransaction(func(tx core.App) error {
		paidUntil := row.BilledThrough
		if needsCharge {
			var ok bool
			var cerr error
			paidUntil, ok, cerr = chargeCustomDomainPrepaidDayTx(tx, row.Owner, row.App, row.ID, row.PriceEuroCents, now)
			if cerr != nil {
				return cerr
			}
			if !ok {
				insufficientFunds = true
				return errors.New("insufficient_credits")
			}
		}
		row.State = nextState
		row.CloudflareID = created.ID
		row.CFStatus = created.Status
		row.SSLStatus = created.SSLStatus
		row.EdgeErrors = string(edgeErrsJSON)
		row.GraceUntil = 0
		row.Created = now
		row.BilledThrough = paidUntil
		row.Updated = now
		if nextState == "active" && row.ActivatedAt == 0 {
			row.ActivatedAt = now
		}
		if err := waitExec(tx, `UPDATE drop_custom_domains
			SET state={:s}, cloudflare_id={:cfid}, dcv_target={:dcv}, cf_status={:cf}, ssl_status={:ssl},
			    edge_errors={:e}, grace_until=0, created={:c}, activated_at={:act}, billed_through={:bt}, updated={:u}
			WHERE id={:id}`, dbx.Params{
			"s": row.State, "cfid": row.CloudflareID, "dcv": row.DCVTarget, "cf": row.CFStatus, "ssl": row.SSLStatus,
			"e": row.EdgeErrors, "c": row.Created, "act": row.ActivatedAt, "bt": row.BilledThrough, "u": row.Updated, "id": row.ID,
		}); err != nil {
			return err
		}
		if nextState == "active" && workspace != nil {
			if err := bumpAppDeploymentForCustomDomain(tx, workspace); err != nil {
				return err
			}
		}
		return WriteEvent(tx, EventRecord{
			Action:      "custom_domain.resumed",
			App:         row.App,
			SubjectUser: row.Owner,
			Detail:      map[string]any{"hostname": row.Hostname, "state": row.State, "billed_through": row.BilledThrough},
		})
	})
	if txErr != nil {
		_ = provider.DeleteCustomHostname(callCtx, created.ID)
		if insufficientFunds {
			return Conflict("custom_domain_credits_required", "At least 1 day of positive credits (~3.3 credits) is required to reactivate this custom domain.")
		}
		return txErr
	}
	return nil
}

// enforceCustomDomainGrace is called when an owner becomes credit-blocked.
// Active prepaid windows run until billed_through, then maintainCustomDomains
// pauses and deletes from Cloudflare without holding the SQLite lock across I/O.
func enforceCustomDomainGrace(tx core.App, owner string, now int64) error {
	deadline := now + customDomainPausedRetentionSeconds
	return waitExec(tx, `UPDATE drop_custom_domains SET grace_until={:d}, updated={:now}
		WHERE owner={:o} AND state IN ('pending','active') AND grace_until=0`,
		dbx.Params{"d": deadline, "now": now, "o": owner})
}

// clearCustomDomainGrace clears grace markers when an owner tops up credits.
// Paused domains are automatically re-created on Cloudflare by maintainCustomDomains.
func clearCustomDomainGrace(tx core.App, owner string, now int64) error {
	return waitExec(tx, `UPDATE drop_custom_domains
		SET grace_until=0, updated={:now}
		WHERE owner={:o} AND state IN ('pending','active') AND grace_until>0`,
		dbx.Params{"now": now, "o": owner})
}

// maintainCustomDomains runs one full pass:
//  0. Retry Cloudflare DELETE for any deleting/paused/failed row that still holds a cloudflare_id.
//  1. Reconcile pending hostnames against Cloudflare (and expire unverified claims > 7d).
//  2. Daily prepaid renewal for all pending/active hostnames whose billed_through <= now
//     (and immediate pause for archived/deleting apps or insufficient positive credits).
//  3. Automatically resume paused custom domains once real balance >= 1 prepaid day,
//     or expire paused reservations after 30 days without top-up.
func maintainCustomDomains(ctx context.Context, app core.App, at time.Time) error {
	now := at.Unix()
	provider, _ := customDomainProvider(app)

	// 0. Retry pending Cloudflare deletions so failed DELETE calls never leave orphan hostnames.
	if provider != nil {
		var cleanupRows []customDomainRow
		if err := app.DB().NewQuery(`SELECT * FROM drop_custom_domains
			WHERE cloudflare_id!='' AND state IN ('deleting','paused','failed')
			ORDER BY updated ASC LIMIT 32`).
			WithContext(ctx).All(&cleanupRows); err != nil {
			return err
		}
		for i := range cleanupRows {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			row := cleanupRows[i]
			callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			derr := provider.DeleteCustomHostname(callCtx, row.CloudflareID)
			cancel()
			if derr != nil {
				continue
			}
			_ = app.RunInTransaction(func(tx core.App) error {
				if row.State == "deleting" {
					_, err := tx.DB().Delete("drop_custom_domains", dbx.HashExp{"id": row.ID}).Execute()
					return err
				}
				return waitExec(tx, `UPDATE drop_custom_domains SET cloudflare_id='', updated={:u} WHERE id={:id}`,
					dbx.Params{"u": now, "id": row.ID})
			})
		}
	}

	// 1. Reconcile pending hostnames against Cloudflare.
	var pending []customDomainRow
	if err := app.DB().NewQuery(`SELECT * FROM drop_custom_domains WHERE state='pending' ORDER BY updated ASC LIMIT 16`).
		WithContext(ctx).All(&pending); err != nil {
		return err
	}
	for i := range pending {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		row := &pending[i]
		if now-row.Created >= customDomainPendingTTLSeconds {
			edgeDeleted := true
			if provider != nil && row.CloudflareID != "" {
				callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				if derr := provider.DeleteCustomHostname(callCtx, row.CloudflareID); derr != nil {
					edgeDeleted = false
				}
				cancel()
			}
			_ = app.RunInTransaction(func(tx core.App) error {
				if edgeDeleted {
					_, err := tx.DB().Delete("drop_custom_domains", dbx.HashExp{"id": row.ID}).Execute()
					return err
				}
				return waitExec(tx, `UPDATE drop_custom_domains SET state='deleting', updated={:u} WHERE id={:id}`,
					dbx.Params{"u": now, "id": row.ID})
			})
			continue
		}
		if provider == nil || row.CloudflareID == "" {
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		ch, err := provider.GetCustomHostname(callCtx, row.CloudflareID)
		cancel()
		if err != nil {
			continue
		}
		wasActive := row.State == "active"
		if err := updateCustomDomainFromEdge(ctx, app, provider, row, ch, now); err != nil {
			continue
		}
		if !wasActive && row.State == "active" {
			_ = app.RunInTransaction(func(tx core.App) error {
				if workspace, werr := tx.FindRecordById("apps", row.App); werr == nil {
					return bumpAppDeploymentForCustomDomain(tx, workspace)
				}
				return nil
			})
		}
	}

	// 2. Daily prepaid renewal for pending/active domains (and pause for archived/deleting apps).
	var runningRows []customDomainRow
	if err := app.DB().NewQuery(`SELECT * FROM drop_custom_domains WHERE state IN ('pending','active') ORDER BY billed_through ASC LIMIT 64`).
		WithContext(ctx).All(&runningRows); err != nil {
		return err
	}
	for i := range runningRows {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		row := runningRows[i]
		workspace, werr := app.FindRecordById("apps", row.App)
		if werr != nil || workspace.GetBool("archived") || workspace.GetBool("deleting") {
			_ = pauseCustomDomainTx(ctx, app, provider, workspace, &row, now, "custom_domain.paused_archived")
			continue
		}
		ensureCustomOriginSynced(ctx, app, provider, workspace, &row)
		if row.BilledThrough > now {
			continue
		}
		if err := renewOrPauseCustomDomain(ctx, app, provider, workspace, &row, now); err != nil {
			return err
		}
	}

	// 3. Automatically resume paused domains once Balance >= 1 prepaid day, or expire after 30 days.
	var pausedRows []customDomainRow
	if err := app.DB().NewQuery(`SELECT * FROM drop_custom_domains WHERE state='paused'`).
		WithContext(ctx).All(&pausedRows); err != nil {
		return err
	}
	for i := range pausedRows {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		row := pausedRows[i]
		workspace, werr := app.FindRecordById("apps", row.App)
		appLive := werr == nil && !workspace.GetBool("archived") && !workspace.GetBool("deleting")
		if appLive && provider != nil {
			if ok, err := canAffordCustomDomainRow(app, &row, now); err == nil && ok {
				_ = resumeCustomDomainTx(ctx, app, provider, workspace, &row, now)
				continue
			}
		}
		if row.GraceUntil > 0 && now >= row.GraceUntil {
			_ = app.RunInTransaction(func(tx core.App) error {
				if row.CloudflareID != "" {
					return waitExec(tx, `UPDATE drop_custom_domains SET state='deleting', updated={:u} WHERE id={:id}`,
						dbx.Params{"u": now, "id": row.ID})
				}
				if _, err := tx.DB().Delete("drop_custom_domains", dbx.HashExp{"id": row.ID}).Execute(); err != nil {
					return err
				}
				return WriteEvent(tx, EventRecord{
					Action:      "custom_domain.expired_unpaid",
					App:         row.App,
					SubjectUser: row.Owner,
					Detail:      map[string]any{"hostname": row.Hostname, "grace_until": row.GraceUntil},
				})
			})
		}
	}
	return nil
}

func runCustomDomainMaintenance(ctx context.Context, app core.App) {
	ticker := time.NewTicker(customDomainMaintenanceEvery)
	defer ticker.Stop()
	for {
		if err := maintainCustomDomains(ctx, app, agentStateOf(app).clock()); err != nil && ctx.Err() == nil {
			app.Logger().Warn("Custom domain maintenance failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
