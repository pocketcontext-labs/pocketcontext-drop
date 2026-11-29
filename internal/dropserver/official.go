package dropserver

import (
	"database/sql"
	"errors"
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
	register("catalog.list", officialList)
	register("catalog.upload", officialUpload)
	register("catalog.publish", officialPublish)
	register("catalog.archive", officialArchive)
	register("catalog.activate", officialActivate)
	register("catalog.install", catalogInstall)
	register("app.resize", appResize)
	register("app.upgrade", appUpgrade)
}

type officialRelease struct {
	Baselines   string   `db:"baselines" json:"-"`
	UpgradeFrom []string `db:"-" json:"upgrade_from,omitempty"`
	Prefix      string   `db:"prefix" json:"prefix,omitempty"`
	Archived    bool     `db:"archived" json:"archived"`
	Minimum     int      `db:"min_size" json:"minimum_multiplier"`
	CommitURL   string   `db:"commit_url" json:"commit_url,omitempty"`
	BuiltBy     string   `db:"built_by" json:"built_by,omitempty"`
	Product     string   `db:"product" json:"product"`
	Version     string   `db:"version" json:"version"`
	Digest      string   `db:"digest" json:"sha256"`
	Size        int64    `db:"size" json:"size_bytes"`
	Published   int64    `db:"published" json:"published"`
}

func officialEnabled(app core.App) (bool, error) {
	var enabled bool
	err := app.DB().NewQuery("SELECT enabled FROM drop_official_config WHERE id=1").Row(&enabled)
	return enabled, err
}

func officialList(c *Ctx, in *dropapi.CatalogListInput) (any, error) {
	rows := []officialRelease{}
	// Only current published releases are public to customers. Operators also
	// see the last 50 candidate and superseded versions.
	const columns = "r.*,COALESCE((SELECT group_concat(baseline) FROM drop_upgrade_sources WHERE candidate=r.digest),'') AS baselines,COALESCE((SELECT prefix FROM drop_official_products WHERE product=r.product),'') AS prefix"
	query := "SELECT " + columns + ` FROM drop_official_releases r WHERE archived=0 AND published>0 AND NOT EXISTS
	(SELECT 1 FROM drop_official_releases n WHERE n.product=r.product AND n.archived=0 AND n.published>r.published) ORDER BY product`
	if c.Admin {
		query = "SELECT " + columns + ` FROM drop_official_releases r WHERE r.digest IN (SELECT digest FROM drop_official_releases ORDER BY rowid DESC LIMIT 50)
	    OR (r.published>0 AND NOT EXISTS(SELECT 1 FROM drop_official_releases n WHERE n.product=r.product AND n.archived=0 AND n.published>r.published)) ORDER BY r.rowid DESC`
	}
	if in.AllVersions || in.IncludeArchived {
		query = "SELECT " + columns + ` FROM drop_official_releases r WHERE published>0
		AND (archived=0 OR {:include_archived})
		AND ({:all_versions} OR NOT EXISTS (SELECT 1 FROM drop_official_releases n
		  WHERE n.product=r.product AND n.published>r.published AND (n.archived=0 OR {:include_archived})))
		ORDER BY product,published DESC`
	}
	if err := c.App.DB().NewQuery(query).Bind(dbx.Params{"all_versions": in.AllVersions, "include_archived": in.IncludeArchived}).All(&rows); err != nil {
		return nil, err
	}
	for i := range rows {
		if rows[i].Baselines != "" {
			rows[i].UpgradeFrom = strings.Split(rows[i].Baselines, ",")
		}
		if !c.Admin {
			rows[i].CommitURL = ""
			rows[i].BuiltBy = ""
		}
	}
	enabled, err := officialEnabled(c.App)
	return map[string]any{"enabled": enabled, "releases": rows}, err
}

func validateCandidate(product, version string) error {
	if !slugPattern.MatchString(product) || !betaVersionPattern.MatchString(version) {
		return Invalid("version", "Enter a valid manifest product and release version.")
	}
	return nil
}

func officialUpload(c *Ctx, in *dropapi.OfficialUpload) (any, error) {
	if err := validateCandidate(in.Product, in.Version); err != nil {
		return nil, err
	}
	if servicesOf(c.App).Releases == nil {
		return nil, releasesUnavailable()
	}
	if err := recordCommit(c, in.CommitURL); err != nil {
		return nil, err
	}
	token := security.RandomString(dropapi.UploadTokenLength)
	err := waitExec(c.App, `INSERT INTO drop_official_uploads(token_hash,owner,product,version,commit_url,expires_at)
	VALUES({:hash},{:owner},{:product},{:version},{:commit},{:expires})
	ON CONFLICT(owner) DO UPDATE SET commit_url=excluded.commit_url,token_hash=excluded.token_hash,product=excluded.product,version=excluded.version,expires_at=excluded.expires_at`,
		dbx.Params{"commit": in.CommitURL, "hash": tokenHash(token), "owner": c.Auth.Id, "product": in.Product, "version": in.Version, "expires": time.Now().Add(dropapi.UploadLinkTTL).Unix()})
	c.Event(Event{Detail: map[string]any{"product": in.Product, "version": in.Version}})
	return map[string]string{"path": dropapi.UploadRoutePrefix + token}, err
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

func officialPublish(c *Ctx, in *dropapi.OfficialPublish) (any, error) {
	p := dbx.Params{"digest": in.SHA256}
	var r officialRelease
	if err := c.App.DB().NewQuery("SELECT * FROM drop_official_releases WHERE digest={:digest}").Bind(p).One(&r); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, NotFound("Candidate")
		}
		return nil, err
	}
	if r.Archived {
		return nil, Conflict("release_archived", "This release is archived.")
	}
	if _, err := betaRelease(c.App, r.Digest); err != nil {
		return nil, err
	}
	if err := assignCatalogPrefix(c.App, r.Product, in.Prefix); err != nil {
		return nil, err
	}
	// A repeated publish of an older version never moves it ahead of newer releases.
	if r.Published == 0 {
		if r.CommitURL == "" || r.BuiltBy == "" {
			return nil, Conflict("source_required", "Upload an admin build of the reviewed commit.")
		}
		for _, baseline := range in.UpgradeFrom {
			var allowed bool
			if err := c.App.DB().NewQuery("SELECT EXISTS(SELECT 1 FROM drop_official_releases WHERE digest={:b} AND product={:p} AND published>0)").Bind(dbx.Params{"b": baseline, "p": r.Product}).Row(&allowed); err != nil {
				return nil, err
			}
			if !allowed {
				return nil, Invalid("upgrade_from", "Select published releases of this product.")
			}
			if err := waitExec(c.App, "INSERT OR IGNORE INTO drop_upgrade_sources VALUES({:d},{:b})", dbx.Params{"d": r.Digest, "b": baseline}); err != nil {
				return nil, err
			}
		}
		if err := waitExec(c.App, `UPDATE drop_official_releases SET published=(SELECT MAX(COALESCE(MAX(published),0)+1,unixepoch()) FROM drop_official_releases) WHERE digest={:digest}`, p); err != nil {
			return nil, err
		}
	}
	// Adopt verified legacy deployments only when the exact running release,
	// product executable and managed volume agree. Their runtime stays pinned.
	if err := waitExec(c.App, `UPDATE apps SET official_product={:p},official_target={:d},official_minimum={:minimum} WHERE developer_private=0 AND official_product='' AND executable_name={:p}
	AND crew_enrollment!='' AND crew_owner_email!='' AND generic_beta=0 AND current_release IN
	(SELECT id FROM releases WHERE sha256={:d})`, dbx.Params{"p": r.Product, "d": r.Digest, "minimum": r.Minimum}); err != nil {
		return nil, err
	}
	c.Event(Event{Detail: map[string]any{"product": r.Product, "version": r.Version, "sha256": r.Digest}})
	return map[string]bool{"published": true}, nil
}

func officialArchive(c *Ctx, in *dropapi.BetaDigest) (any, error) {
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

func officialActivate(c *Ctx, _ *dropapi.MeInput) (any, error) {
	var digest string
	err := c.App.DB().NewQuery("SELECT digest FROM drop_official_releases WHERE archived=0 AND published>0 ORDER BY published DESC LIMIT 1").Row(&digest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, Conflict("release_unavailable", "Publish a checked release before enabling the catalog.")
	}
	if err != nil {
		return nil, err
	}
	if _, err = betaRelease(c.App, digest); err != nil {
		return nil, err
	}
	if err := waitExec(c.App, "UPDATE drop_official_config SET enabled=1 WHERE id=1", nil); err != nil {
		return nil, err
	}
	// Links handed out under the old deployment policy cannot cross cutover.
	if err := waitExec(c.App, "DELETE FROM upload_links WHERE used_at=''", nil); err != nil {
		return nil, err
	}
	if err := waitExec(c.App, "DELETE FROM drop_manifest_uploads", nil); err != nil {
		return nil, err
	}
	return map[string]bool{"enabled": true}, nil
}

func currentOfficial(app core.App, product string) (officialRelease, error) {
	var r officialRelease
	err := app.DB().NewQuery("SELECT * FROM drop_official_releases WHERE product={:product} AND archived=0 AND published>0 ORDER BY published DESC LIMIT 1").Bind(dbx.Params{"product": product}).One(&r)
	if errors.Is(err, sql.ErrNoRows) {
		err = Conflict("release_unavailable", "Publish a checked release for this product first.")
	}
	return r, err
}

func selectedOfficial(app core.App, in *dropapi.CatalogInstall) (officialRelease, error) {
	if in.SHA256 == "" {
		return currentOfficial(app, in.Product)
	}
	var r officialRelease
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
	enabled, err := officialEnabled(c.App)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, Conflict("catalog_pending", "The app catalog is not enabled yet.")
	}
	if !slices.Contains(crewBetaSizes, in.Multiplier) {
		return nil, Invalid("multiplier", "Choose a resource multiplier from 1 to 8.")
	}
	r, err := selectedOfficial(c.App, in)
	if err != nil {
		return nil, err
	}
	m, err := betaRelease(c.App, r.Digest)
	if err != nil {
		return nil, err
	}
	if m.App != r.Product {
		return nil, Conflict("candidate_invalid", "The release did not pass manifest checks.")
	}
	port, hook := m.HTTPPort, m.HookPort
	cpu, mem, disk := (in.Multiplier+3)/4, in.Multiplier*256, in.Multiplier*2048
	if err := allowRequiredStorage(c.App, c.Auth.Id, m); err != nil {
		return nil, err
	}
	var prefix string
	if err := c.App.DB().NewQuery("SELECT prefix FROM drop_official_products WHERE product={:p}").Bind(dbx.Params{"p": r.Product}).Row(&prefix); err != nil {
		return nil, err
	}
	kind, features := manifestWorkspaceRuntime(m)
	raw, err := createApp(c, &dropapi.AppCreateInput{Name: in.Name, Slug: prefix + "-" + core.GenerateDefaultRandomId(), Kind: kind, ExecutableName: r.Product, VCPU: &cpu, MemoryMiB: &mem, DiskMiB: &disk, Env: map[string]string{"PORT": strconv.Itoa(port)}, HTTPPort: &port, HookPort: &hook, HealthKind: "tcp"}, features)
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
	if err = betaPlacement(c, a); err != nil {
		return nil, err
	}
	a, err = c.App.FindRecordById("apps", a.Id)
	if err != nil {
		return nil, err
	}
	return installOfficial(c, a, r)
}

func installOfficial(c *Ctx, a *core.Record, r officialRelease) (any, error) {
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
	bumped, err := setCurrentRelease(c.App, a, release)
	if err != nil {
		return nil, err
	}
	if !bumped {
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
	c.Event(Event{App: a.Id, Detail: map[string]any{"product": r.Product, "version": r.Version, "sha256": r.Digest}})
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
	if !slices.Contains(crewBetaSizes, in.Multiplier) {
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
		if err := betaPlacement(c, a); err != nil {
			return nil, err
		}
		if err := bumpDeployment(c.App, a); err != nil {
			return nil, err
		}
		if err := c.App.Save(a); err != nil {
			return nil, err
		}
	}
	c.Event(Event{App: a.Id, Detail: map[string]any{"multiplier": in.Multiplier}})
	return dropapi.AppResult{App: c.appOut(a, nil)}, nil
}

func appUpgrade(c *Ctx, in *dropapi.AppUpgrade) (any, error) {
	a, err := c.writableApp(in.App)
	if err != nil {
		return nil, err
	}
	product := a.GetString("official_product")
	if product == "" {
		return nil, Invalid("app", "Select an official app.")
	}
	desired := a.GetString("official_target")
	var r officialRelease
	if in.SHA256 == desired {
		err = c.App.DB().NewQuery("SELECT * FROM drop_official_releases WHERE digest={:d} AND product={:p} AND published>0").Bind(dbx.Params{"d": desired, "p": product}).One(&r)
	} else {
		r, err = currentOfficial(c.App, product)
	}
	if err != nil {
		return nil, err
	}
	if in.SHA256 != r.Digest {
		return nil, Conflict("release_changed", "Review the current release before installing.")
	}
	if r.Digest != desired {
		if a.GetString("official_installed") != desired {
			return nil, Conflict("upgrade_pending", "The current deployment must be healthy before another release can be installed.")
		}
		var allowed bool
		if err := c.App.DB().NewQuery("SELECT EXISTS(SELECT 1 FROM drop_upgrade_sources WHERE candidate={:d} AND baseline={:b})").Bind(dbx.Params{"d": r.Digest, "b": desired}).Row(&allowed); err != nil {
			return nil, err
		}
		if !allowed {
			return nil, Conflict("upgrade_unavailable", "The administrator has not enabled this upgrade.")
		}
	}
	m, err := betaRelease(c.App, r.Digest)
	if err != nil {
		return nil, err
	}
	if m.App != product || m.HTTPPort != a.GetInt("http_port") || m.HookPort != a.GetInt("hook_port") {
		return nil, Conflict("incompatible_upgrade", "The new release requires a different app configuration.")
	}
	_, features := manifestWorkspaceRuntime(m)
	if features.storage != (a.GetString("crew_enrollment") != "") || features.signInEmail != a.GetBool("sign_in_email_enabled") || features.ownerEmail != (a.GetString("crew_owner_email") != "" && !a.GetBool("private_owner_email")) {
		return nil, Conflict("incompatible_upgrade", "The release requests different managed services from this app.")
	}
	if err := allowRequiredStorage(c.App, a.GetString("owner"), m); err != nil {
		return nil, err
	}
	a.Set("required_s3", slices.Contains(m.Requires, "s3_replica"))
	return installOfficial(c, a, r)
}
