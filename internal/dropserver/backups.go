package dropserver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func init() {
	register("backup.list", backupList)
	register("backup.configure", backupConfigure)
	register("backup.create", backupCreate)
	register("backup.restore", backupRestore)
	register("backup.delete", backupDelete)
}

type backupPurgeTarget struct {
	ID, Owner string
}

type backupInfo struct {
	ReadyAt  int64   `db:"ready_at" json:"ready_at,omitempty"`
	Rate     float64 `db:"-" json:"microcredits_per_gib_month,omitempty"`
	Markup   int64   `db:"markup" json:"-"`
	Exchange int64   `db:"exchange" json:"-"`
	Price    int64   `db:"price" json:"-"`

	ID      string `db:"id" json:"id"`
	App     string `db:"app" json:"app"`
	Name    string `db:"name" json:"name"`
	State   string `db:"state" json:"state"`
	Created int64  `db:"created" json:"created"`
	SHA256  string `db:"sha256" json:"sha256,omitempty"`
	Bytes   int64  `db:"bytes" json:"bytes"`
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
	if err := c.App.DB().NewQuery(`SELECT b.id,b.app,b.name,b.state,b.created,b.sha256,b.bytes,COALESCE(m.ready_at,0) AS ready_at,
      COALESCE(m.markup,0) AS markup, COALESCE(m.exchange,0) AS exchange, COALESCE(m.price,0) AS price
      FROM drop_backups b LEFT JOIN drop_backup_meter m ON m.backup=b.id WHERE b.owner={:o} AND b.state!='expiring' ORDER BY b.created DESC,b.id DESC LIMIT 500`).Bind(p).All(&backups); err != nil {
		return nil, err
	}
	for i := range backups {
		b := &backups[i]
		if b.Price > 0 {
			b.Rate = backupMonthlyRate(dropapi.CreditSettings{MarkupPPM: b.Markup, EURPerUSDPPM: b.Exchange, EuroMicrosPerCredit: b.Price})
		}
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
		MaxBytes int64  `json:"max_bytes"`
	}
	eligible := []eligibleApp{}
	if servicesOf(c.App).Backups != nil {
		apps, err := c.App.FindRecordsByFilter("apps", "owner = {:o} && archived = false && deleting = false", "name", 500, 0, p)
		if err != nil {
			return nil, err
		}
		for _, a := range apps {
			if backupSupported(c.App, a) == nil {
				eligible = append(eligible, eligibleApp{ID: a.Id, Name: a.GetString("name"), Slug: a.GetString("slug"), MaxBytes: appMaxBackupBytes(a)})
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
	return map[string]any{"pricing": pricing, "eligible_apps": eligible, "backups": backups, "policies": policies, "jobs": jobs}, nil
}

func backupSupported(app core.App, a *core.Record) error {
	if servicesOf(app).Backups == nil {
		return Conflict("backups_unavailable", "Backup storage is unavailable.")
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
	return in, err
}

func backupCreate(c *Ctx, in *dropapi.BackupAppInput) (any, error) {
	a, err := c.LoadOwned("apps", in.App, "owner", "App")
	if err != nil {
		return nil, err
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
	var enabled int
	if err := app.DB().NewQuery("SELECT COUNT(*) FROM drop_backup_policies WHERE app={:a}").Bind(dbx.Params{"a": a.Id}).Row(&enabled); err != nil {
		return nil, err
	}
	if enabled == 0 {
		return nil, Conflict("backups_disabled", "Enable backups for this app first.")
	}
	if err := requireBackupFunds(app, a.GetString("owner")); err != nil {
		return nil, err
	}
	id := core.GenerateDefaultRandomId()
	err := waitExec(app, `INSERT INTO drop_backups(id,owner,app,source_app,name,release_sha,multiplier,state,created)
		VALUES({:b},{:o},{:a},{:s},{:n},{:r},{:m},'pending',unixepoch())`, dbx.Params{"b": id, "o": a.GetString("owner"), "a": a.Id, "s": a.GetString("nib_app_id"), "n": a.GetString("name"), "r": digest, "m": max(1, a.GetInt("memory_mib")/256)})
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
	_ = bumpNodeJobSeq(app, p.GetString("node"))
	return map[string]string{"backup": backup, "job": job, "app": a.Id}, nil
}

func backupRestore(c *Ctx, in *dropapi.BackupRestoreInput) (any, error) {
	if (in.SameApp == "") == (in.NewName == "") {
		return nil, Invalid("backup", "Provide the original slug for replacement or the name for a new app.")
	}
	var b struct {
		App        string `db:"app"`
		Release    string `db:"release_sha"`
		Multiplier int    `db:"multiplier"`
	}
	err := c.App.DB().NewQuery("SELECT app,release_sha,multiplier FROM drop_backups WHERE id={:b} AND owner={:o} AND state='ready' AND created > unixepoch()-604800").Bind(dbx.Params{"b": in.Backup, "o": c.Auth.Id}).One(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, NotFound("Backup")
	}
	if err != nil {
		return nil, err
	}
	target := b.App
	if in.NewName != "" {
		product := "crew"
		if src, serr := c.App.FindRecordById("apps", b.App); serr == nil && src.GetString("official_product") != "" {
			product = src.GetString("official_product")
		} else if m, merr := approvedManifest(c.App, b.Release); merr == nil && m.App != "" {
			product = m.App
		}
		out, err := catalogInstall(c, &dropapi.CatalogInstall{Product: product, SHA256: b.Release, Name: in.NewName, Multiplier: &b.Multiplier, AllowArchived: true})
		if err != nil {
			return nil, err
		}
		target = out.(dropapi.AppResult).App.ID
	}
	a, err := c.LoadOwned("apps", target, "owner", "App")
	if err != nil {
		return nil, err
	}
	if in.SameApp != "" && a.GetString("slug") != in.SameApp {
		return nil, Invalid("same_app", "Enter the original app slug to confirm replacement.")
	}
	if err = backupSupported(c.App, a); err != nil {
		return nil, err
	}
	_, currentDigest, merr := appRuntimeManifest(c.App, a)
	if merr != nil || currentDigest != b.Release {
		return nil, Conflict("backup_release_mismatch", "Restore into a new app with the matching release.")
	}
	c.Event(Event{App: a.Id, Detail: map[string]any{"backup": in.Backup}})
	return queueBackupJob(c.App, a, in.Backup, "restore")
}

func backupDelete(c *Ctx, in *dropapi.BackupDeleteInput) (any, error) {
	if in.Backup == "" {
		return nil, Invalid("backup", "Choose a backup to delete.")
	}
	if servicesOf(c.App).Backups == nil {
		return nil, Conflict("backups_unavailable", "Backup storage is unavailable.")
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
	r, err := c.App.DB().NewQuery("UPDATE drop_backups SET state='expiring' WHERE id={:b} AND owner={:o} AND state IN ('ready','failed')").Bind(p).Execute()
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
	eventApp := ""
	if b.App != "" {
		if _, err := c.App.FindRecordById("apps", b.App); err == nil {
			eventApp = b.App
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	c.Event(Event{App: eventApp, Detail: map[string]any{"backup": in.Backup, "name": b.Name}})
	c.deleteBackup = &backupPurgeTarget{ID: in.Backup, Owner: c.Auth.Id}
	c.AnswerAfterReplica()
	return map[string]any{"deleted": in.Backup}, nil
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
