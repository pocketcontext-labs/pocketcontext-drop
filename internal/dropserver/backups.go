package dropserver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func init() {
	register("backup.list", backupList)
	register("backup.configure", backupConfigure)
	register("backup.create", backupCreate)
	register("backup.restore", backupRestore)
	register("backup.job_cancel", backupJobCancel)
	register("backup.delete", backupDelete)
	register("backup.download_link", backupDownloadLink)
}

type backupPurgeTarget struct {
	ID, Owner string
}

type backupInfo struct {
	ReadyAt int64 `db:"ready_at" json:"ready_at,omitempty"`
	Rate    int64 `db:"microcredits_per_gib_month" json:"microcredits_per_gib_month,omitempty"`

	ID      string `db:"id" json:"id"`
	App     string `db:"app" json:"app"`
	Name    string `db:"name" json:"name"`
	State   string `db:"state" json:"state"`
	Created int64  `db:"created" json:"created"`
	SHA256  string `db:"sha256" json:"sha256,omitempty"`
	Bytes   int64  `db:"bytes" json:"bytes"`
	Product string `db:"product" json:"product,omitempty"`
	Origin  string `db:"origin" json:"origin,omitempty"`
}

type backupRow struct {
	ID         string `db:"id"`
	App        string `db:"app"`
	Name       string `db:"name"`
	Release    string `db:"release_sha"`
	Multiplier int    `db:"multiplier"`
	State      string `db:"state"`
	SHA256     string `db:"sha256"`
	Bytes      int64  `db:"bytes"`
	Product    string `db:"product"`
	Origin     string `db:"origin"`
}

type backupPolicy struct {
	App      string `db:"app" json:"app"`
	NextAt   int64  `db:"next_at" json:"next_at"`
	CronExpr string `db:"cron_expr" json:"cron_expr,omitempty"`
	Timezone string `db:"timezone" json:"timezone,omitempty"`
}

type backupActivity struct {
	Error  string `db:"error" json:"error,omitempty"`
	ID     string `db:"id" json:"id"`
	Backup string `db:"backup_id" json:"backup"`
	App    string `db:"target" json:"app"`
	Kind   string `db:"kind" json:"kind"`
	State  string `db:"state" json:"state"`
}

// appMaxBackupBytes returns the effective archive cap for an app:
// min(app_disk_bytes, dropapi.MaxBackupBytes).
func appMaxBackupBytes(a *core.Record) int64 {
	disk := int64(a.GetInt("disk_mib")) * appspec.MiB
	if disk <= 0 || disk > dropapi.MaxBackupBytes {
		return dropapi.MaxBackupBytes
	}
	return disk
}

func backupList(c *Ctx, _ *dropapi.MeInput) (any, error) {
	p := dbx.Params{"o": c.Auth.Id}
	backups := []backupInfo{}
	if err := c.App.DB().NewQuery(`SELECT b.id,b.app,b.name,b.state,b.created,b.sha256,b.bytes,b.product,b.origin,COALESCE(m.ready_at,0) AS ready_at,
      COALESCE(m.microcredits_per_gib_month,0) AS microcredits_per_gib_month
      FROM drop_backups b LEFT JOIN drop_backup_meter m ON m.backup=b.id WHERE b.owner={:o} AND b.state NOT IN ('expiring','uploading') ORDER BY b.created DESC,b.id DESC LIMIT 500`).Bind(p).All(&backups); err != nil {
		return nil, err
	}
	policies := []backupPolicy{}
	if err := c.App.DB().NewQuery(`SELECT p.app,p.next_at,COALESCE(s.cron_expr,'') AS cron_expr,COALESCE(s.timezone,'UTC') AS timezone
		FROM drop_backup_policies p JOIN apps a ON a.id=p.app
		LEFT JOIN drop_schedules s ON s.app=p.app AND s.kind='backup'
		WHERE a.owner={:o}`).Bind(p).All(&policies); err != nil {
		return nil, err
	}
	jobs := []backupActivity{}
	if err := c.App.DB().NewQuery("SELECT j.id,j.backup_id,j.target,j.kind,j.state,j.error FROM drop_backup_jobs j JOIN drop_backups b ON b.id=j.backup_id WHERE b.owner={:o} AND b.state!='expiring' ORDER BY j.created DESC,j.id DESC LIMIT 500").Bind(p).All(&jobs); err != nil {
		return nil, err
	}
	type eligibleApp struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Slug     string `json:"slug"`
		Product  string `json:"product,omitempty"`
		MaxBytes int64  `json:"max_bytes,omitempty"`
	}
	type importProduct struct {
		Product           string `json:"product"`
		MinimumMultiplier int    `json:"minimum_multiplier,omitempty"`
	}
	showSizing := isBuilder(c.Auth) || hostedAdmin(c.App, c.Auth)
	eligible := []eligibleApp{}
	importProducts := []importProduct{}
	if servicesOf(c.App).Backups != nil {
		apps, err := c.App.FindRecordsByFilter("apps", "owner = {:o} && archived = false && deleting = false", "name", 500, 0, p)
		if err != nil {
			return nil, err
		}
		for _, a := range apps {
			if backupSupported(c.App, a) == nil {
				prod := a.GetString("official_product")
				if prod == "" {
					if m, _, merr := appRuntimeManifest(c.App, a); merr == nil {
						prod = m.App
					}
				}
				item := eligibleApp{ID: a.Id, Name: a.GetString("name"), Slug: a.GetString("slug"), Product: prod}
				if showSizing {
					item.MaxBytes = appMaxBackupBytes(a)
				}
				eligible = append(eligible, item)
			}
		}
		var activeReleases []struct {
			Product string `db:"product"`
			Digest  string `db:"digest"`
			Minimum int    `db:"min_size"`
		}
		if err := c.App.DB().NewQuery(`SELECT product,digest,min_size FROM drop_official_releases
			WHERE published > 0 AND archived = 0 ORDER BY product ASC`).All(&activeReleases); err != nil {
			return nil, err
		}
		for _, rel := range activeReleases {
			if m, merr := approvedManifest(c.App, rel.Digest); merr == nil && slices.Contains(m.Optional, "platform_backup_v1") {
				item := importProduct{Product: rel.Product}
				if showSizing {
					item.MinimumMultiplier = max(1, rel.Minimum)
				}
				importProducts = append(importProducts, item)
			}
		}
	}
	var pricing backupQuote
	if !hostedAdmin(c.App, c.Auth) {
		var err error
		pricing, err = backupPricing(c.App, c.Auth.Id)
		if err != nil {
			return nil, err
		}
	}
	return map[string]any{"pricing": pricing, "eligible_apps": eligible, "import_products": importProducts, "backups": backups, "policies": policies, "jobs": jobs}, nil
}

func backupSupported(app core.App, a *core.Record) error {
	if servicesOf(app).Backups == nil {
		return ServiceUnavailable("backups_unavailable", "Backup storage is unavailable.")
	}
	if !a.GetBool("archived") && !a.GetBool("deleting") {
		m, _, err := appRuntimeManifest(app, a)
		if err == nil && slices.Contains(m.Optional, "platform_backup_v1") {
			return nil
		}
	}
	return Conflict("backups_unsupported", "Choose an active app with platform backup support.")
}

func backupConfigure(c *Ctx, in *dropapi.BackupPolicyInput) (any, error) {
	a, err := c.LoadOwned("apps", in.App, "owner", "App")
	if err != nil {
		return nil, err
	}
	if a.GetBool("developer_private") && !isBuilder(c.Auth) {
		return nil, Forbidden("Only developer accounts can manage custom apps.")
	}
	now := agentStateOf(c.App).clock()
	if in.Enabled {
		if err = requireBackupFunds(c.App, a.GetString("owner")); err != nil {
			return nil, err
		}
		if err = backupSupported(c.App, a); err != nil {
			return nil, err
		}
		expr := in.CronExpr
		tz := in.Timezone
		var nextAt int64
		if expr == "" {
			nextAt = now.Add(24 * time.Hour).Unix()
			utc := time.Unix(nextAt, 0).UTC()
			expr = fmt.Sprintf("%d %d * * *", utc.Minute(), utc.Hour())
			if tz == "" {
				tz = "UTC"
			}
		} else {
			expr, tz, nextAt, err = validateCronSpec(c.App, a.GetString("owner"), expr, tz, now)
			if err != nil {
				return nil, err
			}
		}
		p := dbx.Params{"a": a.Id, "o": a.GetString("owner"), "e": expr, "tz": tz, "t": nextAt, "now": now.Unix()}
		if in.CronExpr != "" || in.Timezone != "" {
			err = waitExec(c.App, "INSERT INTO drop_backup_policies(app,next_at) VALUES({:a},{:t}) ON CONFLICT(app) DO UPDATE SET next_at=excluded.next_at", p)
			if err == nil {
				err = waitExec(c.App, `INSERT INTO drop_schedules(id,owner,app,name,kind,cron_expr,timezone,enabled,next_at,created,updated)
					VALUES({:a},{:o},{:a},'backup','backup',{:e},{:tz},1,{:t},{:now},{:now})
					ON CONFLICT(id) DO UPDATE SET cron_expr=excluded.cron_expr,timezone=excluded.timezone,enabled=1,next_at=excluded.next_at,updated=excluded.updated`, p)
			}
		} else {
			err = waitExec(c.App, "INSERT INTO drop_backup_policies(app,next_at) VALUES({:a},{:t}) ON CONFLICT(app) DO NOTHING", p)
			if err == nil {
				err = waitExec(c.App, `INSERT INTO drop_schedules(id,owner,app,name,kind,cron_expr,timezone,enabled,next_at,created,updated)
					VALUES({:a},{:o},{:a},'backup','backup',{:e},{:tz},1,{:t},{:now},{:now})
					ON CONFLICT(id) DO UPDATE SET enabled=1,updated=excluded.updated`, p)
			}
		}
	} else {
		p := dbx.Params{"a": a.Id}
		err = waitExec(c.App, "DELETE FROM drop_backup_policies WHERE app={:a}", p)
		if err == nil {
			err = waitExec(c.App, "DELETE FROM drop_schedules WHERE app={:a} AND kind='backup'", p)
		}
		if err == nil {
			err = waitExec(c.App, "UPDATE drop_backup_jobs SET state='failed' WHERE target={:a} AND kind='capture' AND state='pending'", p)
		}
		if err == nil {
			err = waitExec(c.App, "UPDATE drop_backups SET state='failed' WHERE app={:a} AND state='pending'", p)
		}
	}
	c.Event(Event{App: a.Id, Detail: map[string]any{"enabled": in.Enabled, "cron_expr": in.CronExpr, "timezone": in.Timezone}})
	out := *in
	out.App = a.Id
	return &out, err
}

func backupCreate(c *Ctx, in *dropapi.BackupAppInput) (any, error) {
	a, err := c.LoadOwned("apps", in.App, "owner", "App")
	if err != nil {
		return nil, err
	}
	if a.GetBool("developer_private") && !isBuilder(c.Auth) {
		return nil, Forbidden("Only developer accounts can manage custom apps.")
	}
	result, err := queueCapture(c.App, a)
	c.Event(Event{App: a.Id})
	return result, err
}

func queueCapture(app core.App, a *core.Record) (map[string]string, error) {
	if err := backupSupported(app, a); err != nil {
		return nil, err
	}
	var digest string
	if target := a.GetString("official_target"); target != "" {
		digest = a.GetString("official_installed")
		if digest == "" || digest != target {
			return nil, Conflict("app_updating", "Wait for the current release to become healthy.")
		}
	} else {
		_, d, err := appRuntimeManifest(app, a)
		if err != nil {
			return nil, err
		}
		digest = d
	}
	if err := requireBackupFunds(app, a.GetString("owner")); err != nil {
		return nil, err
	}
	product := a.GetString("official_product")
	if product == "" {
		if m, _, merr := appRuntimeManifest(app, a); merr == nil {
			product = m.App
		}
	}
	id := core.GenerateDefaultRandomId()
	err := waitExec(app, `INSERT INTO drop_backups(id,owner,app,source_app,name,release_sha,multiplier,state,created,product,origin)
		VALUES({:b},{:o},{:a},{:s},{:n},{:r},{:m},'pending',unixepoch(),{:p},'capture')`, dbx.Params{"b": id, "o": a.GetString("owner"), "a": a.Id, "s": a.GetString("nib_app_id"), "n": a.GetString("name"), "r": digest, "m": max(1, a.GetInt("memory_mib")/256), "p": product})
	if err != nil {
		return nil, err
	}
	return queueBackupJob(app, a, id, "capture")
}

func queueBackupJob(app core.App, a *core.Record, backup, kind string) (map[string]string, error) {
	p, err := placementOf(app, a.Id)
	if err != nil {
		return nil, err
	}
	if p == nil || moving(p) || a.GetString("desired_state") == "stopped" {
		return nil, Conflict("backup_app_unavailable", "This app must have an active placement.")
	}
	job := core.GenerateDefaultRandomId()
	r, err := app.DB().NewQuery(`INSERT INTO drop_backup_jobs(id,backup_id,kind,target,node,instance_id,state,created)
	VALUES({:j},{:b},{:k},{:a},{:n},{:d},'pending',unixepoch()) ON CONFLICT DO NOTHING`).Bind(dbx.Params{"j": job, "b": backup, "k": kind, "a": a.Id, "n": p.GetString("node"), "d": deploymentID(a)}).Execute()
	if err != nil {
		return nil, err
	}
	rows, err := r.RowsAffected()
	if err != nil {
		return nil, err
	}
	if rows == 0 {
		return nil, Conflict("backup_busy", "Another backup operation is in progress.")
	}
	if err := bumpNodeJobSeq(app, p.GetString("node")); err != nil {
		return nil, err
	}
	return map[string]string{"backup": backup, "job": job, "app": a.Id, "hostname": a.GetString("hostname")}, nil
}

func backupRestore(c *Ctx, in *dropapi.BackupRestoreInput) (any, error) {
	if (in.SameApp == "") == (in.NewName == "") {
		return nil, Invalid("backup", "Provide the original slug for replacement or the name for a new app.")
	}
	var b backupRow
	err := c.App.DB().NewQuery(`SELECT id,app,name,release_sha,multiplier,state,sha256,bytes,product,origin
		FROM drop_backups WHERE id={:b} AND owner={:o} AND state='ready' AND created > unixepoch()-604800`).
		Bind(dbx.Params{"b": in.Backup, "o": c.Auth.Id}).One(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, NotFound("Backup")
	}
	if err != nil {
		return nil, err
	}
	return applyBackupRestore(c, b, in.SameApp, in.TargetApp, in.NewName, in.Multiplier)
}

func resolveBackupProduct(app core.App, b backupRow) string {
	if b.Product != "" {
		return b.Product
	}
	if b.App != "" {
		if src, err := app.FindRecordById("apps", b.App); err == nil {
			if p := src.GetString("official_product"); p != "" {
				return p
			}
			if m, _, err := appRuntimeManifest(app, src); err == nil && m.App != "" {
				return m.App
			}
		}
	}
	if b.Release != "" {
		if m, err := approvedManifest(app, b.Release); err == nil && m.App != "" {
			return m.App
		}
	}
	return ""
}

func autoBackupMultiplier(minMult int, archiveBytes int64) int {
	m := max(1, minMult)
	if archiveBytes > 0 {
		// Leave ~2x disk headroom on the 2 GiB-per-multiplier volume for unpacked SQLite + WAL + attachments.
		const diskPerUnit = int64(2048) * appspec.MiB
		needed := int((archiveBytes*2 + diskPerUnit - 1) / diskPerUnit)
		if needed > m {
			m = needed
		}
	}
	if m > 8 {
		m = 8
	}
	return m
}

func applyBackupRestore(c *Ctx, b backupRow, sameApp, targetApp, newName string, multiplier *int) (any, error) {
	if multiplier != nil {
		if !isBuilder(c.Auth) {
			return nil, Forbidden("Only developer accounts can choose an explicit app size.")
		}
		if !slices.Contains(resourceMultipliers, *multiplier) {
			return nil, Invalid("multiplier", "Choose a resource multiplier from 1 to 8.")
		}
	}
	product := resolveBackupProduct(c.App, b)
	if product == "" {
		return nil, Conflict("backup_product_unknown", "This backup's product could not be determined.")
	}
	target := b.App
	if newName != "" {
		mult := autoBackupMultiplier(max(1, b.Multiplier), b.Bytes)
		if multiplier != nil {
			mult = *multiplier
		}
		install := &dropapi.CatalogInstall{Product: product, Name: newName}
		if b.Origin != "external" && b.Release != "" {
			// Prefer the latest active release for forward-compatible restores, falling
			// back to the captured release if no current release is active.
			if _, err := selectedCatalogRelease(c.App, &dropapi.CatalogInstall{Product: product}); err != nil {
				install.SHA256 = b.Release
				install.AllowArchived = true
			}
		}
		out, err := installCatalogApp(c, install, &mult)
		if err != nil {
			return nil, err
		}
		target = out.(dropapi.AppResult).App.ID
	} else if targetApp != "" {
		target = targetApp
	} else if target == "" && sameApp != "" {
		target = sameApp
	}
	a, err := c.LoadOwned("apps", target, "owner", "App")
	if err != nil {
		return nil, err
	}
	if a.GetBool("developer_private") && !isBuilder(c.Auth) {
		return nil, Forbidden("Only developer accounts can manage custom apps.")
	}
	if a.GetBool("archived") || a.GetBool("deleting") {
		return nil, Conflict("app_archived", "Restore into an active app.")
	}
	if pendingDiskRequest(a) {
		return nil, resizeBusy()
	}
	if newName == "" {
		if err := allowCreditDeployment(c.App, a.GetString("owner")); err != nil {
			return nil, err
		}
	}
	if sameApp != "" && a.GetString("slug") != sameApp {
		return nil, Invalid("same_app", "Enter the target app slug to confirm replacement.")
	}
	if err = backupSupported(c.App, a); err != nil {
		return nil, err
	}
	m, currentDigest, merr := appRuntimeManifest(c.App, a)
	if merr != nil {
		return nil, Conflict("backup_release_mismatch", "Restore into an app with a compatible product release.")
	}
	targetProduct := a.GetString("official_product")
	if targetProduct == "" {
		targetProduct = m.App
	}
	if targetProduct != "" && product != "" && targetProduct != product {
		return nil, Conflict("backup_release_mismatch", "This backup belongs to a different product and cannot be restored into this app.")
	}
	if targetProduct == "" && b.Release != "" && currentDigest != b.Release {
		return nil, Conflict("backup_release_mismatch", "Restore into a new app with the matching release.")
	}
	if newName == "" && b.Bytes > 0 {
		// Require ~2x archive headroom on the target volume for staging and unpacked data.
		needMiB := max(int64(1), (b.Bytes*2+appspec.MiB-1)/appspec.MiB)
		if diskMiB := int64(a.GetInt("disk_mib")); diskMiB > 0 && diskMiB < needMiB {
			return nil, Conflict(
				"backup_disk_too_small",
				fmt.Sprintf("This backup needs at least %d MiB of disk, but this app has %d MiB. Resize the app first or restore into a new app.", needMiB, diskMiB),
			)
		}
	}
	c.Event(Event{App: a.Id, Detail: map[string]any{"backup": b.ID, "origin": b.Origin}})
	return queueBackupJob(c.App, a, b.ID, "restore")
}

func backupJobCancel(c *Ctx, in *dropapi.BackupJobCancelInput) (any, error) {
	if in.Job == "" {
		return nil, Invalid("job", "Choose a restore job to cancel.")
	}
	var row struct {
		Target string `db:"target"`
		Owner  string `db:"owner"`
		Kind   string `db:"kind"`
		State  string `db:"state"`
	}
	err := c.App.DB().NewQuery(`SELECT j.target,b.owner,j.kind,j.state
		FROM drop_backup_jobs j JOIN drop_backups b ON b.id=j.backup_id
		WHERE j.id={:j}`).Bind(dbx.Params{"j": in.Job}).One(&row)
	if errors.Is(err, sql.ErrNoRows) || (!c.Admin && row.Owner != c.Auth.Id) {
		return nil, NotFound("Backup job")
	}
	if err != nil {
		return nil, err
	}
	if row.Kind != "restore" || row.State != "pending" {
		return nil, Conflict("backup_job_not_cancellable", "Only a pending restore can be cancelled.")
	}
	if err := waitExec(c.App, "UPDATE drop_backup_jobs SET state='failed',error='cancelled' WHERE id={:j} AND state='pending'", dbx.Params{"j": in.Job}); err != nil {
		return nil, err
	}
	eventApp, err := existingEventApp(c.App, row.Target)
	if err != nil {
		return nil, err
	}
	c.Event(Event{App: eventApp, Detail: map[string]any{"job": in.Job}})
	return map[string]any{"job": in.Job, "app": row.Target, "state": "failed"}, nil
}

func backupDelete(c *Ctx, in *dropapi.BackupDeleteInput) (any, error) {
	if in.Backup == "" {
		return nil, Invalid("backup", "Choose a backup to delete.")
	}
	if servicesOf(c.App).Backups == nil {
		return nil, ServiceUnavailable("backups_unavailable", "Backup storage is unavailable.")
	}
	var b struct {
		App   string `db:"app"`
		Name  string `db:"name"`
		State string `db:"state"`
	}
	p := dbx.Params{"b": in.Backup, "o": c.Auth.Id}
	err := c.App.DB().NewQuery("SELECT app,name,state FROM drop_backups WHERE id={:b} AND owner={:o} AND state!='expiring'").Bind(p).One(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, NotFound("Backup")
	}
	if err != nil {
		return nil, err
	}
	if b.State == "pending" {
		return nil, Conflict("backup_busy", "Wait for this backup to finish before deleting it.")
	}
	var pendingJobs int
	if err := c.App.DB().NewQuery("SELECT COUNT(*) FROM drop_backup_jobs WHERE backup_id={:b} AND state='pending'").Bind(p).Row(&pendingJobs); err != nil {
		return nil, err
	}
	if pendingJobs > 0 {
		return nil, Conflict("backup_busy", "Wait for the active restore of this backup to finish before deleting it.")
	}
	if b.State == "ready" {
		if err := billBackup(c.App, in.Backup, agentStateOf(c.App).clock().Unix()); err != nil {
			return nil, err
		}
	}
	r, err := c.App.DB().NewQuery("UPDATE drop_backups SET state='expiring' WHERE id={:b} AND owner={:o} AND state IN ('uploading','ready','failed')").Bind(p).Execute()
	if err != nil {
		return nil, err
	}
	changed, err := r.RowsAffected()
	if err != nil {
		return nil, err
	}
	if changed == 0 {
		return nil, NotFound("Backup")
	}
	if err := waitExec(c.App, "DELETE FROM drop_backup_download_links WHERE backup_id={:b}", p); err != nil {
		return nil, err
	}
	eventApp, err := existingEventApp(c.App, b.App)
	if err != nil {
		return nil, err
	}
	c.Event(Event{App: eventApp, Detail: map[string]any{"backup": in.Backup, "name": b.Name}})
	c.deleteBackup = &backupPurgeTarget{ID: in.Backup, Owner: c.Auth.Id}
	c.AnswerAfterReplica()
	return map[string]any{"deleted": in.Backup}, nil
}

func backupDownloadLink(c *Ctx, in *dropapi.BackupDownloadLinkInput) (any, error) {
	id := strings.TrimSpace(in.Backup)
	if !recordID.MatchString(id) {
		return nil, Invalid("backup", "Provide a valid backup ID.")
	}
	services := servicesOf(c.App)
	store := services.Backups
	if store == nil {
		return nil, ServiceUnavailable("backups_unavailable", "Backup storage is unavailable.")
	}
	var row struct {
		App     string `db:"app"`
		State   string `db:"state"`
		Bytes   int64  `db:"bytes"`
		SHA256  string `db:"sha256"`
		Created int64  `db:"created"`
	}
	err := c.App.DB().NewQuery(`SELECT app,state,bytes,sha256,created FROM drop_backups
		WHERE id={:id} AND owner={:owner} AND state!='expiring'`).
		Bind(dbx.Params{"id": id, "owner": c.Auth.Id}).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, NotFound("Backup")
	}
	if err != nil {
		return nil, err
	}
	if row.State != "ready" {
		return nil, Conflict("backup_not_ready", "Only ready backups can be downloaded.")
	}
	now := agentStateOf(c.App).clock()
	if row.Created <= now.Unix()-604800 {
		return nil, NotFound("Backup")
	}
	filename := "backup-" + id + ".zip"
	expires := now.Add(presignOwnerTTL).UTC()
	expiresAt := expires.Format(time.RFC3339)

	var downloadURL string
	var headers map[string]string
	if !services.LocalBackupPresignOnly {
		if presigner, ok := store.(awsx.BackupPresigner); ok {
			signed, err := presigner.PresignBackupGet(c.Request.Context(), backupKey(c.Auth.Id, id), filename, presignOwnerTTL)
			if err == nil {
				downloadURL = signed.URL
				headers = signed.Headers
			} else if !errors.Is(err, awsx.ErrPresignUnsupported) {
				return nil, err
			}
		}
	}
	if downloadURL == "" {
		if err := waitExec(c.App, "DELETE FROM drop_backup_download_links WHERE expires_at <= {:now}", dbx.Params{"now": now.Unix()}); err != nil {
			return nil, err
		}
		token := security.RandomString(dropapi.UploadTokenLength)
		if err := waitExec(c.App, `INSERT INTO drop_backup_download_links(token_hash,backup_id,owner,account_key,expires_at)
			VALUES({:h},{:b},{:o},{:k},{:e})`,
			dbx.Params{
				"h": tokenHash(token),
				"b": id,
				"o": c.Auth.Id,
				"k": tokenHash(c.Auth.TokenKey()),
				"e": expires.Unix(),
			}); err != nil {
			return nil, err
		}
		downloadURL = c.publicURL() + dropapi.BackupDownloadLinkRoutePrefix + token
		c.AnswerAfterReplica()
	}

	eventApp, err := existingEventApp(c.App, row.App)
	if err != nil {
		return nil, err
	}
	// Never log or persist the signed URL or download token in audit events.
	c.Event(Event{
		App: eventApp,
		Detail: map[string]any{
			"backup":     id,
			"app":        row.App,
			"bytes":      row.Bytes,
			"expires_at": expiresAt,
		},
	})

	return dropapi.BackupDownloadLinkResult{
		Backup:    id,
		URL:       downloadURL,
		Method:    http.MethodGet,
		Headers:   headers,
		Filename:  filename,
		Bytes:     row.Bytes,
		SHA256:    row.SHA256,
		ExpiresAt: expiresAt,
		Example:   backupDownloadExample(downloadURL, filename, headers),
	}, nil
}

func backupDownloadExample(downloadURL, filename string, headers map[string]string) string {
	var b strings.Builder
	b.WriteString("curl -fsSL")
	if len(headers) > 0 {
		keys := make([]string, 0, len(headers))
		for k := range headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString(" -H '")
			b.WriteString(strings.ReplaceAll(k+": "+headers[k], "'", `'\''`))
			b.WriteByte('\'')
		}
	}
	b.WriteString(" '")
	b.WriteString(strings.ReplaceAll(downloadURL, "'", `'\''`))
	b.WriteString("' -o '")
	b.WriteString(strings.ReplaceAll(filename, "'", `'\''`))
	b.WriteByte('\'')
	return b.String()
}

func finishBackupPurge(ctx context.Context, app core.App, target backupPurgeTarget) {
	store := servicesOf(app).Backups
	if store == nil {
		return
	}
	purgeCtx, cancel := context.WithTimeout(ctx, secretStoreTimeout)
	defer cancel()
	if err := store.PurgeBackup(purgeCtx, backupKey(target.Owner, target.ID)); err != nil {
		app.Logger().Warn("Drop backup purge deferred", "backup", target.ID, "error", err)
		return
	}
	if err := waitExec(app, "DELETE FROM drop_backups WHERE id={:b} AND state='expiring'", dbx.Params{"b": target.ID}); err != nil {
		app.Logger().Warn("Drop backup row cleanup deferred", "backup", target.ID, "error", err)
	}
}
