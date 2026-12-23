package dropserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/cronsched"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

var scheduleNamePattern = appspec.ScheduleNamePattern

func init() {
	register("schedule.list", scheduleList)
	register("schedule.create", scheduleCreate)
	register("schedule.update", scheduleUpdate)
	register("schedule.delete", scheduleDelete)
	register("schedule.run", scheduleRun)
}

type scheduleInfo struct {
	ID         string  `db:"id" json:"id"`
	App        string  `db:"app" json:"app"`
	Name       string  `db:"name" json:"name"`
	Kind       string  `db:"kind" json:"kind"`
	CronExpr   string  `db:"cron_expr" json:"cron_expr"`
	Timezone   string  `db:"timezone" json:"timezone"`
	JobName    string  `db:"job_name" json:"job"`
	ParamsJSON string  `db:"params_json" json:"-"`
	Params     any     `db:"-" json:"params,omitempty"`
	TimeoutSec int     `db:"timeout_sec" json:"timeout_sec"`
	Enabled    bool    `db:"enabled" json:"enabled"`
	NextAt     int64   `db:"next_at" json:"next_at"`
	NextRuns   []int64 `db:"-" json:"next_runs,omitempty"`
	LastRunAt  int64   `db:"last_run_at" json:"last_run_at,omitempty"`
	LastStatus string  `db:"last_status" json:"last_status,omitempty"`
	LastError  string  `db:"last_error" json:"last_error,omitempty"`
}

type cronRunInfo struct {
	ID          string `db:"id" json:"id"`
	ScheduleID  string `db:"schedule_id" json:"schedule"`
	App         string `db:"app" json:"app"`
	Trigger     string `db:"trigger_kind" json:"trigger"`
	JobName     string `db:"job_name" json:"job"`
	ScheduledAt int64  `db:"scheduled_at" json:"scheduled_at"`
	State       string `db:"state" json:"state"`
	StatusCode  int    `db:"status_code" json:"status_code,omitempty"`
	DurationMs  int64  `db:"duration_ms" json:"duration_ms,omitempty"`
	Error       string `db:"error" json:"error,omitempty"`
	Created     int64  `db:"created" json:"created"`
	FinishedAt  int64  `db:"finished_at" json:"finished_at,omitempty"`
}

// bumpNodeJobSeq increments nodes.job_seq so subscribed agents receive an
// immediate PocketBase SSE wakeup without altering desired_seq.
func bumpNodeJobSeq(app core.App, nodeID string) error {
	node, err := app.FindRecordById("nodes", nodeID)
	if err != nil {
		return err
	}
	next := node.GetInt("job_seq") + 1
	if next > 999999999 {
		next = 1
	}
	node.Set("job_seq", next)
	return app.Save(node)
}

func cronSupported(app core.App, a *core.Record) error {
	if a.GetBool("archived") || a.GetBool("deleting") {
		return Conflict("schedules_unsupported", "Choose an active app that supports cron webhooks.")
	}
	m, _, err := appRuntimeManifest(app, a)
	if err != nil || m.HookPort == 0 || !slices.Contains(m.Optional, "cron_webhook_v1") {
		return Conflict("schedules_unsupported", "This app release does not declare cron_webhook_v1.")
	}
	return nil
}

func accountHasFunds(app core.App, owner string) bool {
	state, err := balanceOf(app, owner)
	return err == nil && !state.Blocked
}

func validateCronSpec(app core.App, owner, expr, tz string, now time.Time) (string, string, int64, error) {
	expr = strings.TrimSpace(expr)
	sched, err := cronsched.Parse(expr)
	if err != nil {
		return "", "", 0, Invalid("cron_expr", err.Error())
	}
	tz = strings.TrimSpace(tz)
	if tz == "" {
		tz = "UTC"
	}
	loc, err := cronsched.LoadTimezone(tz)
	if err != nil {
		return "", "", 0, Invalid("timezone", "Provide a valid IANA timezone name such as UTC or Europe/Rome.")
	}
	minGap := time.Duration(dropapi.MinCronIntervalDefault) * time.Second
	if accountHasFunds(app, owner) {
		minGap = time.Duration(dropapi.MinCronIntervalFunded) * time.Second
	}
	gotGap, err := sched.MinInterval(now, loc)
	if err != nil {
		return "", "", 0, Invalid("cron_expr", "This schedule has no upcoming runs.")
	}
	if gotGap < minGap {
		return "", "", 0, Invalid("cron_expr", "Minimum interval between runs is "+minGap.String()+".")
	}
	next, err := sched.NextAfter(now, loc)
	if err != nil {
		return "", "", 0, Invalid("cron_expr", "This schedule has no upcoming runs.")
	}
	return expr, tz, next.Unix(), nil
}

func encodeCronParams(params map[string]any) (string, error) {
	if len(params) == 0 {
		return "{}", nil
	}
	raw, err := json.Marshal(params)
	if err != nil || len(raw) > dropapi.MaxCronParamsBytes {
		return "", Invalid("params", "Schedule parameters must encode to at most 4 KiB of JSON.")
	}
	return string(raw), nil
}

func scheduleList(c *Ctx, in *dropapi.ScheduleListInput) (any, error) {
	p := dbx.Params{"o": c.Auth.Id}
	appFilter := ""
	if in != nil && in.App != "" {
		a, err := c.LoadOwned("apps", in.App, "owner", "App")
		if err != nil {
			return nil, err
		}
		p["a"] = a.Id
		appFilter = " AND s.app={:a}"
	}
	schedules := []scheduleInfo{}
	if err := c.App.DB().NewQuery(`SELECT s.id,s.app,s.name,s.kind,s.cron_expr,s.timezone,s.job_name,s.params_json,s.timeout_sec,s.enabled,s.next_at,s.last_run_at,s.last_status,s.last_error
		FROM drop_schedules s JOIN apps a ON a.id=s.app WHERE s.owner={:o} AND s.kind='cron'` + appFilter + ` ORDER BY s.name,s.id LIMIT 200`).Bind(p).All(&schedules); err != nil {
		return nil, err
	}
	now := agentStateOf(c.App).clock()
	for i := range schedules {
		if schedules[i].ParamsJSON != "" && schedules[i].ParamsJSON != "{}" {
			var parsed map[string]any
			if json.Unmarshal([]byte(schedules[i].ParamsJSON), &parsed) == nil {
				schedules[i].Params = parsed
			}
		}
		if sched, err := cronsched.Parse(schedules[i].CronExpr); err == nil {
			if loc, err := cronsched.LoadTimezone(schedules[i].Timezone); err == nil {
				if nexts, err := sched.NextN(now, loc, 3); err == nil {
					ts := make([]int64, len(nexts))
					for j, t := range nexts {
						ts[j] = t.Unix()
					}
					schedules[i].NextRuns = ts
				}
			}
		}
	}
	runs := []cronRunInfo{}
	runFilter := ""
	if appFilter != "" {
		runFilter = " AND j.app={:a}"
	}
	if err := c.App.DB().NewQuery(`SELECT j.id,j.schedule_id,j.app,j.trigger_kind,j.job_name,j.scheduled_at,j.state,j.status_code,j.duration_ms,j.error,j.created,j.finished_at
		FROM drop_cron_jobs j WHERE j.owner={:o}` + runFilter + ` ORDER BY j.created DESC,j.id DESC LIMIT 100`).Bind(p).All(&runs); err != nil {
		return nil, err
	}
	type eligibleApp struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Slug string `json:"slug"`
	}
	eligible := []eligibleApp{}
	apps, err := c.App.FindRecordsByFilter("apps", "owner = {:o} && archived = false && deleting = false", "name", 500, 0, dbx.Params{"o": c.Auth.Id})
	if err != nil {
		return nil, err
	}
	for _, a := range apps {
		if cronSupported(c.App, a) == nil {
			eligible = append(eligible, eligibleApp{ID: a.Id, Name: a.GetString("name"), Slug: a.GetString("slug")})
		}
	}
	return map[string]any{"eligible_apps": eligible, "schedules": schedules, "runs": runs}, nil
}

func scheduleCreate(c *Ctx, in *dropapi.ScheduleCreateInput) (any, error) {
	a, err := c.LoadOwned("apps", in.App, "owner", "App")
	if err != nil {
		return nil, err
	}
	if a.GetBool("developer_private") && !isDeveloper(c.Auth) {
		return nil, Forbidden("Only developer accounts can manage custom apps.")
	}
	if err := cronSupported(c.App, a); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(in.Name)
	if !scheduleNamePattern.MatchString(name) {
		return nil, Invalid("name", "Schedule names must be 1-64 ASCII letters, digits, '.', '_' or '-'.")
	}
	jobName := strings.TrimSpace(in.Job)
	if jobName == "" {
		jobName = name
	}
	if !scheduleNamePattern.MatchString(jobName) {
		return nil, Invalid("job", "Job name must be 1-64 ASCII letters, digits, '.', '_' or '-'.")
	}
	var count int
	if err := c.App.DB().NewQuery("SELECT COUNT(*) FROM drop_schedules WHERE app={:a} AND kind='cron'").Bind(dbx.Params{"a": a.Id}).Row(&count); err != nil {
		return nil, err
	}
	if count >= dropapi.MaxSchedulesPerApp {
		return nil, Conflict("schedule_limit", "This app has reached the maximum of 10 cron schedules.")
	}
	now := agentStateOf(c.App).clock()
	expr, tz, nextAt, err := validateCronSpec(c.App, a.GetString("owner"), in.CronExpr, in.Timezone, now)
	if err != nil {
		return nil, err
	}
	paramsJSON, err := encodeCronParams(in.Params)
	if err != nil {
		return nil, err
	}
	timeoutSec := in.TimeoutSec
	if timeoutSec == 0 {
		timeoutSec = dropapi.DefaultCronTimeoutSec
	}
	if timeoutSec < 1 || timeoutSec > dropapi.MaxCronTimeoutSec {
		return nil, Invalid("timeout_sec", "Timeout must be between 1 and 300 seconds.")
	}
	enabled := 1
	if in.Enabled != nil && !*in.Enabled {
		enabled = 0
	}
	id := core.GenerateDefaultRandomId()
	r, err := c.App.DB().NewQuery(`INSERT INTO drop_schedules(id,owner,app,name,kind,cron_expr,timezone,job_name,params_json,timeout_sec,enabled,next_at,created,updated)
		VALUES({:id},{:o},{:a},{:n},'cron',{:e},{:tz},{:j},{:p},{:to},{:en},{:next},{:now},{:now}) ON CONFLICT DO NOTHING`).
		Bind(dbx.Params{"id": id, "o": a.GetString("owner"), "a": a.Id, "n": name, "e": expr, "tz": tz, "j": jobName, "p": paramsJSON, "to": timeoutSec, "en": enabled, "next": nextAt, "now": now.Unix()}).Execute()
	if err != nil {
		return nil, err
	}
	if rows, _ := r.RowsAffected(); rows == 0 {
		return nil, Conflict("schedule_exists", "A schedule with this name already exists on this app.")
	}
	c.Event(Event{App: a.Id, Detail: map[string]any{"schedule": id, "name": name, "cron_expr": expr, "timezone": tz}})
	return map[string]any{"id": id, "app": a.Id, "name": name, "cron_expr": expr, "timezone": tz, "job": jobName, "timeout_sec": timeoutSec, "enabled": enabled == 1, "next_at": nextAt}, nil
}

func scheduleUpdate(c *Ctx, in *dropapi.ScheduleUpdateInput) (any, error) {
	if in.Schedule == "" {
		return nil, Invalid("schedule", "Choose a schedule to update.")
	}
	var cur struct {
		ID         string `db:"id"`
		Owner      string `db:"owner"`
		App        string `db:"app"`
		Name       string `db:"name"`
		CronExpr   string `db:"cron_expr"`
		Timezone   string `db:"timezone"`
		JobName    string `db:"job_name"`
		ParamsJSON string `db:"params_json"`
		TimeoutSec int    `db:"timeout_sec"`
		Enabled    int    `db:"enabled"`
		NextAt     int64  `db:"next_at"`
	}
	err := c.App.DB().NewQuery("SELECT id,owner,app,name,cron_expr,timezone,job_name,params_json,timeout_sec,enabled,next_at FROM drop_schedules WHERE id={:id} AND owner={:o} AND kind='cron'").
		Bind(dbx.Params{"id": in.Schedule, "o": c.Auth.Id}).One(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, NotFound("Schedule")
	}
	if err != nil {
		return nil, err
	}
	if a, aerr := c.LoadOwned("apps", cur.App, "owner", "App"); aerr == nil && a.GetBool("developer_private") && !isDeveloper(c.Auth) {
		return nil, Forbidden("Only developer accounts can manage custom apps.")
	}
	now := agentStateOf(c.App).clock()
	expr, tz := cur.CronExpr, cur.Timezone
	nextAt := cur.NextAt
	recalc := false
	if in.CronExpr != "" {
		expr = in.CronExpr
		recalc = true
	}
	if in.Timezone != "" {
		tz = in.Timezone
		recalc = true
	}
	enabled := cur.Enabled
	if in.Enabled != nil {
		if *in.Enabled {
			if cur.Enabled == 0 {
				recalc = true
			}
			enabled = 1
		} else {
			enabled = 0
		}
	}
	if recalc {
		var verr error
		expr, tz, nextAt, verr = validateCronSpec(c.App, cur.Owner, expr, tz, now)
		if verr != nil {
			return nil, verr
		}
	}
	jobName := cur.JobName
	if in.Job != "" {
		jobName = strings.TrimSpace(in.Job)
		if !scheduleNamePattern.MatchString(jobName) {
			return nil, Invalid("job", "Job name must be 1-64 ASCII letters, digits, '.', '_' or '-'.")
		}
	}
	paramsJSON := cur.ParamsJSON
	if in.Params != nil {
		var perr error
		paramsJSON, perr = encodeCronParams(in.Params)
		if perr != nil {
			return nil, perr
		}
	}
	timeoutSec := cur.TimeoutSec
	if in.TimeoutSec != nil {
		if *in.TimeoutSec < 1 || *in.TimeoutSec > dropapi.MaxCronTimeoutSec {
			return nil, Invalid("timeout_sec", "Timeout must be between 1 and 300 seconds.")
		}
		timeoutSec = *in.TimeoutSec
	}
	if err := waitExec(c.App, `UPDATE drop_schedules SET cron_expr={:e},timezone={:tz},job_name={:j},params_json={:p},timeout_sec={:to},enabled={:en},next_at={:next},updated={:now}
		WHERE id={:id}`, dbx.Params{"id": cur.ID, "e": expr, "tz": tz, "j": jobName, "p": paramsJSON, "to": timeoutSec, "en": enabled, "next": nextAt, "now": now.Unix()}); err != nil {
		return nil, err
	}
	c.Event(Event{App: cur.App, Detail: map[string]any{"schedule": cur.ID, "enabled": enabled == 1, "cron_expr": expr, "timezone": tz}})
	return map[string]any{"id": cur.ID, "app": cur.App, "cron_expr": expr, "timezone": tz, "job": jobName, "timeout_sec": timeoutSec, "enabled": enabled == 1, "next_at": nextAt}, nil
}

func scheduleDelete(c *Ctx, in *dropapi.ScheduleDeleteInput) (any, error) {
	if in.Schedule == "" {
		return nil, Invalid("schedule", "Choose a schedule to delete.")
	}
	var appID, name string
	err := c.App.DB().NewQuery("SELECT app,name FROM drop_schedules WHERE id={:id} AND owner={:o} AND kind='cron'").
		Bind(dbx.Params{"id": in.Schedule, "o": c.Auth.Id}).Row(&appID, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, NotFound("Schedule")
	}
	if err != nil {
		return nil, err
	}
	if a, aerr := c.LoadOwned("apps", appID, "owner", "App"); aerr == nil && a.GetBool("developer_private") && !isDeveloper(c.Auth) {
		return nil, Forbidden("Only developer accounts can manage custom apps.")
	}
	if err := waitExec(c.App, "DELETE FROM drop_schedules WHERE id={:id} AND owner={:o} AND kind='cron'", dbx.Params{"id": in.Schedule, "o": c.Auth.Id}); err != nil {
		return nil, err
	}
	c.Event(Event{App: appID, Detail: map[string]any{"schedule": in.Schedule, "name": name}})
	return map[string]any{"deleted": in.Schedule}, nil
}

func scheduleRun(c *Ctx, in *dropapi.ScheduleRunInput) (any, error) {
	if in.Schedule == "" {
		return nil, Invalid("schedule", "Choose a schedule to run.")
	}
	var s struct {
		ID         string `db:"id"`
		Owner      string `db:"owner"`
		App        string `db:"app"`
		JobName    string `db:"job_name"`
		ParamsJSON string `db:"params_json"`
		TimeoutSec int    `db:"timeout_sec"`
	}
	err := c.App.DB().NewQuery("SELECT id,owner,app,job_name,params_json,timeout_sec FROM drop_schedules WHERE id={:id} AND owner={:o} AND kind='cron'").
		Bind(dbx.Params{"id": in.Schedule, "o": c.Auth.Id}).One(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, NotFound("Schedule")
	}
	if err != nil {
		return nil, err
	}
	a, err := c.LoadOwned("apps", s.App, "owner", "App")
	if err != nil {
		return nil, err
	}
	if a.GetBool("developer_private") && !isDeveloper(c.Auth) {
		return nil, Forbidden("Only developer accounts can manage custom apps.")
	}
	if err := cronSupported(c.App, a); err != nil {
		return nil, err
	}
	now := agentStateOf(c.App).clock()
	jobID, err := queueCronJob(c.App, a, s.ID, s.JobName, s.ParamsJSON, s.TimeoutSec, "manual", now.Unix())
	if err != nil {
		return nil, err
	}
	c.Event(Event{App: a.Id, Detail: map[string]any{"schedule": s.ID, "job": jobID, "trigger": "manual"}})
	return map[string]any{"schedule": s.ID, "job": jobID, "app": a.Id}, nil
}

func queueCronJob(app core.App, a *core.Record, scheduleID, jobName, paramsJSON string, timeoutSec int, trigger string, scheduledAt int64) (string, error) {
	p, err := placementOf(app, a.Id)
	if err != nil {
		return "", err
	}
	if p == nil || moving(p) || a.GetString("desired_state") == "stopped" {
		return "", Conflict("schedule_app_unavailable", "This app must have an active placement.")
	}
	var held int
	if err := app.DB().NewQuery("SELECT COUNT(*) FROM drop_credit_holds WHERE app={:a}").Bind(dbx.Params{"a": a.Id}).Row(&held); err != nil {
		return "", err
	}
	if held > 0 {
		return "", Conflict("credit_hold", "This app is paused due to a credit hold.")
	}
	var blocked int
	if err := app.DB().NewQuery("SELECT COALESCE(blocked, 0) FROM drop_credit_accounts WHERE owner={:o}").Bind(dbx.Params{"o": a.GetString("owner")}).Row(&blocked); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if blocked != 0 {
		return "", Conflict("credit_hold", "This account is blocked due to insufficient credits.")
	}
	jobID := core.GenerateDefaultRandomId()
	r, err := app.DB().NewQuery(`INSERT INTO drop_cron_jobs(id,schedule_id,owner,app,node,instance_id,trigger_kind,job_name,params_json,timeout_sec,scheduled_at,state,created)
		VALUES({:j},{:s},{:o},{:a},{:n},{:d},{:t},{:jn},{:p},{:to},{:sa},'pending',unixepoch()) ON CONFLICT DO NOTHING`).
		Bind(dbx.Params{"j": jobID, "s": scheduleID, "o": a.GetString("owner"), "a": a.Id, "n": p.GetString("node"), "d": deploymentID(a), "t": trigger, "jn": jobName, "p": paramsJSON, "to": timeoutSec, "sa": scheduledAt}).Execute()
	if err != nil {
		return "", err
	}
	rows, err := r.RowsAffected()
	if err != nil {
		return "", err
	}
	if rows == 0 {
		return "", Conflict("schedule_busy", "A run for this schedule is already in progress.")
	}
	_ = bumpNodeJobSeq(app, p.GetString("node"))
	return jobID, nil
}

func runScheduleMaintenance(ctx context.Context, app core.App) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		if err := maintainSchedules(ctx, app, agentStateOf(app).clock()); err != nil && ctx.Err() == nil {
			app.Logger().Error("Schedule maintenance failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func maintainSchedules(ctx context.Context, app core.App, now time.Time) error {
	if ctx.Err() != nil {
		return nil
	}
	// Expire stale pending cron jobs (> 10 minutes or target stopped/moved/redeployed).
	p := dbx.Params{"now": now.Unix(), "expiry": now.Add(-10 * time.Minute).Unix()}
	if err := waitExec(app, `UPDATE drop_cron_jobs SET state='failed',error='target_unavailable',finished_at={:now}
		WHERE state='pending' AND (created < {:expiry} OR NOT EXISTS(
			SELECT 1 FROM apps a JOIN placements p ON p.app=a.id
			WHERE a.id=drop_cron_jobs.app AND p.node=drop_cron_jobs.node AND NOT a.deleting AND NOT a.archived
			AND a.desired_state!='stopped' AND drop_cron_jobs.instance_id=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER)))`, p); err != nil {
		return err
	}
	// Prune old completed/failed runs beyond 7 days.
	if err := waitExec(app, "DELETE FROM drop_cron_jobs WHERE state!='pending' AND created<{:cut}", dbx.Params{"cut": now.Add(-7 * 24 * time.Hour).Unix()}); err != nil {
		return err
	}
	if err := maintainInboxJobs(app, now); err != nil {
		return err
	}
	type dueRow struct {
		ID         string `db:"id"`
		App        string `db:"app"`
		CronExpr   string `db:"cron_expr"`
		Timezone   string `db:"timezone"`
		JobName    string `db:"job_name"`
		ParamsJSON string `db:"params_json"`
		TimeoutSec int    `db:"timeout_sec"`
		NextAt     int64  `db:"next_at"`
	}
	var due []dueRow
	if err := app.DB().NewQuery(`SELECT s.id,s.app,s.cron_expr,s.timezone,s.job_name,s.params_json,s.timeout_sec,s.next_at
		FROM drop_schedules s JOIN apps a ON a.id=s.app JOIN users u ON u.id=a.owner
		WHERE s.kind='cron' AND s.enabled=1 AND s.next_at<={:now}
		AND NOT u.suspended AND NOT a.archived AND NOT a.deleting AND a.desired_state!='stopped'
		AND NOT EXISTS(
			SELECT 1 FROM placements p JOIN nodes n ON n.id=p.node
			WHERE p.app=s.app AND n.state!='disabled'
			AND json_extract(n.versions,'$.nodeScheduler')=1
		)
		ORDER BY s.next_at LIMIT 64`).Bind(p).All(&due); err != nil {
		return err
	}
	for _, row := range due {
		sched, err := cronsched.Parse(row.CronExpr)
		if err != nil {
			continue
		}
		loc, err := cronsched.LoadTimezone(row.Timezone)
		if err != nil {
			loc = time.UTC
		}
		next, err := sched.NextAfter(now, loc)
		if err != nil {
			continue
		}
		_ = app.RunInTransaction(func(tx core.App) error {
			r, err := tx.DB().NewQuery("UPDATE drop_schedules SET next_at={:next},updated={:now} WHERE id={:id} AND enabled=1 AND next_at<={:now}").
				Bind(dbx.Params{"id": row.ID, "next": next.Unix(), "now": now.Unix()}).Execute()
			if err != nil {
				return err
			}
			if changed, _ := r.RowsAffected(); changed == 0 {
				return nil
			}
			a, err := tx.FindRecordById("apps", row.App)
			if err != nil {
				return nil
			}
			if err := cronSupported(tx, a); err != nil {
				return nil
			}
			_, qerr := queueCronJob(tx, a, row.ID, row.JobName, row.ParamsJSON, row.TimeoutSec, "scheduled", row.NextAt)
			if qerr != nil {
				// Keep next_at advanced (coalesce missed runs, never storm).
				return nil
			}
			return nil
		})
	}
	return nil
}

// MaintainSchedulesForTest runs one schedule maintenance pass in unit tests.
func MaintainSchedulesForTest(ctx context.Context, app core.App, now time.Time) error {
	return maintainSchedules(ctx, app, now)
}

// desiredSchedulesForApp loads the enabled cron webhook schedules for an active
// app to embed in drop.desired/v1 when its node advertises NodeSchedulerCapability.
func desiredSchedulesForApp(app core.App, a *core.Record) ([]dropapi.DesiredSchedule, error) {
	if err := cronSupported(app, a); err != nil {
		return nil, nil
	}
	owner, err := app.FindRecordById("users", a.GetString("owner"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if owner.GetBool("suspended") {
		return nil, nil
	}
	var held int
	if err := app.DB().NewQuery("SELECT COUNT(*) FROM drop_credit_holds WHERE app={:a}").Bind(dbx.Params{"a": a.Id}).Row(&held); err != nil {
		return nil, err
	}
	if held > 0 {
		return nil, nil
	}
	var blocked int
	if err := app.DB().NewQuery("SELECT COALESCE(blocked, 0) FROM drop_credit_accounts WHERE owner={:o}").Bind(dbx.Params{"o": a.GetString("owner")}).Row(&blocked); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if blocked != 0 {
		return nil, nil
	}
	var rows []struct {
		ID         string `db:"id"`
		Name       string `db:"name"`
		CronExpr   string `db:"cron_expr"`
		Timezone   string `db:"timezone"`
		JobName    string `db:"job_name"`
		ParamsJSON string `db:"params_json"`
		TimeoutSec int    `db:"timeout_sec"`
	}
	if err := app.DB().NewQuery(`SELECT id,name,cron_expr,timezone,job_name,params_json,timeout_sec
		FROM drop_schedules WHERE app={:a} AND kind='cron' AND enabled=1
		ORDER BY id LIMIT 10`).Bind(dbx.Params{"a": a.Id}).All(&rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	out := make([]dropapi.DesiredSchedule, 0, len(rows))
	for _, r := range rows {
		tz := strings.TrimSpace(r.Timezone)
		if tz == "" {
			tz = "UTC"
		}
		params := strings.TrimSpace(r.ParamsJSON)
		if params == "" || !json.Valid([]byte(params)) {
			params = "{}"
		}
		to := r.TimeoutSec
		if to < 1 || to > dropapi.MaxCronTimeoutSec {
			to = dropapi.DefaultCronTimeoutSec
		}
		out = append(out, dropapi.DesiredSchedule{
			ID:         r.ID,
			Name:       r.Name,
			CronExpr:   strings.TrimSpace(r.CronExpr),
			Timezone:   tz,
			JobName:    r.JobName,
			ParamsJSON: params,
			TimeoutSec: to,
		})
	}
	return out, nil
}

func checkCronReceipts(rs []dropapi.CronReceipt) error {
	if len(rs) > dropapi.MaxReportCronReceipts {
		return reportInvalid("cronReceipts", "Too many cron receipts.")
	}
	seen := make(map[string]bool, len(rs))
	for i := range rs {
		c := &rs[i]
		field := "cronReceipts[" + strconv.Itoa(i) + "]"
		if !appspec.RecordIDPattern.MatchString(c.ID) || seen[c.ID] {
			return reportInvalid(field+".id", "Each cron receipt requires a unique 15-character ID.")
		}
		seen[c.ID] = true
		if !appspec.RecordIDPattern.MatchString(c.ScheduleID) {
			return reportInvalid(field+".scheduleId", "Invalid schedule ID.")
		}
		if !appspec.AppIDPattern.MatchString(c.AppID) {
			return reportInvalid(field+".appId", "Invalid app ID.")
		}
		if !appspec.DeploymentIDOK(c.AppID, c.DeploymentID) {
			return reportInvalid(field+".deploymentId", "Invalid deployment ID.")
		}
		if !appspec.ScheduleNamePattern.MatchString(c.JobName) {
			return reportInvalid(field+".jobName", "Invalid job name.")
		}
		if c.ScheduledAt <= 0 || c.FinishedAt <= 0 {
			return reportInvalid(field+".finishedAt", "Cron receipt timestamps must be positive Unix seconds.")
		}
		if c.StatusCode < 0 || c.StatusCode > 999 {
			return reportInvalid(field+".statusCode", "Invalid HTTP status code.")
		}
		if c.DurationMs < 0 || c.DurationMs > int64(dropapi.MaxCronTimeoutSec+120)*1000 {
			return reportInvalid(field+".durationMs", "Cron duration is out of range.")
		}
		c.Error = sanitizeJobError(c.Error)
	}
	return nil
}

// reconcileCronReceipts validates and idempotently records completed
// node-scheduled cron webhook runs. A node may only submit receipts for apps
// currently placed on it or that it previously reported running.
func reconcileCronReceipts(tx core.App, nodeID string, rs []dropapi.CronReceipt, now time.Time) ([]string, error) {
	if len(rs) == 0 {
		return nil, nil
	}
	accepted := make([]string, 0, len(rs))
	nowUnix := now.Unix()
	maxFuture := nowUnix + 300
	for _, c := range rs {
		if c.FinishedAt > maxFuture || c.ScheduledAt > maxFuture {
			return nil, Invalid("cronReceipts", "Cron receipt timestamp is in the future.")
		}
		var row struct {
			Owner      string `db:"owner"`
			App        string `db:"app"`
			CronExpr   string `db:"cron_expr"`
			Timezone   string `db:"timezone"`
			ParamsJSON string `db:"params_json"`
			TimeoutSec int    `db:"timeout_sec"`
			PlacedNode string `db:"placed_node"`
			HadReport  int    `db:"had_report"`
		}
		err := tx.DB().NewQuery(`SELECT s.owner,s.app,s.cron_expr,s.timezone,s.params_json,s.timeout_sec,
			COALESCE(p.node,'') AS placed_node,
			EXISTS(SELECT 1 FROM node_reports nr WHERE nr.app=s.app AND nr.node={:node}) AS had_report
			FROM drop_schedules s JOIN apps a ON a.id=s.app
			LEFT JOIN placements p ON p.app=a.id
			WHERE s.id={:sid} AND s.kind='cron' AND a.nib_app_id={:nib}`).
			Bind(dbx.Params{"sid": c.ScheduleID, "nib": c.AppID, "node": nodeID}).One(&row)
		if errors.Is(err, sql.ErrNoRows) {
			// Check whether this app belongs to another node (never authorize
			// a foreign node to probe or clear schedules it never owned).
			var foreign int
			if qerr := tx.DB().NewQuery(`SELECT EXISTS(
				SELECT 1 FROM apps a LEFT JOIN placements p ON p.app=a.id
				WHERE a.nib_app_id={:nib}
				AND COALESCE(p.node,'')!={:node}
				AND NOT EXISTS(SELECT 1 FROM node_reports nr WHERE nr.app=a.id AND nr.node={:node})
			)`).Bind(dbx.Params{"nib": c.AppID, "node": nodeID}).Row(&foreign); qerr != nil {
				return nil, qerr
			}
			if foreign != 0 {
				return nil, Forbidden("Cron receipt does not belong to this node.")
			}
			// Schedule or app was deleted while the node was offline: ack so
			// the node can clear its local receipt queue.
			accepted = append(accepted, c.ID)
			continue
		}
		if err != nil {
			return nil, err
		}
		if row.PlacedNode != nodeID && row.HadReport == 0 {
			return nil, Forbidden("Cron receipt does not belong to this node.")
		}
		state := "failed"
		if c.Success {
			state = "complete"
		}
		reason := c.Error
		if !c.Success && reason == "" {
			reason = "guest_rejected"
		}
		created := c.ScheduledAt
		if created > c.FinishedAt {
			created = c.FinishedAt
		}
		if err := waitExec(tx, `INSERT INTO drop_cron_jobs(id,schedule_id,owner,app,node,instance_id,trigger_kind,job_name,params_json,timeout_sec,scheduled_at,state,status_code,duration_ms,error,created,finished_at)
			VALUES({:id},{:sid},{:o},{:a},{:n},{:dep},'scheduled',{:jn},{:p},{:to},{:sa},{:st},{:sc},{:dur},{:err},{:cr},{:fin})
			ON CONFLICT(id) DO NOTHING`, dbx.Params{
			"id":  c.ID,
			"sid": c.ScheduleID,
			"o":   row.Owner,
			"a":   row.App,
			"n":   nodeID,
			"dep": c.DeploymentID,
			"jn":  c.JobName,
			"p":   row.ParamsJSON,
			"to":  row.TimeoutSec,
			"sa":  c.ScheduledAt,
			"st":  state,
			"sc":  c.StatusCode,
			"dur": c.DurationMs,
			"err": reason,
			"cr":  created,
			"fin": c.FinishedAt,
		}); err != nil {
			return nil, err
		}
		nextAt := nowUnix
		if sched, serr := cronsched.Parse(row.CronExpr); serr == nil {
			loc, lerr := cronsched.LoadTimezone(row.Timezone)
			if lerr != nil {
				loc = time.UTC
			}
			ref := now
			if fin := time.Unix(c.FinishedAt, 0).UTC(); fin.After(ref) {
				ref = fin
			}
			if next, nerr := sched.NextAfter(ref, loc); nerr == nil {
				nextAt = next.Unix()
			}
		}
		if err := waitExec(tx, `UPDATE drop_schedules
			SET last_run_at={:fin},last_status={:st},last_error={:err},next_at=MAX(next_at,{:next}),updated={:now}
			WHERE id={:sid} AND last_run_at<={:fin}`, dbx.Params{
			"fin":  c.FinishedAt,
			"st":   state,
			"err":  reason,
			"next": nextAt,
			"now":  nowUnix,
			"sid":  c.ScheduleID,
		}); err != nil {
			return nil, err
		}
		accepted = append(accepted, c.ID)
	}
	return accepted, nil
}
