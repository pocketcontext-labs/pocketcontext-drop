// Package nodescheduler persists validated cron webhook schedules on a Drop
// node and executes them autonomously against NibRunner's local guest-control
// socket, independently of control-plane availability.
package nodescheduler

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/cronsched"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const (
	dbFilename         = "scheduler.db"
	maxPendingReceipts = 2000
	minLocalInterval   = time.Minute
)

// SyncApp describes one placed app's desired cron schedule state during
// reconcile.
type SyncApp struct {
	AppID        string
	DeploymentID string
	Active       bool
	Handoff      int64
	Schedules    []dropapi.DesiredSchedule
}

// DueRun is one schedule occurrence ready for local dispatch.
type DueRun struct {
	ScheduleID   string
	AppID        string
	DeploymentID string
	JobName      string
	ParamsJSON   string
	TimeoutSec   int
	ScheduledAt  int64
}

// Store is the durable SQLite state of a node's local cron scheduler
// (<stateDir>/scheduler.db, WAL, synchronous=FULL, mode 0600).
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Open opens or initializes <stateDir>/scheduler.db.
func Open(stateDir string) (*Store, error) {
	if !filepath.IsAbs(stateDir) {
		return nil, errors.New("scheduler state directory must be absolute")
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(stateDir, dbFilename)
	u := url.URL{
		Scheme:   "file",
		Path:     path,
		RawQuery: "_busy_timeout=5000&_journal_mode=WAL&_synchronous=FULL&_txlock=immediate",
	}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: time.Now}
	if err := s.initialize(); err != nil {
		db.Close()
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	return s, nil
}

func (s *Store) initialize() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS schedules (
	id TEXT PRIMARY KEY,
	app_id TEXT NOT NULL,
	deployment_id TEXT NOT NULL,
	name TEXT NOT NULL,
	cron_expr TEXT NOT NULL,
	timezone TEXT NOT NULL,
	job_name TEXT NOT NULL,
	params_json TEXT NOT NULL,
	timeout_sec INTEGER NOT NULL,
	next_at INTEGER NOT NULL,
	active INTEGER NOT NULL DEFAULT 1,
	handoff INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS schedules_due ON schedules(active, handoff, next_at);
CREATE TABLE IF NOT EXISTS cron_receipts (
	id TEXT PRIMARY KEY,
	schedule_id TEXT NOT NULL,
	app_id TEXT NOT NULL,
	deployment_id TEXT NOT NULL,
	job_name TEXT NOT NULL,
	scheduled_at INTEGER NOT NULL,
	finished_at INTEGER NOT NULL,
	success INTEGER NOT NULL,
	status_code INTEGER NOT NULL,
	duration_ms INTEGER NOT NULL,
	error TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS cron_receipts_created ON cron_receipts(created_at, id);
`)
	return err
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error { return s.db.Close() }

// ValidateSchedule checks every field of a desired cron schedule as untrusted
// control-plane input before persisting or executing it on the node.
func ValidateSchedule(in dropapi.DesiredSchedule, now time.Time) (dropapi.DesiredSchedule, *cronsched.Schedule, *time.Location, error) {
	if !appspec.RecordIDPattern.MatchString(in.ID) {
		return dropapi.DesiredSchedule{}, nil, nil, errors.New("invalid schedule id")
	}
	name := strings.TrimSpace(in.Name)
	if !appspec.ScheduleNamePattern.MatchString(name) {
		return dropapi.DesiredSchedule{}, nil, nil, errors.New("invalid schedule name")
	}
	jobName := strings.TrimSpace(in.JobName)
	if !appspec.ScheduleNamePattern.MatchString(jobName) {
		return dropapi.DesiredSchedule{}, nil, nil, errors.New("invalid job name")
	}
	expr := strings.TrimSpace(in.CronExpr)
	sched, err := cronsched.Parse(expr)
	if err != nil {
		return dropapi.DesiredSchedule{}, nil, nil, fmt.Errorf("invalid cron expression: %w", err)
	}
	tz := strings.TrimSpace(in.Timezone)
	if tz == "" {
		tz = "UTC"
	}
	loc, err := cronsched.LoadTimezone(tz)
	if err != nil {
		return dropapi.DesiredSchedule{}, nil, nil, fmt.Errorf("invalid timezone: %w", err)
	}
	gap, err := sched.MinInterval(now, loc)
	if err != nil || gap < minLocalInterval {
		return dropapi.DesiredSchedule{}, nil, nil, errors.New("schedule interval below minimum")
	}
	params := strings.TrimSpace(in.ParamsJSON)
	if params == "" {
		params = "{}"
	}
	if len(params) > appspec.MaxCronParamsBytes || !json.Valid([]byte(params)) {
		return dropapi.DesiredSchedule{}, nil, nil, errors.New("invalid params json")
	}
	to := in.TimeoutSec
	if to < 1 || to > appspec.MaxCronTimeoutSec {
		return dropapi.DesiredSchedule{}, nil, nil, errors.New("timeout out of range")
	}
	return dropapi.DesiredSchedule{
		ID:         in.ID,
		Name:       name,
		CronExpr:   expr,
		Timezone:   tz,
		JobName:    jobName,
		ParamsJSON: params,
		TimeoutSec: to,
	}, sched, loc, nil
}

// Sync atomically reconciles the node's persisted schedule set against the
// latest desired document. Apps listed in keepApps retain their previously
// synced schedules unchanged. Invalid schedules for one app are rejected
// without disturbing other apps.
func (s *Store) Sync(apps []SyncApp, keepApps []string, now time.Time) (map[string]string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	type prevRow struct {
		appID    string
		cronExpr string
		timezone string
		nextAt   int64
		active   int
		handoff  int64
	}
	existing := map[string]prevRow{}
	rows, err := tx.Query("SELECT id,app_id,cron_expr,timezone,next_at,active,handoff FROM schedules")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var r prevRow
		if err := rows.Scan(&id, &r.appID, &r.cronExpr, &r.timezone, &r.nextAt, &r.active, &r.handoff); err != nil {
			rows.Close()
			return nil, err
		}
		existing[id] = r
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	keepSet := map[string]bool{}
	for _, id := range keepApps {
		keepSet[id] = true
	}

	desiredIDs := map[string]bool{}
	rejected := map[string]string{}

	globalSeenID := map[string]string{}
	for _, app := range apps {
		if !appspec.AppIDPattern.MatchString(app.AppID) || !appspec.DeploymentIDOK(app.AppID, app.DeploymentID) {
			continue
		}
		if keepSet[app.AppID] {
			continue
		}
		if len(app.Schedules) > appspec.MaxSchedulesPerApp {
			rejected[app.AppID] = "too many schedules"
			keepSet[app.AppID] = true
			continue
		}
		type prepared struct {
			s      dropapi.DesiredSchedule
			nextAt int64
		}
		var valid []prepared
		var appErr string
		seenID := map[string]bool{}
		for _, raw := range app.Schedules {
			if seenID[raw.ID] {
				appErr = "duplicate schedule id"
				break
			}
			if owner, dup := globalSeenID[raw.ID]; dup && owner != app.AppID {
				appErr = "schedule id belongs to another app"
				break
			}
			if prev, ok := existing[raw.ID]; ok && prev.appID != app.AppID {
				appErr = "schedule id belongs to another app"
				break
			}
			seenID[raw.ID] = true
			clean, parsed, loc, verr := ValidateSchedule(raw, now)
			if verr != nil {
				appErr = verr.Error()
				break
			}
			var nextAt int64
			if prev, ok := existing[clean.ID]; ok && prev.appID == app.AppID && prev.cronExpr == clean.CronExpr && prev.timezone == clean.Timezone && prev.active == 1 && prev.handoff == 0 && app.Active && app.Handoff == 0 && prev.nextAt > 0 {
				nextAt = prev.nextAt
			} else {
				next, nerr := parsed.NextAfter(now, loc)
				if nerr != nil {
					appErr = nerr.Error()
					break
				}
				nextAt = next.Unix()
			}
			valid = append(valid, prepared{s: clean, nextAt: nextAt})
		}
		if appErr != "" {
			rejected[app.AppID] = appErr
			keepSet[app.AppID] = true
			continue
		}
		activeInt := 0
		if app.Active && app.Handoff == 0 {
			activeInt = 1
		}
		for _, item := range valid {
			globalSeenID[item.s.ID] = app.AppID
			desiredIDs[item.s.ID] = true
			if _, err := tx.Exec(`INSERT INTO schedules(id,app_id,deployment_id,name,cron_expr,timezone,job_name,params_json,timeout_sec,next_at,active,handoff)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
	deployment_id=excluded.deployment_id,
	name=excluded.name,
	cron_expr=excluded.cron_expr,
	timezone=excluded.timezone,
	job_name=excluded.job_name,
	params_json=excluded.params_json,
	timeout_sec=excluded.timeout_sec,
	next_at=excluded.next_at,
	active=excluded.active,
	handoff=excluded.handoff
WHERE schedules.app_id = excluded.app_id`,
				item.s.ID, app.AppID, app.DeploymentID, item.s.Name, item.s.CronExpr, item.s.Timezone,
				item.s.JobName, item.s.ParamsJSON, item.s.TimeoutSec, item.nextAt, activeInt, app.Handoff); err != nil {
				return nil, err
			}
		}
	}

	for id, prev := range existing {
		if desiredIDs[id] || keepSet[prev.appID] {
			continue
		}
		if _, err := tx.Exec("DELETE FROM schedules WHERE id=?", id); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return rejected, nil
}

// NextDueTime returns the earliest next_at Unix timestamp among active,
// non-handoff schedules.
func (s *Store) NextDueTime() (int64, bool, error) {
	var next sql.NullInt64
	if err := s.db.QueryRow("SELECT MIN(next_at) FROM schedules WHERE active=1 AND handoff=0").Scan(&next); err != nil {
		return 0, false, err
	}
	if !next.Valid {
		return 0, false, nil
	}
	return next.Int64, true, nil
}

// TakeDue selects schedules due at or before now, advances each schedule's
// next_at durably (coalescing missed runs so outages never cause a storm), and
// returns the runs to dispatch.
func (s *Store) TakeDue(now time.Time) ([]DueRun, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	nowUnix := now.Unix()
	rows, err := tx.Query(`SELECT id,app_id,deployment_id,cron_expr,timezone,job_name,params_json,timeout_sec,next_at
FROM schedules WHERE active=1 AND handoff=0 AND next_at<=? ORDER BY next_at,id LIMIT 64`, nowUnix)
	if err != nil {
		return nil, err
	}
	type rawRow struct {
		run      DueRun
		cronExpr string
		timezone string
	}
	var due []rawRow
	for rows.Next() {
		var r rawRow
		if err := rows.Scan(&r.run.ScheduleID, &r.run.AppID, &r.run.DeploymentID, &r.cronExpr, &r.timezone,
			&r.run.JobName, &r.run.ParamsJSON, &r.run.TimeoutSec, &r.run.ScheduledAt); err != nil {
			rows.Close()
			return nil, err
		}
		due = append(due, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	if len(due) == 0 {
		return nil, nil
	}

	out := make([]DueRun, 0, len(due))
	for _, r := range due {
		sched, err := cronsched.Parse(r.cronExpr)
		if err != nil {
			continue
		}
		loc, err := cronsched.LoadTimezone(r.timezone)
		if err != nil {
			loc = time.UTC
		}
		next, err := sched.NextAfter(now, loc)
		if err != nil {
			continue
		}
		if _, err := tx.Exec("UPDATE schedules SET next_at=? WHERE id=?", next.Unix(), r.run.ScheduleID); err != nil {
			return nil, err
		}
		out = append(out, r.run)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// SaveReceipt persists one completed cron run receipt for asynchronous
// control-plane reporting, enforcing a bounded queue cap.
func (s *Store) SaveReceipt(r dropapi.CronReceipt) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	successInt := 0
	if r.Success {
		successInt = 1
	}
	created := r.FinishedAt
	if created <= 0 {
		created = s.now().Unix()
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO cron_receipts
(id,schedule_id,app_id,deployment_id,job_name,scheduled_at,finished_at,success,status_code,duration_ms,error,created_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.ScheduleID, r.AppID, r.DeploymentID, r.JobName,
		r.ScheduledAt, r.FinishedAt, successInt, r.StatusCode, r.DurationMs, r.Error, created); err != nil {
		return err
	}
	// Keep at most maxPendingReceipts newest rows so an extended outage cannot
	// grow local disk usage without bound.
	if _, err := tx.Exec(`DELETE FROM cron_receipts WHERE id IN (
		SELECT id FROM cron_receipts ORDER BY created_at DESC, id DESC LIMIT -1 OFFSET ?
	)`, maxPendingReceipts); err != nil {
		return err
	}
	return tx.Commit()
}

// PendingReceipts returns up to limit oldest unacknowledged cron receipts.
func (s *Store) PendingReceipts(limit int) ([]dropapi.CronReceipt, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT id,schedule_id,app_id,deployment_id,job_name,scheduled_at,finished_at,success,status_code,duration_ms,error
FROM cron_receipts ORDER BY created_at ASC, id ASC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []dropapi.CronReceipt
	for rows.Next() {
		var r dropapi.CronReceipt
		var okInt int
		if err := rows.Scan(&r.ID, &r.ScheduleID, &r.AppID, &r.DeploymentID, &r.JobName,
			&r.ScheduledAt, &r.FinishedAt, &okInt, &r.StatusCode, &r.DurationMs, &r.Error); err != nil {
			return nil, err
		}
		r.Success = okInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// AckReceipts removes receipts acknowledged by the control plane.
func (s *Store) AckReceipts(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.Exec("DELETE FROM cron_receipts WHERE id=?", id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ScheduleCount returns the number of locally persisted schedules (for logs/tests).
func (s *Store) ScheduleCount() (int, error) {
	var n int
	err := s.db.QueryRow("SELECT COUNT(*) FROM schedules WHERE active=1 AND handoff=0").Scan(&n)
	return n, err
}

// GenerateRunID produces a 15-character lowercase alphanumeric run ID matching
// appspec.RecordIDPattern.
func GenerateRunID() (string, error) {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	var buf [15]byte
	var raw [32]byte
	i := 0
	for i < len(buf) {
		if _, err := rand.Read(raw[:]); err != nil {
			return "", err
		}
		for _, b := range raw {
			// 36 * 7 = 252 -> rejection sample avoids modulo bias.
			if b >= 252 {
				continue
			}
			buf[i] = alphabet[b%36]
			i++
			if i == len(buf) {
				break
			}
		}
	}
	return string(buf[:]), nil
}
