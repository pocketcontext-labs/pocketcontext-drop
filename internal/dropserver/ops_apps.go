package dropserver

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droppolicy"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/usage"
)

func appHostname(a *core.Record, domain string) string {
	if host := a.GetString("hostname"); host != "" || !a.GetBool("developer_private") {
		return host
	}
	if !ValidAppDomain(domain) {
		return ""
	}
	return a.GetString("slug") + "." + domain
}

// App operations (M5a). Ownership: an app belongs to the account that created
// it; reads also show admins any app, writes only its owner, and another
// account's app is a 404 either way. Validation follows internal/appspec, the
// rules the node's renderer applies again, so the server refuses up front what
// the node would reject.

func init() {
	register("app.list", appList)
	register("app.get", appGet)
	register("app.rename", appRename)
	register("app.set", appSet)
	register("app.start", appStart)
	register("app.stop", appStop)
	register("app.suspend", appSuspend)
	register("app.archive", appArchive)
	register("app.restore", appRestore)
}

var slugPattern = regexp.MustCompile(dropapi.SlugPattern)

// normalizeAppRecordID strips an optional NibRunner "d-" prefix when the
// remainder is a valid PocketBase record ID so callers passing either "<id>"
// or "d-<id>" resolve to the same canonical app record.
func normalizeAppRecordID(ref string) string {
	trimmed := strings.TrimSpace(ref)
	if rest, ok := strings.CutPrefix(trimmed, "d-"); ok && recordID.MatchString(rest) {
		return rest
	}
	return trimmed
}

// findApp loads an app by record id (with optional "d-" prefix) or slug.
// Readers see their own apps and, for reads, admins any app; anything else is a 404.
func (c *Ctx) findApp(ref string, write bool) (*core.Record, error) {
	ref = strings.TrimSpace(ref)
	visible := func(r *core.Record) bool {
		return !r.GetBool("deleting") && (r.GetString("owner") == c.Auth.Id || (!write && c.Admin))
	}
	if id := normalizeAppRecordID(ref); recordID.MatchString(id) {
		if r, err := c.App.FindRecordById("apps", id); err == nil && visible(r) {
			return r, nil
		}
	}
	if slugPattern.MatchString(ref) {
		if r, err := c.App.FindFirstRecordByData("apps", "slug", ref); err == nil && visible(r) {
			return r, nil
		}
	}
	return nil, NotFound("App")
}

// writableApp loads an app its owner may change: not archived.
func (c *Ctx) writableApp(ref string) (*core.Record, error) {
	app, err := c.findApp(ref, true)
	if err != nil {
		return nil, err
	}
	if (c.Spec.Name == "app.start" || c.Spec.Name == "app.stop") && app.GetString("official_product") != "" {
		return nil, Forbidden("Official apps suspend automatically and wake on HTTP requests.")
	}
	if pendingDiskRequest(app) && c.Spec.Name != "app.resize" {
		return nil, resizeBusy()
	}
	if appHasPendingRestore(c.App, app.Id) {
		return nil, restoreBusy()
	}
	if app.GetBool("developer_private") && !isBuilder(c.Auth) {
		return nil, Forbidden("Developer access is required to change this custom app.")
	}
	if err := allowCreditDeployment(c.App, app.GetString("owner")); err != nil {
		return nil, err
	}
	if app.GetBool("archived") {
		return nil, Conflict(dropapi.CodeAppArchived, "This app is archived. Restore it first.")
	}
	if app.GetBool("admin_suspended") && c.Spec.Name != "app.stop" && c.Spec.Name != "app.archive" {
		return nil, appSuspendedError(app)
	}
	return app, nil
}

func dateString(r *core.Record, field string) string {
	d := r.GetDateTime(field)
	if d.IsZero() {
		return ""
	}
	return d.String()
}

// appArgs and appEnv decode the JSON fields of an app record.
func appArgs(r *core.Record) []string {
	out := []string{}
	_ = r.UnmarshalJSONField("args", &out)
	if out == nil {
		out = []string{}
	}
	return out
}

func appEnv(r *core.Record) map[string]string {
	out := map[string]string{}
	_ = r.UnmarshalJSONField("env", &out)
	if out == nil {
		out = map[string]string{}
	}
	return out
}

// appOut is the API form of an app record. emails caches owner addresses.
func (c *Ctx) appOut(r *core.Record, emails map[string]string) dropapi.App {
	return c.appOutWithRestoring(r, emails, nil)
}

func (c *Ctx) appOutWithRestoring(r *core.Record, emails map[string]string, restoring map[string]bool) dropapi.App {
	owner := r.GetString("owner")
	email, ok := emails[owner]
	if !ok {
		if owner == c.Auth.Id {
			email = c.Auth.Email()
		} else if u, err := c.App.FindRecordById("users", owner); err == nil {
			email = u.Email()
		}
		if emails != nil {
			emails[owner] = email
		}
	}
	crewOwnerEmail := r.GetString("crew_owner_email")
	kind := "ordinary"
	if crewOwnerEmail != "" || r.GetString("crew_enrollment") != "" {
		kind = "managed"
	}
	syncInterval := ""
	if n := r.GetInt("replica_sync_seconds"); n > 0 && r.GetString("crew_enrollment") != "" {
		syncInterval = appspec.ReplicaSyncInterval(n)
	}
	digest := r.GetString("beta_digest")
	if official := r.GetString("official_target"); official != "" {
		digest = official
	}
	var resizing *dropapi.WorkspaceDiskResize
	var autoResize *dropapi.WorkspaceAutoResize
	if dr := workspaceDiskRequest(r); dr != nil {
		if dr.Outcome != "applied" {
			resizing = &dropapi.WorkspaceDiskResize{
				Multiplier:     dr.Target,
				Outcome:        dr.Outcome,
				Auto:           dr.Auto,
				FromMultiplier: dr.FromTier,
				UsedPercent:    dr.ReasonPct,
			}
		} else if dr.Auto && dr.FromTier > 0 {
			autoResize = &dropapi.WorkspaceAutoResize{
				FromMultiplier: dr.FromTier,
				ToMultiplier:   dr.Target,
				UsedPercent:    dr.ReasonPct,
				At:             dr.At,
			}
		}
	}
	installedVersion := r.GetString("official_version")
	identityLoginPath := ""
	actionInbox := false
	if m, _, merr := appRuntimeManifest(c.App, r); merr == nil {
		if c.Spec.Name == "app.get" && r.GetBool("developer_private") && m.Version != "" {
			installedVersion = m.Version
		}
		identityLoginPath = m.IdentityLoginPath
		actionInbox = !r.GetBool("archived") && !r.GetBool("deleting") && m.HookPort != 0 && manifestSupportsActionInbox(m)
	}
	inboxOpenCount := 0
	if actionInbox && r.GetString("owner") == c.Auth.Id {
		_ = c.App.DB().NewQuery(`SELECT COUNT(*) FROM inbox_items WHERE app={:a} AND owner={:o} AND kind IN ('approval','needs_attention') AND status IN ('pending','needs_attention')`).
			Bind(dbx.Params{"a": r.Id, "o": c.Auth.Id}).Row(&inboxOpenCount)
	}
	isRestoring := false
	if restoring != nil {
		isRestoring = restoring[r.Id]
	} else {
		isRestoring = appHasPendingRestore(c.App, r.Id)
	}
	customSupported, _ := appSupportsCustomDomain(c.App, r)
	customDomainNotice := ""
	customDomainPlaceholder := ""
	if officialProduct := r.GetString("official_product"); officialProduct != "" {
		if listing, lerr := loadCatalogListing(c.App, officialProduct, false); lerr == nil && listing != nil {
			customDomainNotice = listing.CustomDomainNotice
			customDomainPlaceholder = listing.CustomDomainPlaceholder
		}
	}
	return dropapi.App{
		PrivateTiered:           r.GetBool("private_tiered"),
		DiskResize:              resizing,
		AutoResize:              autoResize,
		Restoring:               isRestoring,
		ActionInboxSupported:    actionInbox,
		InboxOpenCount:          inboxOpenCount,
		CustomDomainSupported:   customSupported,
		CustomDomain:            customDomainSummaryForApp(c.App, r.Id),
		CustomDomainNotice:      customDomainNotice,
		CustomDomainPlaceholder: customDomainPlaceholder,
		IdentityLoginPath:       identityLoginPath,
		DeveloperPrivate:    r.GetBool("developer_private"),
		MinimumMultiplier:   r.GetInt("official_minimum"), InstalledVersion: installedVersion, Product: r.GetString("official_product"),
		TargetSHA256:        digest,
		Kind:                kind, CrewOwnerEmail: crewOwnerEmail, SignInEmailEnabled: r.GetBool("sign_in_email_enabled"),
		ReplicaSyncInterval: syncInterval,
		ID:                  r.Id, Name: r.GetString("name"), Slug: r.GetString("slug"), Owner: owner, OwnerEmail: email,
		NibAppID: r.GetString("nib_app_id"), VolumeID: r.GetString("volume_id"), Hostname: appHostname(r, servicesOf(c.App).AppDomain),
		DesiredState: r.GetString("desired_state"), IdleTimeoutMs: r.GetInt("idle_timeout_ms"),
		VCPU: r.GetInt("vcpu"), MemoryMiB: r.GetInt("memory_mib"), DiskMiB: r.GetInt("disk_mib"),
		HookPort: r.GetInt("hook_port"), HTTPPort: r.GetInt("http_port"), ExecutableName: r.GetString("executable_name"),
		Args: appArgs(r), Env: appEnv(r), HealthKind: r.GetString("health_kind"), HealthPath: r.GetString("health_path"),
		DeploymentSeq: r.GetInt("deployment_seq"), DeploymentID: deploymentID(r),
		CurrentRelease: r.GetString("current_release"), DiskLocked: !r.GetDateTime("first_placed_at").IsZero(),
		Archived: r.GetBool("archived"), ArchivedAt: dateString(r, "archived_at"),
		AdminSuspended:       r.GetBool("admin_suspended"),
		AdminSuspendedReason: r.GetString("admin_suspended_reason"),
		AdminSuspendedAt:     dateString(r, "admin_suspended_at"),
		AdminSuspendedBy:     r.GetString("admin_suspended_by"),
		Created:              dateString(r, "created"), Updated: dateString(r, "updated"),
	}
}

const defaultUserDiskQuotaMiB = 10 * 1024

func userDiskQuotaMiB() int {
	if raw := strings.TrimSpace(os.Getenv("DROP_USER_DISK_QUOTA_MIB")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 256 {
			return n
		}
	}
	return defaultUserDiskQuotaMiB
}

// Retained volumes include archived apps until permanent deletion completes.
func (c *Ctx) quota() (dropapi.Quota, error) {
	var used int
	err := c.App.DB().NewQuery("SELECT COALESCE(SUM(disk_mib),0) FROM apps WHERE owner={:o}").Bind(dbx.Params{"o": c.Auth.Id}).Row(&used)
	return dropapi.Quota{Used: used, Limit: userDiskQuotaMiB()}, err
}
func (c *Ctx) checkDisk(add int) error {
	if add <= 0 {
		return nil
	}
	q, err := c.quota()
	if err != nil || q.Unlimited {
		return err
	}
	if add > q.Limit-q.Used {
		return Conflict(dropapi.CodeQuotaExceeded, fmt.Sprintf("This volume would exceed your %d MiB retained-disk allowance (%d MiB already allocated). Archived volumes count until deleted.", q.Limit, q.Used))
	}
	return nil
}

func appList(c *Ctx, in *dropapi.AppListInput) (any, error) {
	limit, offset, err := page(in.Limit, in.Offset)
	if err != nil {
		return nil, err
	}
	if in.All && !c.Admin {
		return nil, Forbidden("Only admins list every account's apps.")
	}
	filter, params := "deleting = false", dbx.Params{}
	if !in.IncludeArchived {
		filter += " && archived = {:archived}"
		params["archived"] = in.Archived
	}
	if !in.All {
		filter += " && owner = {:owner}"
		params["owner"] = c.Auth.Id
	}
	records, err := c.App.FindRecordsByFilter("apps", filter, "-created,-id", limit+1, offset, params)
	if err != nil {
		return nil, err
	}
	q, err := c.quota()
	if err != nil {
		return nil, err
	}
	var restoringIDs []string
	_ = c.App.DB().NewQuery("SELECT DISTINCT target FROM drop_backup_jobs WHERE kind='restore' AND state='pending'").Column(&restoringIDs)
	restoring := make(map[string]bool, len(restoringIDs))
	for _, id := range restoringIDs {
		restoring[id] = true
	}
	out := dropapi.AppList{Apps: []dropapi.App{}, HasMore: len(records) > limit, Quota: q}
	emails := map[string]string{}
	for i, r := range records {
		if i == limit {
			break
		}
		out.Apps = append(out.Apps, c.appOutWithRestoring(r, emails, restoring))
	}
	return out, nil
}

func appGet(c *Ctx, in *dropapi.AppGetInput) (any, error) {
	app, err := c.findApp(in.App, false)
	if err != nil {
		return nil, err
	}
	secrets, err := secretsOf(c.App, app)
	if err != nil {
		return nil, err
	}
	detail := dropapi.AppDetail{App: c.appOut(app, nil), Secrets: secrets}
	detail.App.BackupSupported = backupSupported(c.App, app) == nil
	detail.App.CronSupported = cronSupported(c.App, app) == nil
	if app.GetString("official_product") != "" || app.GetBool("private_tiered") {
		p, err := placementOf(c.App, app.Id)
		if err != nil {
			return nil, err
		}
		detail.App.DiskResizeSupported, err = nodeSupportsResize(c.App, p)
		if err != nil {
			return nil, err
		}
	}
	// Attach the latest valid local disk reading from node_reports (even while
	// sleeping/suspended so the user always sees how full their local disk is).
	if reports, err := c.App.FindRecordsByFilter("node_reports", "app = {:app}", "", 1, 0, dbx.Params{"app": app.Id}); err == nil && len(reports) > 0 {
		if reports[0].GetString("deployment_id") == deploymentID(app) {
			if vu := storedVolumeUsage(reports[0]); vu.Valid() {
				detail.App.VolumeUsage = vu.ToApp()
			}
		}
	}
	// Attach per-app credit breakdown and S3 storage/transfer summary from existing tables.
	if settings, err := creditSettings(c.App); err == nil {
		now := agentStateOf(c.App).clock().UTC()
		var totals struct {
			Compute int64 `db:"compute"`
			S3      int64 `db:"s3"`
			Backup  int64 `db:"backup_storage"`
		}
		if err := c.App.DB().NewQuery(`SELECT
			COALESCE(-SUM(CASE WHEN kind='compute' THEN delta END), 0) AS compute,
			COALESCE(-SUM(CASE WHEN kind='s3' THEN delta END), 0) AS s3,
			COALESCE(-SUM(CASE WHEN kind='backup_storage' THEN delta END), 0) AS backup_storage
			FROM drop_credit_ledger WHERE app={:app} AND owner={:owner}`).
			Bind(dbx.Params{"app": app.Id, "owner": app.GetString("owner")}).One(&totals); err == nil {
			var latestStored usage.Stored
			var invDay string
			if daily, err := c.App.FindRecordsByFilter("app_usage_daily", "app = {:app}", "-day", 1, 0, dbx.Params{"app": app.Id}); err == nil && len(daily) == 1 {
				invDay = daily[0].GetString("day")
				latestStored = usage.Stored{
					CurrentBytes:    int64(daily[0].GetFloat("current_bytes")),
					NoncurrentBytes: int64(daily[0].GetFloat("noncurrent_bytes")),
				}
			}
			var liveMicros int64
			if est := liveS3EstimateForApp(c.App, app.Id, latestStored, now, settings); est != nil {
				liveMicros = est.EstimatedMicros
			}
			detail.Credits = &dropapi.AppCreditSummary{
				Compute:             totals.Compute,
				S3:                  totals.S3,
				LiveS3Today:         liveMicros,
				BackupStorage:       totals.Backup,
				Total:               totals.Compute + totals.S3 + totals.Backup,
				EuroMicrosPerCredit: settings.EuroMicrosPerCredit,
			}
			if app.GetString("crew_enrollment") != "" || totals.S3 > 0 || invDay != "" || liveMicros > 0 {
				month, _, _ := monthBounds(now)
				periods, _ := monthUsage(c.App, now, app.Id)
				var mtd usage.Counts
				if p := periods[app.Id]; p != nil {
					mtd = p.Counts
				}
				snap, _ := liveS3Of(c.App).Snapshot(app.Id, now.Format(time.DateOnly))
				detail.S3Summary = &dropapi.AppS3Summary{
					Month:             month,
					StoredBytes:       latestStored.CurrentBytes + latestStored.NoncurrentBytes,
					CurrentBytes:      latestStored.CurrentBytes,
					NoncurrentBytes:   latestStored.NoncurrentBytes,
					InventoryDay:      invDay,
					BytesIn:           mtd.BytesIn,
					BytesOut:          mtd.BytesOut,
					ClassA:            mtd.ClassA,
					ClassB:            mtd.ClassB,
					LiveBytesInToday:  snap.Counts.BytesIn,
					LiveBytesOutToday: snap.Counts.BytesOut,
					Metered:           servicesOf(c.App).metering(),
				}
			}
		}
	}
	if in.DeletionInventory {
		inventory := dropapi.DeletionInventory{ReplicaMode: "none"}
		if err := c.App.DB().NewQuery("SELECT COUNT(*) FROM releases WHERE app={:app}").Bind(dbx.Params{"app": app.Id}).Row(&inventory.ReleaseCount); err != nil {
			return nil, err
		}
		if app.GetString("crew_enrollment") != "" && servicesOf(c.App).ReplicaBucket != "" {
			eligible, err := replicaEligible(c.App, app)
			if err != nil {
				return nil, err
			}
			inventory.ReplicaMode = "local"
			if eligible {
				inventory.ReplicaMode = "enabled"
			}
		}
		detail.DeletionInventory = &inventory
	}
	if canViewMemoryTelemetry(c) {
		detail.Memory = appMemorySummaryForApp(c.App, app, agentStateOf(c.App).clock().UTC(), false)
	}
	return detail, nil
}

// settings is an app's configuration as the operations validate it.
type settings struct {
	desiredState, startState string
	idleTimeoutMs            int
	vcpu, memoryMiB, diskMiB int
	hookPort, httpPort       int
	crew                     bool
	executable               string
	args                     []string
	env                      map[string]string
	healthKind, healthPath   string
}

func settingsOf(r *core.Record) settings {
	env := appEnv(r)
	for name := range env {
		if appspec.PlatformIdentityEnv(name) {
			delete(env, name)
		}
	}
	return settings{
		desiredState: r.GetString("desired_state"), startState: r.GetString("start_state"),
		idleTimeoutMs: r.GetInt("idle_timeout_ms"), vcpu: r.GetInt("vcpu"), memoryMiB: r.GetInt("memory_mib"),
		hookPort: r.GetInt("hook_port"), crew: r.GetString("crew_enrollment") != "", diskMiB: r.GetInt("disk_mib"), httpPort: r.GetInt("http_port"), executable: r.GetString("executable_name"),
		args: appArgs(r), env: env, healthKind: r.GetString("health_kind"), healthPath: r.GetString("health_path"),
	}
}

func (s settings) apply(r *core.Record) {
	if s.args == nil {
		s.args = []string{}
	}
	if s.env == nil {
		s.env = map[string]string{}
	}
	r.Set("desired_state", s.desiredState)
	r.Set("start_state", s.startState)
	r.Set("idle_timeout_ms", s.idleTimeoutMs)
	r.Set("vcpu", s.vcpu)
	r.Set("memory_mib", s.memoryMiB)
	r.Set("disk_mib", s.diskMiB)
	r.Set("http_port", s.httpPort)
	r.Set("hook_port", s.hookPort)
	r.Set("executable_name", s.executable)
	r.Set("args", s.args)
	r.Set("env", s.env)
	r.Set("health_kind", s.healthKind)
	r.Set("health_path", s.healthPath)
}

// setDesiredState changes the desired state; a running or on-request state
// is also the one app.start returns to.
func (s *settings) setDesiredState(state string) {
	s.desiredState = state
	if state != appspec.StateStopped {
		s.startState = state
	}
}

func between(field string, v, lo, hi int, unit string) error {
	if v < lo || v > hi {
		return Invalid(field, fmt.Sprintf("%s must be %d-%d%s.", field, lo, hi, unit))
	}
	return nil
}

// check validates a configuration. secretNames are the app's secrets, which
// share the environment with the plain variables.
func (s settings) check(secretNames []string) error {
	if !appspec.ValidDesiredState(s.desiredState) {
		return Invalid("desired_state", "desired_state must be running, on-request or stopped.")
	}
	checks := []error{
		between("idle_timeout_ms", s.idleTimeoutMs, appspec.MinIdleMs, appspec.MaxIdleMs, " ms"),
		between("vcpu", s.vcpu, appspec.MinVCPU, appspec.MaxVCPU, ""),
		between("memory_mib", s.memoryMiB, appspec.MinMemoryMiB, appspec.MaxMemoryMiB, " MiB"),
		between("disk_mib", s.diskMiB, appspec.MinDiskMiB, appspec.MaxDiskMiB, " MiB"),
		between("http_port", s.httpPort, appspec.MinPort, appspec.MaxPort, ""),
	}
	for _, err := range checks {
		if err != nil {
			return err
		}
	}
	if !appspec.ValidHookPort(s.hookPort, s.httpPort) {
		return Invalid("hook_port", "Use 0 to disable hooks or a guest port from 1 to 65535 different from the HTTP port.")
	}
	if !appspec.ExecutablePattern.MatchString(s.executable) {
		return Invalid("executable_name", "executable_name must be 1-32 lowercase letters, digits and hyphens, starting with a letter.")
	}
	if field, reason := appspec.CheckArgs(s.args); field != "" {
		return Invalid("args", field+": "+reason+".")
	}
	if field, reason := appspec.CheckHealth(s.healthKind, s.healthPath); field != "" {
		return Invalid("health_"+field, "health "+field+": "+reason+".")
	}
	for _, name := range slices.Sorted(maps.Keys(s.env)) {
		if reason := appspec.CheckAppEnvName(name, s.crew); reason != "" {
			return Invalid("env", "env: "+reason+".")
		}
		if reason := appspec.CheckEnvValue(name, s.env[name]); reason != "" {
			return Invalid("env", "env: "+reason+".")
		}
		if slices.Contains(secretNames, name) {
			return Invalid("env", "env: "+name+" is a secret of this app; delete the secret first.")
		}
	}
	if len(s.env)+len(secretNames) > appspec.MaxEnvEntries {
		return Invalid("env", fmt.Sprintf("An app has at most %d environment variables and secrets together.", appspec.MaxEnvEntries))
	}
	if raw, _ := json.Marshal(s.env); len(raw) > dropapi.MaxEnvJSONBytes {
		return Invalid("env", fmt.Sprintf("The environment is at most %d KiB as JSON.", dropapi.MaxEnvJSONBytes>>10))
	}
	return nil
}

// cleanName checks an app name: 1-80 characters of text, trimmed.
func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	bad := !utf8.ValidString(name) || name == "" || utf8.RuneCountInString(name) > dropapi.MaxAppName
	for _, r := range name {
		bad = bad || unicode.IsControl(r)
	}
	if bad {
		return "", Invalid("name", fmt.Sprintf("The name must be 1-%d characters of text.", dropapi.MaxAppName))
	}
	return name, nil
}

type runtimeFeatures struct {
	tieredDisk      bool
	storage         bool
	storageRequired bool
	signInEmail     bool
	ownerEmail      bool
}

func (f runtimeFeatures) managed() bool {
	return f.storage || f.signInEmail || f.ownerEmail
}

func createApp(c *Ctx, in *dropapi.AppCreateInput, features runtimeFeatures) (any, error) {
	name, err := cleanName(in.Name)
	if err != nil {
		return nil, err
	}
	if !slugPattern.MatchString(in.Slug) {
		return nil, Invalid("slug", "The slug must be "+dropapi.SlugRule+".")
	}
	if isReservedSlug(in.Slug) {
		return nil, Invalid("slug", "The slug "+in.Slug+" is reserved.")
	}

	private := c.Spec.Name == "builder.build_create"
	var taken bool
	err = c.App.DB().NewQuery(`SELECT EXISTS (SELECT 1 FROM apps WHERE slug={:slug}
		UNION ALL SELECT 1 FROM drop_private_slugs WHERE slug={:slug}
		UNION ALL SELECT 1 FROM drop_app_deletions WHERE slug={:slug} AND {:private}=1)`).
		Bind(dbx.Params{"slug": in.Slug, "private": private}).Row(&taken)
	if err != nil {
		return nil, err
	}
	if taken {
		return nil, Conflict(dropapi.CodeSlugTaken, "The slug "+in.Slug+" is taken. Choose another.")
	}
	orInt := func(v *int, fallback int) int {
		if v == nil {
			return fallback
		}
		return *v
	}
	orString := func(v, fallback string) string {
		if v == "" {
			return fallback
		}
		return v
	}
	defaultExecutable, defaultHook := appspec.DefaultExecutable, 0
	s := settings{
		crew: features.managed(), hookPort: orInt(in.HookPort, defaultHook),
		idleTimeoutMs: orInt(in.IdleTimeoutMs, appspec.DefaultIdleMs), vcpu: orInt(in.VCPU, appspec.DefaultVCPU),
		memoryMiB: orInt(in.MemoryMiB, appspec.DefaultMemoryMiB), diskMiB: orInt(in.DiskMiB, appspec.DefaultDiskMiB),
		httpPort: orInt(in.HTTPPort, appspec.DefaultPort), executable: orString(in.ExecutableName, defaultExecutable),
		args: in.Args, env: in.Env, healthKind: orString(in.HealthKind, appspec.HealthTCP), healthPath: in.HealthPath,
		startState: appspec.StateOnRequest,
	}
	s.setDesiredState(orString(in.DesiredState, appspec.StateOnRequest))
	if s.healthKind == appspec.HealthHTTP && s.healthPath == "" {
		s.healthPath = "/"
	}
	if _, reserved := in.Env[guestIdentityEnvName]; reserved {
		return nil, Invalid("env", "env: "+guestIdentityEnvName+" is managed by Drop.")
	}
	if err := s.check(nil); err != nil {
		return nil, err
	}
	if err := allowCreditDeployment(c.App, c.Auth.Id); err != nil {
		return nil, err
	}
	if err := allowAppCreation(c.App, c.Auth.Id); err != nil {
		return nil, err
	}
	if !features.tieredDisk {
		if err := c.checkDisk(s.diskMiB); err != nil {
			return nil, err
		}
	}
	collection, err := c.App.FindCachedCollectionByNameOrId("apps")
	if err != nil {
		return nil, err
	}
	app := core.NewRecord(collection)
	app.Id = core.GenerateDefaultRandomId()
	nibAppID := appspec.AppID(app.Id)
	if features.managed() {
		// authorizeOp reloaded this account inside the creation transaction.
		// Only hosted OTP verification proves ownership of this mailbox.
		if !c.Auth.Verified() {
			return nil, Forbidden("Sign in to hosted Drop with a verified email to create a managed app.")
		}
		email := lowerASCII(c.Auth.Email())
		if !appspec.ValidSignInMailbox(email) || email == droppolicy.Identity.LocalAccountEmail {
			return nil, Invalid("owner", "The verified account address cannot receive app sign-in email.")
		}
		services := servicesOf(c.App)
		if services.AppDomain == "" {
			return nil, Invalid("app_domain", "Configure DROP_APP_DOMAIN before creating a managed app.")
		}
		if features.storageRequired && (services.ReplicaBucket == "" || services.AWSRegion == "") {
			return nil, Invalid("storage", "Configure the replica bucket and AWS region before creating an app that requires S3 replication.")
		}
		app.Set("crew_owner_email", email)
		app.Set("private_owner_email", !features.ownerEmail)
		app.Set("sign_in_email_enabled", features.signInEmail)
		if features.storage {
			app.Set("crew_enrollment", "fresh")
			app.Set("replica_sync_seconds", appspec.DefaultReplicaSyncSeconds)
		}
	}
	if private {
		app.Set("developer_private", true)
	}
	app.Set("owner", c.Auth.Id)
	app.Set("name", name)
	app.Set("slug", in.Slug)
	app.Set("nib_app_id", nibAppID)
	app.Set("volume_id", appspec.VolumeID(nibAppID))
	if domain := servicesOf(c.App).AppDomain; domain != "" {
		app.Set("hostname", in.Slug+"."+domain)
	}
	s.apply(app)
	app.Set("deployment_seq", 1)
	if err := c.App.Save(app); err != nil {
		return nil, err
	}
	c.planMetricsFilter(app)
	c.Event(Event{App: app.Id, Detail: map[string]any{"name": name, "slug": in.Slug}})
	return dropapi.AppResult{App: c.appOut(app, nil)}, nil
}

func appRename(c *Ctx, in *dropapi.AppRenameInput) (any, error) {
	app, err := c.findApp(in.App, true)
	if err != nil {
		return nil, err
	}
	if app.GetBool("developer_private") && !isBuilder(c.Auth) {
		return nil, Forbidden("Developer access is required to change this custom app.")
	}
	if app.GetBool("archived") {
		return nil, Conflict(dropapi.CodeAppArchived, "This app is archived. Restore it first.")
	}
	name, err := cleanName(in.Name)
	if err != nil {
		return nil, err
	}
	previous := app.GetString("name")
	app.Set("name", name)
	if err := c.App.Save(app); err != nil {
		return nil, err
	}
	c.Event(Event{App: app.Id, Detail: map[string]any{"name": name, "previous_name": previous}})
	return dropapi.AppResult{App: c.appOut(app, nil)}, nil
}

func onlyAppName(in *dropapi.AppSetInput) bool {
	return in.Name != nil &&
		in.DesiredState == nil &&
		in.IdleTimeoutMs == nil &&
		in.VCPU == nil &&
		in.MemoryMiB == nil &&
		in.DiskMiB == nil &&
		in.HTTPPort == nil &&
		in.HookPort == nil &&
		in.ExecutableName == nil &&
		in.Args == nil &&
		in.Env == nil &&
		in.HealthKind == nil &&
		in.HealthPath == nil &&
		in.SignInEmailEnabled == nil &&
		in.ReplicaSyncInterval == nil
}

func appSet(c *Ctx, in *dropapi.AppSetInput) (any, error) {
	app, err := c.writableApp(in.App)
	if err != nil {
		return nil, err
	}
	if (app.GetString("beta_digest") != "" || app.GetString("official_product") != "" || app.GetBool("private_tiered")) && !onlyAppName(in) {
		return nil, Forbidden("Drop manages the settings for this app.")
	}
	s := settingsOf(app)
	var changed []string
	if in.SignInEmailEnabled != nil {
		if app.GetString("crew_owner_email") == "" {
			return nil, Invalid("sign_in_email_enabled", "Sign-in email is available only for managed apps.")
		}
		app.Set("sign_in_email_enabled", *in.SignInEmailEnabled)
		changed = append(changed, "sign_in_email_enabled")
	}
	if in.ReplicaSyncInterval != nil {
		if !s.crew {
			return nil, Invalid("replica_sync_interval", "The replica sync interval is available only for apps with S3 replication.")
		}
		d, err := time.ParseDuration(strings.TrimSpace(*in.ReplicaSyncInterval))
		seconds := int(d / time.Second)
		if err != nil || d%time.Second != 0 || seconds < appspec.MinReplicaSyncSeconds || seconds > appspec.MaxReplicaSyncSeconds {
			return nil, Invalid("replica_sync_interval", fmt.Sprintf("The replica sync interval is whole seconds from %ds to %ds, such as \"1s\".", appspec.MinReplicaSyncSeconds, appspec.MaxReplicaSyncSeconds))
		}
		app.Set("replica_sync_seconds", seconds)
		changed = append(changed, "replica_sync_interval")
	}
	if in.Name != nil {
		name, err := cleanName(*in.Name)
		if err != nil {
			return nil, err
		}
		app.Set("name", name)
		changed = append(changed, "name")
	}
	if in.DesiredState != nil {
		if !appspec.ValidDesiredState(*in.DesiredState) {
			return nil, Invalid("desired_state", "desired_state must be running, on-request or stopped.")
		}
		s.setDesiredState(*in.DesiredState)
		changed = append(changed, "desired_state")
	}
	ints := []struct {
		field string
		value *int
		into  *int
	}{
		{"hook_port", in.HookPort, &s.hookPort}, {"idle_timeout_ms", in.IdleTimeoutMs, &s.idleTimeoutMs}, {"vcpu", in.VCPU, &s.vcpu},
		{"memory_mib", in.MemoryMiB, &s.memoryMiB}, {"disk_mib", in.DiskMiB, &s.diskMiB}, {"http_port", in.HTTPPort, &s.httpPort},
	}
	for _, f := range ints {
		if f.value != nil {
			*f.into = *f.value
			changed = append(changed, f.field)
		}
	}
	// The volume's size is fixed at the app's first placement (it exists on
	// the node from then on, even after the placement is cleared).
	if in.DiskMiB != nil && *in.DiskMiB != app.GetInt("disk_mib") && !app.GetDateTime("first_placed_at").IsZero() {
		return nil, Conflict(dropapi.CodeDiskLocked, "The disk size is fixed once an app has been placed on a node.")
	}
	if in.ExecutableName != nil {
		s.executable = *in.ExecutableName
		changed = append(changed, "executable_name")
	}
	if in.Args != nil {
		s.args = *in.Args
		changed = append(changed, "args")
	}
	detail := map[string]any{}
	if in.Env != nil {
		set, unset := in.Env.Set, in.Env.Unset
		for _, name := range unset {
			if name == guestIdentityEnvName {
				return nil, Invalid("env", "env: "+guestIdentityEnvName+" is managed by Drop.")
			}
			if _, both := set[name]; both {
				return nil, Invalid("env", "env: "+name+" is both set and unset.")
			}
			delete(s.env, name)
		}
		for name, value := range set {
			if name == guestIdentityEnvName {
				return nil, Invalid("env", "env: "+guestIdentityEnvName+" is managed by Drop.")
			}
			s.env[name] = value
		}
		// Names only: values may be sensitive even when not secret.
		if len(set) > 0 {
			detail["env_set"] = slices.Sorted(maps.Keys(set))
		}
		if len(unset) > 0 {
			detail["env_unset"] = slices.Sorted(slices.Values(unset))
		}
		changed = append(changed, "env")
	}
	if in.HealthKind != nil {
		s.healthKind = *in.HealthKind
		changed = append(changed, "health_kind")
		if in.HealthPath == nil {
			// Switching kinds without a path: tcp has none, http checks "/".
			switch s.healthKind {
			case appspec.HealthTCP:
				s.healthPath = ""
			case appspec.HealthHTTP:
				if s.healthPath == "" {
					s.healthPath = "/"
				}
			}
		}
	}
	if in.HealthPath != nil {
		s.healthPath = *in.HealthPath
		changed = append(changed, "health_path")
	}
	if len(changed) == 0 {
		return nil, Invalid("app", "Change at least one setting.")
	}
	names, err := secretNames(c.App, app)
	if err != nil {
		return nil, err
	}
	if err := s.check(names); err != nil {
		return nil, err
	}
	if err := c.checkDisk(s.diskMiB - app.GetInt("disk_mib")); err != nil {
		return nil, err
	}
	grows := s.vcpu > app.GetInt("vcpu") || s.memoryMiB > app.GetInt("memory_mib")
	s.apply(app)
	if err := checkInstalledPrivateManifest(c.App, app); err != nil {
		return nil, err
	}
	if grows {
		if err := checkPlacedAppRoom(c.App, app); err != nil {
			return nil, err
		}
	}
	bumped := instanceConfigChanged(app)
	if bumped {
		if err := bumpDeployment(c.App, app); err != nil {
			return nil, err
		}
	}
	if err := c.App.Save(app); err != nil {
		return nil, err
	}
	detail["changed"] = changed
	detail["deployment_bumped"] = bumped
	detail["deployment_seq"] = app.GetInt("deployment_seq")
	c.Event(Event{App: app.Id, Detail: detail})
	return dropapi.AppSetResult{App: c.appOut(app, nil), DeploymentBumped: bumped}, nil
}

// setState starts or stops an app. Neither bumps the deployment: nibrunner
// applies the desired state to the current one.
func setState(c *Ctx, ref string, start bool) (any, error) {
	app, err := c.writableApp(ref)
	if err != nil {
		return nil, err
	}
	state := appspec.StateStopped
	if start {
		if err := checkInstalledPrivateManifest(c.App, app); err != nil {
			return nil, err
		}
		digest := app.GetString("beta_digest")
		if desired := app.GetString("official_target"); desired != "" {
			digest = desired
		}
		if digest != "" {
			if err := allowApprovedRelease(c.App, app.GetString("owner"), digest); err != nil {
				return nil, err
			}
		}
		state = app.GetString("start_state")
		app.Set("desired_state", state)
		err = c.App.Save(app)
	} else {
		err = stopApp(c.App, app)
	}
	if err != nil {
		return nil, err
	}
	c.Event(Event{App: app.Id, Detail: map[string]any{"desired_state": state}})
	return dropapi.AppResult{App: c.appOut(app, nil)}, nil
}

// stopApp is the stop path: the desired state becomes stopped (app.start
// returns to start_state) and nothing else changes. The caller's transaction
// bumps the node's desired_seq (syncDesiredSeqs). The usage limits use it too.
func stopApp(tx core.App, app *core.Record) error {
	app.Set("desired_state", appspec.StateStopped)
	return tx.Save(app)
}

func appStart(c *Ctx, in *dropapi.AppStartInput) (any, error) { return setState(c, in.App, true) }
func appStop(c *Ctx, in *dropapi.AppStopInput) (any, error)   { return setState(c, in.App, false) }

func appSuspendedError(app *core.Record) error {
	if reason := strings.TrimSpace(app.GetString("admin_suspended_reason")); reason != "" {
		return Conflict(dropapi.CodeAppSuspended, "This app is suspended by an administrator: "+reason)
	}
	return Conflict(dropapi.CodeAppSuspended, "This app is suspended by an administrator.")
}

func appSuspend(c *Ctx, in *dropapi.AppSuspendInput) (any, error) {
	if in.Suspended == nil {
		return nil, Invalid("suspended", "Set suspended to true or false.")
	}
	app, err := c.findApp(in.App, false)
	if err != nil {
		return nil, err
	}
	reason := cleanSingleLine(in.Reason, 300)
	if *in.Suspended {
		app.Set("admin_suspended", true)
		app.Set("admin_suspended_reason", reason)
		app.Set("admin_suspended_at", time.Now().UTC())
		app.Set("admin_suspended_by", c.Auth.Id)
	} else {
		reason = ""
		app.Set("admin_suspended", false)
		app.Set("admin_suspended_reason", "")
		app.Set("admin_suspended_at", "")
		app.Set("admin_suspended_by", "")
	}
	if err := c.App.Save(app); err != nil {
		return nil, err
	}
	c.Event(Event{
		App:         app.Id,
		SubjectUser: app.GetString("owner"),
		Detail: map[string]any{
			"suspended": *in.Suspended,
			"reason":    reason,
			"slug":      app.GetString("slug"),
		},
	})
	return dropapi.AppResult{App: c.appOut(app, nil)}, nil
}

func appArchive(c *Ctx, in *dropapi.AppArchiveInput) (any, error) {
	app, err := c.writableApp(in.App)
	if err != nil {
		return nil, err
	}
	app.Set("archived", true)
	app.Set("archived_at", time.Now().UTC())
	if err := c.App.Save(app); err != nil {
		return nil, err
	}
	if err := pauseAppCustomDomain(c.Request.Context(), c.App, app); err != nil {
		c.App.Logger().Warn("Could not pause custom domain on archive", "app", app.Id, "error", err)
	}
	c.planMetricsFilter(app)
	c.Event(Event{App: app.Id, Detail: map[string]any{"slug": app.GetString("slug")}})
	return dropapi.AppResult{App: c.appOut(app, nil)}, nil
}

func appRestore(c *Ctx, in *dropapi.AppRestoreInput) (any, error) {
	app, err := c.findApp(in.App, true)
	if err != nil {
		return nil, err
	}
	if app.GetBool("developer_private") {
		if !isBuilder(c.Auth) {
			return nil, Forbidden("Developer access is required to restore a custom app.")
		}
		if err := checkInstalledPrivateManifest(c.App, app); err != nil {
			return nil, err
		}
	}
	if deleting, err := deletionPending(c.App, app.Id); err != nil || deleting {
		if err != nil {
			return nil, err
		}
		return nil, Conflict("app_deleting", "This app is being permanently deleted.")
	}
	digest := app.GetString("beta_digest")
	if desired := app.GetString("official_target"); desired != "" {
		digest = desired
	}
	if digest != "" {
		if err := allowApprovedRelease(c.App, app.GetString("owner"), digest); err != nil {
			return nil, err
		}
	}
	if err := allowCreditDeployment(c.App, app.GetString("owner")); err != nil {
		return nil, err
	}
	if !app.GetBool("archived") {
		return nil, Conflict(dropapi.CodeAppNotArchived, "This app is not archived.")
	}
	if app.GetBool("admin_suspended") {
		return nil, appSuspendedError(app)
	}

	if err := checkPlacedAppRoom(c.App, app); err != nil {
		return nil, err
	}
	app.Set("archived", false)
	app.Set("archived_at", "")
	if err := c.App.Save(app); err != nil {
		return nil, err
	}
	c.planMetricsFilter(app)
	c.Event(Event{App: app.Id, Detail: map[string]any{"slug": app.GetString("slug")}})
	return dropapi.AppResult{App: c.appOut(app, nil)}, nil
}

// isReservedSlug checks the built-in ReservedSlugs plus any comma-separated
// additions in DROP_RESERVED_SLUGS.
func isReservedSlug(slug string) bool {
	if slices.Contains(dropapi.ReservedSlugs, slug) {
		return true
	}
	extra := strings.TrimSpace(os.Getenv("DROP_RESERVED_SLUGS"))
	if extra == "" {
		return false
	}
	for _, part := range strings.Split(extra, ",") {
		if strings.EqualFold(strings.TrimSpace(part), slug) {
			return true
		}
	}
	return false
}
