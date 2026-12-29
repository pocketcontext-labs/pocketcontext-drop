package dropserver

import (
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func init() {
	register("catalog.list", catalogList)
	register("catalog.upload", catalogUpload)
	register("catalog.publish", catalogPublish)
	register("catalog.upgrade_app", catalogUpgradeApp)
	register("catalog.archive", catalogArchive)
	register("catalog.install", catalogInstall)
	register("app.resize", appResize)
	register("app.upgrade", appUpgrade)
}

type catalogRelease struct {
	Prefix                  string   `db:"prefix" json:"prefix,omitempty"`
	Archived                bool     `db:"archived" json:"archived"`
	Minimum                 int      `db:"min_size" json:"minimum_multiplier"`
	CommitURL               string   `db:"commit_url" json:"commit_url,omitempty"`
	BuiltBy                 string   `db:"built_by" json:"built_by,omitempty"`
	Product                 string   `db:"product" json:"product"`
	DisplayName             string   `db:"display_name" json:"display_name,omitempty"`
	Summary                 string   `db:"summary" json:"summary,omitempty"`
	Category                string   `db:"-" json:"category,omitempty"`
	Tagline                 string   `db:"-" json:"tagline,omitempty"`
	Description             string   `db:"-" json:"description,omitempty"`
	Highlights              []string `db:"-" json:"highlights,omitempty"`
	DocsURL                 string   `db:"-" json:"docs_url,omitempty"`
	Icon                    string   `db:"-" json:"icon,omitempty"`
	Badge                   string   `db:"-" json:"badge,omitempty"`
	SortOrder               int      `db:"sort_order" json:"sort_order"`
	CreateNotice            string   `db:"-" json:"create_notice,omitempty"`
	CustomDomainNotice      string   `db:"-" json:"custom_domain_notice,omitempty"`
	CustomDomainPlaceholder string   `db:"-" json:"custom_domain_placeholder,omitempty"`
	Version                 string   `db:"version" json:"version"`
	Digest                  string   `db:"digest" json:"sha256"`
	Size                    int64    `db:"size" json:"size_bytes"`
	Published               int64    `db:"published" json:"published"`
}

func catalogList(c *Ctx, in *dropapi.CatalogListInput) (any, error) {
	if in.Offset < 0 || in.Offset > 10_000_000 || len(in.Search) > 254 || len(in.Product) > 64 {
		return nil, Invalid("filters", "Choose a supported catalog filter.")
	}
	limit := in.Limit
	if limit != 0 {
		var err error
		if limit, _, err = page(limit, 0); err != nil {
			return nil, err
		}
	}
	rows := []catalogRelease{}
	const columns = `r.*,
		COALESCE((SELECT prefix FROM drop_official_products WHERE product=r.product),'') AS prefix,
		COALESCE((SELECT json_extract(p.manifest,'$.display_name') FROM drop_beta_probes p WHERE p.digest=r.digest AND p.state='valid' LIMIT 1),'') AS display_name,
		COALESCE((SELECT json_extract(p.manifest,'$.summary') FROM drop_beta_probes p WHERE p.digest=r.digest AND p.state='valid' LIMIT 1),'') AS summary,
		COALESCE(l.sort_order, 1000) AS sort_order`
	product := strings.TrimSpace(in.Product)
	search := strings.ToLower(strings.TrimSpace(in.Search))
	params := dbx.Params{
		"product":          product,
		"search":           search,
		"all_versions":     in.AllVersions,
		"include_archived": in.IncludeArchived,
	}
	var query string
	if in.AllVersions || in.IncludeArchived {
		query = "SELECT " + columns + ` FROM drop_official_releases r
		LEFT JOIN drop_catalog_listings l ON l.product = r.product
		WHERE r.published>0
		AND ({:product}='' OR r.product={:product})
		AND ({:search}='' OR instr(lower(r.product),{:search})>0 OR instr(lower(r.version),{:search})>0 OR instr(lower(r.digest),{:search})>0 OR instr(lower(COALESCE(l.display_name,'')),{:search})>0 OR instr(lower(COALESCE(l.category,'')),{:search})>0)
		AND (r.archived=0 OR {:include_archived})
		AND ({:all_versions} OR NOT EXISTS (SELECT 1 FROM drop_official_releases n
		  WHERE n.product=r.product AND n.published>r.published AND (n.archived=0 OR {:include_archived})))
		ORDER BY COALESCE(l.sort_order, 1000) ASC, r.published DESC, r.product ASC`
	} else if c.Admin && product == "" && search == "" {
		query = "SELECT " + columns + ` FROM drop_official_releases r
		LEFT JOIN drop_catalog_listings l ON l.product = r.product
		WHERE r.digest IN (SELECT digest FROM drop_official_releases ORDER BY rowid DESC LIMIT 50)
	    OR (r.published>0 AND r.archived=0) ORDER BY r.rowid DESC`
	} else {
		query = "SELECT " + columns + ` FROM drop_official_releases r
		LEFT JOIN drop_catalog_listings l ON l.product = r.product
		WHERE r.archived=0 AND r.published>0
		AND ({:product}='' OR r.product={:product})
		AND ({:search}='' OR instr(lower(r.product),{:search})>0 OR instr(lower(r.version),{:search})>0 OR instr(lower(COALESCE(l.display_name,'')),{:search})>0 OR instr(lower(COALESCE(l.category,'')),{:search})>0)
		ORDER BY COALESCE(l.sort_order, 1000) ASC, r.published DESC, r.product ASC`
	}
	if limit > 0 {
		query += " LIMIT {:limit} OFFSET {:offset}"
		params["limit"] = limit
		params["offset"] = in.Offset
	}
	if err := c.App.DB().NewQuery(query).Bind(params).All(&rows); err != nil {
		return nil, err
	}
	listings, err := loadCatalogListingsMap(c.App, false)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		var stored *dropapi.CatalogListing
		if l, ok := listings[rows[i].Product]; ok {
			copyL := l
			stored = &copyL
		}
		resolved := resolveCatalogListing(rows[i].Product, stored, dropapi.CatalogListingDefaults{
			DisplayName: rows[i].DisplayName,
			Summary:     rows[i].Summary,
		})
		rows[i].DisplayName = resolved.DisplayName
		rows[i].Category = resolved.Category
		rows[i].Tagline = resolved.Tagline
		rows[i].Description = resolved.Description
		rows[i].Highlights = resolved.Highlights
		rows[i].DocsURL = resolved.DocsURL
		rows[i].Icon = resolved.Icon
		rows[i].Badge = resolved.Badge
		rows[i].SortOrder = resolved.SortOrder
		rows[i].CreateNotice = resolved.CreateNotice
		rows[i].CustomDomainNotice = resolved.CustomDomainNotice
		rows[i].CustomDomainPlaceholder = resolved.CustomDomainPlaceholder
		if !c.Admin {
			rows[i].CommitURL = ""
			rows[i].BuiltBy = ""
		}
	}
	return map[string]any{"enabled": true, "releases": rows}, nil
}

func validateCandidate(product, version string) error {
	if !slugPattern.MatchString(product) || !versionPattern.MatchString(version) {
		return Invalid("version", "Enter a valid manifest product and release version.")
	}
	return nil
}

func catalogUpload(c *Ctx, in *dropapi.CatalogUpload) (any, error) {
	if err := validateCandidate(in.Product, in.Version); err != nil {
		return nil, err
	}
	services := servicesOf(c.App)
	if services.Releases == nil {
		return nil, releasesUnavailable()
	}
	if err := recordCommit(c, in.CommitURL); err != nil {
		return nil, err
	}
	token := security.RandomString(dropapi.UploadTokenLength)
	expires := time.Now().UTC().Add(dropapi.UploadLinkTTL).Truncate(time.Millisecond)
	if err := waitExec(c.App, `INSERT INTO drop_official_uploads(token_hash,owner,product,version,commit_url,expires_at)
	VALUES({:hash},{:owner},{:product},{:version},{:commit},{:expires})
	ON CONFLICT(owner) DO UPDATE SET commit_url=excluded.commit_url,token_hash=excluded.token_hash,product=excluded.product,version=excluded.version,expires_at=excluded.expires_at`,
		dbx.Params{"commit": in.CommitURL, "hash": tokenHash(token), "owner": c.Auth.Id, "product": in.Product, "version": in.Version, "expires": expires.Unix()}); err != nil {
		return nil, err
	}
	path := dropapi.UploadRoutePrefix + token
	url := c.publicURL() + path
	expiresAt := expires.Format(time.RFC3339)
	// The event never holds the token or the URL.
	c.Event(Event{Detail: map[string]any{"product": in.Product, "version": in.Version, "expires_at": expiresAt}})
	return dropapi.UploadLink{
		URL:       url,
		Path:      path,
		Method:    http.MethodPut,
		MaxBytes:  services.ReleaseMaxBytes,
		ExpiresAt: expiresAt,
		Example:   "curl -fsS -T FILE '" + url + "'",
	}, nil
}

var catalogPrefixPattern = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,14}[a-z0-9])?$`)

func assignCatalogPrefix(app core.App, product, prefix string) error {
	var assigned string
	p := dbx.Params{"p": product, "prefix": prefix}
	err := app.DB().NewQuery("SELECT prefix FROM drop_official_products WHERE product={:p}").Bind(p).Row(&assigned)
	if err == nil {
		if prefix != "" && prefix != assigned {
			return Conflict("prefix_assigned", "This product already has a permanent catalog prefix.")
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !catalogPrefixPattern.MatchString(prefix) || prefix == "dev" || strings.HasPrefix(prefix, "dev-") {
		return Invalid("prefix", "Choose a catalog prefix of 1–16 lowercase letters, digits or hyphens, starting with a letter and ending with a letter or digit. Prefixes beginning with dev- and the prefix dev are reserved.")
	}
	result, err := app.DB().NewQuery("INSERT INTO drop_official_products(product,prefix) VALUES({:p},{:prefix}) ON CONFLICT(prefix) DO NOTHING").Bind(p).Execute()
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return Conflict("prefix_taken", "This catalog prefix belongs to another product.")
	}
	return err
}

func checkReleaseRuntimeCompatibility(app core.App, product string, candidate dropapi.AppManifest) error {
	var prevDigest string
	err := app.DB().NewQuery("SELECT digest FROM drop_official_releases WHERE product={:p} AND published>0 ORDER BY published DESC LIMIT 1").
		Bind(dbx.Params{"p": product}).Row(&prevDigest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	prevM, err := approvedManifest(app, prevDigest)
	if err != nil {
		return nil
	}
	prevFeatures := manifestWorkspaceRuntime(prevM)
	nextFeatures := manifestWorkspaceRuntime(candidate)
	if candidate.HTTPPort != prevM.HTTPPort || candidate.HookPort != prevM.HookPort ||
		nextFeatures.storage != prevFeatures.storage ||
		nextFeatures.signInEmail != prevFeatures.signInEmail ||
		nextFeatures.ownerEmail != prevFeatures.ownerEmail {
		return Conflict("incompatible_release", "This release changes ports or managed services from prior releases of "+product+". Publish breaking changes as a new catalog app instead (for example, "+product+"-v2).")
	}
	return nil
}

func catalogPublish(c *Ctx, in *dropapi.CatalogPublish) (any, error) {
	p := dbx.Params{"digest": in.SHA256}
	var r catalogRelease
	if err := c.App.DB().NewQuery("SELECT * FROM drop_official_releases WHERE digest={:digest}").Bind(p).One(&r); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, NotFound("Candidate")
		}
		return nil, err
	}
	if r.Archived {
		return nil, Conflict("release_archived", "This release is archived.")
	}
	m, err := approvedManifest(c.App, r.Digest)
	if err != nil {
		return nil, err
	}
	if err := assignCatalogPrefix(c.App, r.Product, in.Prefix); err != nil {
		return nil, err
	}
	// A repeated publish of the already-current release is a no-op; older
	// superseded releases are archived and rejected above (forward-only).
	if r.Published == 0 {
		if r.CommitURL == "" || r.BuiltBy == "" {
			return nil, Conflict("source_required", "Upload an admin build of the reviewed commit.")
		}
		if err := checkReleaseRuntimeCompatibility(c.App, r.Product, m); err != nil {
			return nil, err
		}
		// Automatically supersede any previous current release of this product
		// so each product has at most one active current release and retiring
		// it never silently rolls back to an older version.
		if err := waitExec(c.App, "UPDATE drop_official_releases SET archived=1 WHERE product={:p} AND digest!={:digest} AND published>0 AND archived=0", dbx.Params{"p": r.Product, "digest": r.Digest}); err != nil {
			return nil, err
		}
		if err := waitExec(c.App, `UPDATE drop_official_releases SET published=(SELECT MAX(COALESCE(MAX(published),0)+1,unixepoch()) FROM drop_official_releases), archived=0 WHERE digest={:digest}`, p); err != nil {
			return nil, err
		}
	}
	c.Event(Event{Detail: map[string]any{"product": r.Product, "version": r.Version, "sha256": r.Digest}})
	return map[string]bool{"published": true}, nil
}

func catalogArchive(c *Ctx, in *dropapi.DigestInput) (any, error) {
	result, err := c.App.DB().NewQuery("UPDATE drop_official_releases SET archived=1 WHERE digest={:d} AND published>0").Bind(dbx.Params{"d": in.SHA256}).Execute()
	if err != nil {
		return nil, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, NotFound("Published release")
	}
	c.Event(Event{Detail: map[string]any{"sha256": in.SHA256}})
	return map[string]bool{"archived": true}, nil
}

func currentCatalogRelease(app core.App, product string) (catalogRelease, error) {
	var r catalogRelease
	err := app.DB().NewQuery("SELECT * FROM drop_official_releases WHERE product={:product} AND archived=0 AND published>0 ORDER BY published DESC LIMIT 1").Bind(dbx.Params{"product": product}).One(&r)
	if errors.Is(err, sql.ErrNoRows) {
		err = Conflict("release_unavailable", "Publish a checked release for this product first.")
	}
	return r, err
}

func selectedCatalogRelease(app core.App, in *dropapi.CatalogInstall) (catalogRelease, error) {
	if in.SHA256 == "" {
		return currentCatalogRelease(app, in.Product)
	}
	var r catalogRelease
	err := app.DB().NewQuery("SELECT * FROM drop_official_releases WHERE product={:p} AND digest={:d} AND published>0").
		Bind(dbx.Params{"p": in.Product, "d": in.SHA256}).One(&r)
	if errors.Is(err, sql.ErrNoRows) {
		return r, Conflict("release_unavailable", "Choose a published release of the selected app.")
	}
	if err == nil && r.Archived && !in.AllowArchived {
		return r, Conflict("release_archived", "Confirm the archived release to install it.")
	}
	return r, err
}

func catalogInstall(c *Ctx, in *dropapi.CatalogInstall) (any, error) {
	if !isBuilder(c.Auth) && (in.Multiplier != nil || in.SHA256 != "" || in.AllowArchived) {
		return nil, Forbidden("Only developer accounts can choose an explicit release or app size.")
	}
	if in.Multiplier != nil && !slices.Contains(resourceMultipliers, *in.Multiplier) {
		return nil, Invalid("multiplier", "Choose a resource multiplier from 1 to 8.")
	}
	return installCatalogApp(c, in, in.Multiplier)
}

func installCatalogApp(c *Ctx, in *dropapi.CatalogInstall, explicitMultiplier *int) (any, error) {
	if explicitMultiplier != nil && !slices.Contains(resourceMultipliers, *explicitMultiplier) {
		return nil, Invalid("multiplier", "Choose a resource multiplier from 1 to 8.")
	}
	r, err := selectedCatalogRelease(c.App, in)
	if err != nil {
		return nil, err
	}
	m, err := approvedManifest(c.App, r.Digest)
	if err != nil {
		return nil, err
	}
	if m.App != r.Product {
		return nil, Conflict("candidate_invalid", "The release did not pass manifest checks.")
	}
	port, hook := m.HTTPPort, m.HookPort
	multiplier := r.Minimum
	if explicitMultiplier != nil {
		multiplier = *explicitMultiplier
	}
	cpu, mem, disk := (multiplier+3)/4, multiplier*256, multiplier*2048
	if err := allowRequiredStorage(c.App, c.Auth.Id, m); err != nil {
		return nil, err
	}
	var prefix string
	if err := c.App.DB().NewQuery("SELECT prefix FROM drop_official_products WHERE product={:p}").Bind(dbx.Params{"p": r.Product}).Row(&prefix); err != nil {
		return nil, err
	}
	features := manifestWorkspaceRuntime(m)
	raw, err := createApp(c, &dropapi.AppCreateInput{Name: in.Name, Slug: prefix + "-" + core.GenerateDefaultRandomId(), ExecutableName: r.Product, VCPU: &cpu, MemoryMiB: &mem, DiskMiB: &disk, Env: map[string]string{"PORT": strconv.Itoa(port)}, HTTPPort: &port, HookPort: &hook, HealthKind: "tcp"}, features)
	if err != nil {
		return nil, err
	}
	a, err := c.App.FindRecordById("apps", raw.(dropapi.AppResult).App.ID)
	if err != nil {
		return nil, err
	}
	a.Set("required_s3", slices.Contains(m.Requires, "s3_replica"))
	a.Set("official_product", r.Product)
	a.Set("official_target", r.Digest)
	a.Set("beta_digest", r.Digest)
	if err = c.App.Save(a); err != nil {
		return nil, err
	}
	if err = placeApp(c, a); err != nil {
		return nil, err
	}
	a, err = c.App.FindRecordById("apps", a.Id)
	if err != nil {
		return nil, err
	}
	return installCatalogRelease(c, a, r)
}

func installCatalogRelease(c *Ctx, a *core.Record, r catalogRelease) (any, error) {
	key, err := awsx.ReleaseKey(r.Digest)
	if err != nil {
		return nil, err
	}
	release, _, err := findOrCreateRelease(c.App, a, r.Digest, key, r.Size, r.Version, c.Auth.Id)
	if err != nil {
		return nil, err
	}
	a.Set("official_target", r.Digest)
	a.Set("official_minimum", max(r.Minimum, a.GetInt("official_minimum")))
	// Operator-managed legacy workspaces keep their old renderer/quota mode
	// until the owner explicitly chooses a new compute size.
	if a.GetString("beta_digest") != "" {
		a.Set("beta_digest", r.Digest)
	}
	var manifestPtr *dropapi.AppManifest
	if m, err := approvedManifest(c.App, r.Digest); err == nil && m.Schema != "" {
		manifestPtr = &m
	}
	identityChanged, err := applyGuestIdentityForManifest(c.App, a, manifestPtr)
	if err != nil {
		return nil, err
	}
	bumped, err := setCurrentRelease(c.App, a, release)
	if err != nil {
		return nil, err
	}
	if !bumped && identityChanged {
		if err := bumpDeployment(c.App, a); err != nil {
			return nil, err
		}
	} else if !bumped {
		raw, err := appStatus(c, &dropapi.StatusInput{App: a.Id})
		if err != nil {
			return nil, err
		}
		status := raw.(dropapi.Status)
		if status.ReportedDeploymentID == status.DeploymentID && failurePhases[status.Phase] {
			if err := bumpDeployment(c.App, a); err != nil {
				return nil, err
			}
		}
	}
	if err := c.App.Save(a); err != nil {
		return nil, err
	}
	ev := Event{App: a.Id, Detail: map[string]any{"product": r.Product, "version": r.Version, "sha256": r.Digest}}
	if owner := a.GetString("owner"); owner != "" && owner != c.Auth.Id {
		ev.SubjectUser = owner
	}
	c.Event(ev)
	return dropapi.AppResult{App: c.appOut(a, nil)}, nil
}

func appResize(c *Ctx, in *dropapi.AppResize) (any, error) {
	a, err := c.writableApp(in.App)
	if err != nil {
		return nil, err
	}
	if p, err := placementOf(c.App, a.Id); err != nil {
		return nil, err
	} else if moving(p) {
		return nil, moveInProgress()
	}
	if a.GetString("official_product") == "" && !(a.GetBool("developer_private") && a.GetBool("private_tiered")) {
		return nil, Invalid("app", "Select an app with resource tiers.")
	}
	if !slices.Contains(resourceMultipliers, in.Multiplier) {
		return nil, Invalid("multiplier", "Choose a resource multiplier from 1 to 8.")
	}
	if r := workspaceDiskRequest(a); r != nil && r.Outcome == "pending" {
		if r.Target == in.Multiplier {
			return dropapi.AppResult{App: c.appOut(a, nil)}, nil
		}
		return nil, resizeBusy()
	}
	if in.Multiplier*2048 != a.GetInt("disk_mib") {
		p, err := placementOf(c.App, a.Id)
		if err != nil {
			return nil, err
		}
		supported, err := nodeSupportsResize(c.App, p)
		if err != nil {
			return nil, err
		}
		if supported {
			return startDiskResize(c, a, p, in.Multiplier)
		}
	}
	if in.Multiplier*256 < a.GetInt("memory_mib") && in.Multiplier*2048 < a.GetInt("disk_mib") {
		return nil, volumeDowngradeError(c, a, in.Multiplier*2048)
	}
	if a.GetInt("memory_mib") != in.Multiplier*256 || a.GetInt("vcpu") != (in.Multiplier+3)/4 {
		a.Set("beta_digest", a.GetString("official_target"))
		a.Set("vcpu", (in.Multiplier+3)/4)
		a.Set("memory_mib", in.Multiplier*256)
		if err := placeApp(c, a); err != nil {
			return nil, err
		}
		if err := bumpDeployment(c.App, a); err != nil {
			return nil, err
		}
		if err := c.App.Save(a); err != nil {
			return nil, err
		}
		resolveMemoryIncidents(c.App, a.Id)
	}
	c.Event(Event{App: a.Id, Detail: map[string]any{"multiplier": in.Multiplier}})
	return dropapi.AppResult{App: c.appOut(a, nil)}, nil
}

func appUpgrade(c *Ctx, in *dropapi.AppUpgrade) (any, error) {
	a, err := c.writableApp(in.App)
	if err != nil {
		return nil, err
	}
	return upgradeCatalogApp(c, a, in, false)
}

// catalogUpgradeApp lets an admin upgrade any non-private, non-archived
// official catalog app forward to the current release on behalf of its owner.
func catalogUpgradeApp(c *Ctx, in *dropapi.AppUpgrade) (any, error) {
	a, err := c.findApp(in.App, false)
	if err != nil {
		return nil, err
	}
	if a.GetString("official_product") == "" {
		return nil, Invalid("app", "Select an official app.")
	}
	if pendingDiskRequest(a) {
		return nil, resizeBusy()
	}
	if appHasPendingRestore(c.App, a.Id) {
		return nil, restoreBusy()
	}
	if a.GetBool("archived") {
		return nil, Conflict(dropapi.CodeAppArchived, "This app is archived. Restore it first.")
	}
	return upgradeCatalogApp(c, a, in, true)
}

func upgradeCatalogApp(c *Ctx, a *core.Record, in *dropapi.AppUpgrade, adminForce bool) (any, error) {
	if p, err := placementOf(c.App, a.Id); err != nil {
		return nil, err
	} else if moving(p) {
		return nil, moveInProgress()
	}
	product := a.GetString("official_product")
	if product == "" {
		return nil, Invalid("app", "Select an official app.")
	}
	desired := a.GetString("official_target")
	var (
		r   catalogRelease
		err error
	)
	if in.SHA256 != "" && in.SHA256 == desired {
		err = c.App.DB().NewQuery("SELECT * FROM drop_official_releases WHERE digest={:d} AND product={:p} AND published>0").Bind(dbx.Params{"d": desired, "p": product}).One(&r)
	} else {
		r, err = currentCatalogRelease(c.App, product)
	}
	if err != nil {
		return nil, err
	}
	if in.SHA256 != "" && in.SHA256 != r.Digest {
		return nil, Conflict("release_changed", "Review the current release before installing.")
	}
	if r.Digest != desired {
		if !adminForce && a.GetString("official_installed") != desired {
			return nil, Conflict("upgrade_pending", "The current deployment must be healthy before another release can be installed.")
		}
		// Forward-only universal upgrades: any prior published release of the
		// same product can upgrade directly to the current release, and
		// downgrading to an older release is always refused.
		var desiredPublished int64
		err := c.App.DB().NewQuery("SELECT published FROM drop_official_releases WHERE digest={:b} AND product={:p} AND published>0").
			Bind(dbx.Params{"b": desired, "p": product}).Row(&desiredPublished)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil && r.Published <= desiredPublished {
			return nil, Conflict("downgrade_forbidden", "Upgrades move forward only; downgrading to an older release is not allowed.")
		}
	}
	m, err := approvedManifest(c.App, r.Digest)
	if err != nil {
		return nil, err
	}
	if m.App != product || m.HTTPPort != a.GetInt("http_port") || m.HookPort != a.GetInt("hook_port") {
		return nil, Conflict("incompatible_upgrade", "The new release requires a different app configuration.")
	}
	features := manifestWorkspaceRuntime(m)
	if features.storage != (a.GetString("crew_enrollment") != "") || features.signInEmail != a.GetBool("sign_in_email_enabled") || features.ownerEmail != (a.GetString("crew_owner_email") != "" && !a.GetBool("private_owner_email")) {
		return nil, Conflict("incompatible_upgrade", "The release requests different managed services from this app.")
	}
	if !adminForce {
		if err := allowRequiredStorage(c.App, a.GetString("owner"), m); err != nil {
			return nil, err
		}
	}
	a.Set("required_s3", slices.Contains(m.Requires, "s3_replica"))
	return installCatalogRelease(c, a, r)
}
