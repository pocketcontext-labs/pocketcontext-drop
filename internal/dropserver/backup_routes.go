package dropserver

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"golang.org/x/time/rate"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const (
	presignAgentTTL = 15 * time.Minute
	presignOwnerTTL = 5 * time.Minute
)

const authorizedBackupJobs = `SELECT j.id,j.kind,a.nib_app_id AS app_id,b.source_app,
	CASE WHEN j.kind='restore' THEN a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER) ELSE j.instance_id END AS instance_id,
	j.backup_id,b.sha256,b.bytes,
	CASE WHEN a.disk_mib > 0 AND (CAST(a.disk_mib AS INTEGER) * 1048576) < 5368709120 THEN CAST(a.disk_mib AS INTEGER) * 1048576 ELSE 5368709120 END AS max_bytes
	FROM drop_backup_jobs j JOIN drop_backups b ON b.id=j.backup_id
	JOIN apps a ON a.id=j.target AND a.owner=b.owner
	JOIN placements p ON p.app=a.id AND p.node=j.node JOIN users u ON u.id=a.owner
	WHERE j.node={:node} AND j.state='pending' AND p.moving_to='' AND NOT a.deleting AND NOT a.archived AND NOT u.suspended
	AND a.desired_state!='stopped' AND (j.kind='restore' OR j.instance_id=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER))
	AND NOT EXISTS(SELECT 1 FROM drop_credit_holds h WHERE h.app=a.id)
	AND (j.kind='restore' OR {:metered}=1 OR EXISTS(SELECT 1 FROM drop_credit_accounts
		WHERE drop_credit_accounts.owner=a.owner AND drop_credit_accounts.blocked=0
		AND drop_credit_accounts.balance>-(SELECT overdraft_limit*1000000 FROM drop_credit_settings WHERE id=1)))`

const authorizedCronJobs = `SELECT j.id,a.nib_app_id AS app_id,j.instance_id,j.schedule_id,j.job_name,j.params_json,j.scheduled_at,j.timeout_sec
	FROM drop_cron_jobs j JOIN drop_schedules s ON s.id=j.schedule_id
	JOIN apps a ON a.id=j.app AND a.owner=j.owner
	JOIN placements p ON p.app=a.id AND p.node=j.node JOIN users u ON u.id=a.owner
	WHERE j.node={:node} AND j.state='pending' AND p.moving_to='' AND NOT a.deleting AND NOT a.archived AND NOT u.suspended
	AND a.desired_state!='stopped' AND j.instance_id=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER)
	AND NOT EXISTS(SELECT 1 FROM drop_credit_holds h WHERE h.app=a.id)
	AND NOT EXISTS(SELECT 1 FROM drop_credit_accounts ca WHERE ca.owner=a.owner AND ca.blocked!=0)`

const authorizedInboxJobs = `SELECT j.id,j.kind,a.nib_app_id AS app_id,j.instance_id,j.payload_json
	FROM drop_inbox_jobs j JOIN apps a ON a.id=j.app AND a.owner=j.owner
	JOIN placements p ON p.app=a.id AND p.node=j.node JOIN users u ON u.id=a.owner
	WHERE j.node={:node} AND j.state='pending' AND p.moving_to='' AND NOT a.deleting AND NOT a.archived AND NOT u.suspended
	AND NOT a.admin_suspended AND a.desired_state!='stopped'
	AND j.instance_id=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER)`

func registerBackupRoutes(e *core.ServeEvent) {
	// Unified agent jobs endpoint (cron + presigned backup_capture + presigned backup_restore + action_inbox_v1).
	e.Router.GET(dropapi.AgentJobsRoute, listAgentJobs)
	e.Router.POST(dropapi.AgentJobsRoute+"/{job}/upload-url", issueJobUploadURL).Bind(apis.BodyLimit(4096))
	e.Router.POST(dropapi.AgentJobsRoute+"/{job}/download-url", issueJobDownloadURL).Bind(apis.BodyLimit(1024))
	e.Router.POST(dropapi.AgentJobsRoute+"/{job}/result", finishAgentJob).Bind(apis.BodyLimit(256 << 10))

	// Legacy agent backup-jobs endpoints kept during rolling node upgrades.
	e.Router.GET(dropapi.AgentBackupJobsRoute, func(re *core.RequestEvent) error {
		node, err := agentNode(re, agentStateOf(re.App))
		if err != nil {
			return writeError(re, err)
		}
		jobs := []dropapi.BackupJob{}
		if err := re.App.DB().NewQuery(authorizedBackupJobs + " ORDER BY j.created,j.id LIMIT 32").Bind(dbx.Params{"node": node.Id, "metered": meteredSQLFlag(re.App)}).All(&jobs); err != nil {
			return writeError(re, err)
		}
		if len(jobs) > 0 {
			if err := awaitReplica(re.Request.Context(), re.App, "agent backup jobs"); err != nil {
				return writeError(re, err)
			}
		}
		return re.JSON(200, dropapi.BackupJobsResult{Jobs: jobs})
	})
	archive := dropapi.AgentBackupJobsRoute + "/{job}/archive"
	e.Router.GET(archive, func(re *core.RequestEvent) error {
		job, owner, err := nodeBackupJob(re, re.App)
		if err != nil {
			return writeError(re, err)
		}
		if job.Kind != "restore" {
			return writeError(re, NotFound("Backup"))
		}
		return sendBackupStream(re, owner, job.BackupID, job.Bytes)
	})
	e.Router.PUT(archive, receiveBackup).Bind(apis.BodyLimit(dropapi.MaxLegacyBackupProxyBytes))
	e.Router.POST(dropapi.AgentBackupJobsRoute+"/{job}/result", finishBackupJob).Bind(apis.BodyLimit(4096))

	e.Router.GET(dropapi.BackupDownloadPrefix+"{id}/download", func(re *core.RequestEvent) error {
		if _, err := caller(re); err != nil {
			return writeError(re, err)
		}
		spec, _ := dropapi.Lookup("backup.list")
		c, err := authorizeOp(re.App, re, spec)
		if err != nil {
			return writeError(re, err)
		}
		id := re.Request.PathValue("id")
		var size int64
		err = c.App.DB().NewQuery("SELECT bytes FROM drop_backups WHERE id={:b} AND owner={:o} AND state='ready' AND created > unixepoch()-604800").Bind(dbx.Params{"b": id, "o": c.Auth.Id}).Row(&size)
		if errors.Is(err, sql.ErrNoRows) {
			return writeError(re, NotFound("Backup"))
		}
		if err != nil {
			return writeError(re, err)
		}
		return sendOwnerBackup(re, c.Auth.Id, id, size)
	})

	downloadLimiter := newClientLimiter(rate.Every(10*time.Second), 12)
	e.Router.GET(dropapi.BackupDownloadLinkRoutePrefix+"{token}", func(re *core.RequestEvent) error {
		return serveBackupDownloadLink(re, downloadLimiter)
	}).BindFunc(redactBackupDownloadToken)
}

func redactBackupDownloadToken(re *core.RequestEvent) error {
	err := re.Next()
	redacted := *re.Request.URL
	redacted.Path, redacted.RawPath, redacted.RawQuery = dropapi.BackupDownloadLinkRoutePrefix+"[redacted]", "", ""
	re.Request.URL = &redacted
	return err
}

func downloadLinkInvalid() *dropapi.Error {
	return &dropapi.Error{
		Status:  http.StatusNotFound,
		Code:    "download_link_invalid",
		Message: "This download link does not exist or has expired. Request a new one.",
	}
}

func serveBackupDownloadLink(re *core.RequestEvent, limiter *clientLimiter) error {
	h := re.Response.Header()
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	token := re.Request.PathValue("token")
	if !dropapi.UploadTokenPattern.MatchString(token) {
		return writeError(re, downloadLinkInvalid())
	}
	now := agentStateOf(re.App).clock()
	if !limiter.allow(re.Request.RemoteAddr, now) {
		return rateLimited(re, "Too many download requests from this address. Try again shortly.")
	}
	var link struct {
		BackupID   string `db:"backup_id"`
		Owner      string `db:"owner"`
		AccountKey string `db:"account_key"`
	}
	err := re.App.DB().NewQuery(`SELECT backup_id,owner,account_key FROM drop_backup_download_links
		WHERE token_hash={:h} AND expires_at>{:now}`).
		Bind(dbx.Params{"h": tokenHash(token), "now": now.Unix()}).One(&link)
	if errors.Is(err, sql.ErrNoRows) {
		return writeError(re, downloadLinkInvalid())
	}
	if err != nil {
		return writeError(re, err)
	}
	owner, err := re.App.FindRecordById("users", link.Owner)
	if err != nil || owner.GetBool("suspended") || tokenHash(owner.TokenKey()) != link.AccountKey {
		return writeError(re, downloadLinkInvalid())
	}
	var size int64
	err = re.App.DB().NewQuery(`SELECT bytes FROM drop_backups
		WHERE id={:b} AND owner={:o} AND state='ready' AND created>{:retention}`).
		Bind(dbx.Params{"b": link.BackupID, "o": link.Owner, "retention": now.Unix() - 604800}).Row(&size)
	if errors.Is(err, sql.ErrNoRows) {
		return writeError(re, downloadLinkInvalid())
	}
	if err != nil {
		return writeError(re, err)
	}
	return sendBackupStream(re, link.Owner, link.BackupID, size)
}

func listAgentJobs(re *core.RequestEvent) error {
	node, err := agentNode(re, agentStateOf(re.App))
	if err != nil {
		return writeError(re, err)
	}
	p := dbx.Params{"node": node.Id, "metered": meteredSQLFlag(re.App)}
	bjobs := []dropapi.BackupJob{}
	if err := re.App.DB().NewQuery(authorizedBackupJobs + " ORDER BY j.created,j.id LIMIT 32").Bind(p).All(&bjobs); err != nil {
		return writeError(re, err)
	}
	var cjobs []struct {
		ID          string `db:"id"`
		AppRecordID string `db:"app_record_id"`
		AppID       string `db:"app_id"`
		InstanceID  string `db:"instance_id"`
		ScheduleID  string `db:"schedule_id"`
		JobName     string `db:"job_name"`
		ParamsJSON  string `db:"params_json"`
		ScheduledAt int64  `db:"scheduled_at"`
		TimeoutSec  int    `db:"timeout_sec"`
	}
	if err := re.App.DB().NewQuery(strings.Replace(authorizedCronJobs, "SELECT j.id,", "SELECT j.id,j.app AS app_record_id,", 1) + " ORDER BY j.created,j.id LIMIT 32").Bind(p).All(&cjobs); err != nil {
		return writeError(re, err)
	}
	var ijobs []struct {
		ID          string `db:"id"`
		Kind        string `db:"kind"`
		AppID       string `db:"app_id"`
		InstanceID  string `db:"instance_id"`
		PayloadJSON string `db:"payload_json"`
	}
	if err := re.App.DB().NewQuery(authorizedInboxJobs + " ORDER BY j.created,j.id LIMIT 32").Bind(p).All(&ijobs); err != nil {
		return writeError(re, err)
	}
	jobs := make([]dropapi.AgentJob, 0, len(bjobs)+len(cjobs)+len(ijobs))
	for _, j := range ijobs {
		jobs = append(jobs, dropapi.AgentJob{
			ID:           j.ID,
			Kind:         j.Kind,
			AppID:        j.AppID,
			InstanceID:   j.InstanceID,
			InboxPayload: j.PayloadJSON,
		})
	}
	for _, j := range cjobs {
		syncAfter := false
		if appRec, aerr := re.App.FindRecordById("apps", j.AppRecordID); aerr == nil && actionInboxSupported(re.App, appRec) == nil {
			syncAfter = true
		}
		jobs = append(jobs, dropapi.AgentJob{
			ID:             j.ID,
			Kind:           "cron",
			AppID:          j.AppID,
			InstanceID:     j.InstanceID,
			ScheduleID:     j.ScheduleID,
			JobName:        j.JobName,
			ParamsJSON:     j.ParamsJSON,
			ScheduledAt:    j.ScheduledAt,
			TimeoutSec:     j.TimeoutSec,
			SyncInboxAfter: syncAfter,
		})
	}
	for _, j := range bjobs {
		kind := "backup_capture"
		if j.Kind == "restore" {
			kind = "backup_restore"
		}
		jobs = append(jobs, dropapi.AgentJob{
			ID:         j.ID,
			Kind:       kind,
			AppID:      j.AppID,
			InstanceID: j.InstanceID,
			BackupID:   j.BackupID,
			SourceApp:  j.SourceApp,
			SHA256:     j.SHA256,
			Bytes:      j.Bytes,
			MaxBytes:   j.MaxBytes,
		})
	}
	if len(jobs) > 0 {
		if err := awaitReplica(re.Request.Context(), re.App, "agent jobs"); err != nil {
			return writeError(re, err)
		}
	}
	return re.JSON(200, dropapi.AgentJobsResult{Jobs: jobs})
}

func issueJobUploadURL(re *core.RequestEvent) error {
	job, owner, err := nodeBackupJob(re, re.App)
	if err != nil {
		return writeError(re, err)
	}
	if job.Kind != "capture" {
		return writeError(re, NotFound("Backup operation"))
	}
	store := servicesOf(re.App).Backups
	if store == nil {
		return writeError(re, ServiceUnavailable("backups_unavailable", "Backup storage is unavailable."))
	}
	presigner, ok := store.(awsx.BackupPresigner)
	if !ok {
		return writeError(re, ServiceUnavailable("presign_unavailable", "Direct backup uploads are unavailable."))
	}
	var in dropapi.AgentJobUploadURLInput
	b, err := io.ReadAll(io.LimitReader(re.Request.Body, 4097))
	if err != nil || decodeStrict(b, &in) != nil {
		return writeError(re, Invalid("upload", "Provide bytes and sha256."))
	}
	maxBytes := job.MaxBytes
	if maxBytes <= 0 || maxBytes > dropapi.MaxBackupBytes {
		maxBytes = dropapi.MaxBackupBytes
	}
	if in.Bytes < 1 || in.Bytes > maxBytes || !appspec.SHA256Pattern.MatchString(in.SHA256) {
		return writeError(re, Invalid("upload", "Archive size or SHA-256 is invalid."))
	}
	signed, err := presigner.PresignBackupPut(re.Request.Context(), backupKey(owner, job.BackupID), in.Bytes, in.SHA256, presignAgentTTL)
	if err != nil {
		return writeError(re, err)
	}
	return re.JSON(200, dropapi.AgentJobURLResult{URL: signed.URL, Method: signed.Method, Headers: signed.Headers})
}

func issueJobDownloadURL(re *core.RequestEvent) error {
	job, owner, err := nodeBackupJob(re, re.App)
	if err != nil {
		return writeError(re, err)
	}
	if job.Kind != "restore" {
		return writeError(re, NotFound("Backup operation"))
	}
	store := servicesOf(re.App).Backups
	if store == nil {
		return writeError(re, ServiceUnavailable("backups_unavailable", "Backup storage is unavailable."))
	}
	presigner, ok := store.(awsx.BackupPresigner)
	if !ok {
		return writeError(re, ServiceUnavailable("presign_unavailable", "Direct backup downloads are unavailable."))
	}
	signed, err := presigner.PresignBackupGet(re.Request.Context(), backupKey(owner, job.BackupID), "", presignAgentTTL)
	if err != nil {
		return writeError(re, err)
	}
	return re.JSON(200, dropapi.AgentJobURLResult{URL: signed.URL, Method: signed.Method, Headers: signed.Headers})
}

func sanitizeJobError(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 256 {
		s = s[:256]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

func finishAgentJob(re *core.RequestEvent) error {
	node, err := agentNode(re, agentStateOf(re.App))
	if err != nil {
		return writeError(re, err)
	}
	var in dropapi.AgentJobResult
	b, err := io.ReadAll(io.LimitReader(re.Request.Body, (256<<10)+1))
	if err != nil || decodeStrict(b, &in) != nil {
		return writeError(re, Invalid("result", "Invalid job result."))
	}
	jobID := re.Request.PathValue("job")

	// Try action_inbox_v1 job first.
	var inboxJob struct {
		Kind string `db:"kind"`
		App  string `db:"app"`
	}
	inboxErr := re.App.DB().NewQuery("SELECT kind,app FROM drop_inbox_jobs WHERE id={:id} AND node={:n} AND state='pending'").
		Bind(dbx.Params{"id": jobID, "n": node.Id}).One(&inboxJob)
	if inboxErr == nil {
		var parsedSnap dropapi.InboxSnapshot
		hasSnap := len(in.InboxSnapshot) > 0 && string(in.InboxSnapshot) != "null"
		if hasSnap {
			var serr error
			parsedSnap, serr = validateInboxSnapshot(in.InboxSnapshot)
			if serr != nil {
				return writeError(re, serr)
			}
		}
		if len(in.ActionResult) > 16<<10 {
			return writeError(re, Invalid("action_result", "Action result exceeds size bounds."))
		}
		var inboxNotice *inboxPushNotice
		err = re.App.RunInTransaction(func(tx core.App) error {
			if err := backupNodeStillActive(tx, re.Auth); err != nil {
				return err
			}
			state := "failed"
			if in.Success {
				state = "complete"
			}
			reason := sanitizeJobError(in.Error)
			if !in.Success && reason == "" {
				reason = "guest_rejected"
			}
			now := agentStateOf(tx).clock().Unix()
			r, err := tx.DB().NewQuery(`UPDATE drop_inbox_jobs SET state={:s},status_code={:sc},duration_ms={:d},result_json={:res},error={:e},finished_at={:now}
				WHERE id={:id} AND node={:n} AND state='pending'`).
				Bind(dbx.Params{
					"s":   state,
					"sc":  in.StatusCode,
					"d":   max(int64(0), in.DurationMs),
					"res": string(in.ActionResult),
					"e":   reason,
					"now": now,
					"id":  jobID,
					"n":   node.Id,
				}).Execute()
			if err != nil {
				return err
			}
			if rows, _ := r.RowsAffected(); rows == 0 {
				return NotFound("Inbox job")
			}
			appRec, aerr := tx.FindRecordById("apps", inboxJob.App)
			if aerr != nil {
				return nil
			}
			if hasSnap {
				newItems, rerr := reconcileInboxSnapshot(tx, appRec, parsedSnap, now)
				if rerr != nil {
					return rerr
				}
				if len(newItems) > 0 {
					inboxNotice = &inboxPushNotice{
						Owner:    appRec.GetString("owner"),
						AppID:    appRec.Id,
						AppSlug:  appRec.GetString("slug"),
						AppName:  appRec.GetString("name"),
						NewItems: newItems,
					}
				}
				return nil
			}
			if !in.Success && inboxJob.Kind == "inbox_sync" {
				return recordInboxSyncError(tx, appRec, reason, now)
			}
			return nil
		})
		if err != nil {
			return writeError(re, err)
		}
		if inboxNotice != nil {
			notifyPushInbox(re.App, *inboxNotice)
		}
		notifyInboxJob(jobID)
		return re.NoContent(http.StatusNoContent)
	}
	if !errors.Is(inboxErr, sql.ErrNoRows) {
		return writeError(re, inboxErr)
	}

	// Try cron job next.
	var cronRow struct {
		ScheduleID string `db:"schedule_id"`
		App        string `db:"app"`
	}
	cronErr := re.App.DB().NewQuery("SELECT schedule_id,app FROM drop_cron_jobs WHERE id={:id} AND node={:n} AND state='pending'").
		Bind(dbx.Params{"id": jobID, "n": node.Id}).One(&cronRow)
	if cronErr == nil {
		var parsedSnap dropapi.InboxSnapshot
		hasSnap := len(in.InboxSnapshot) > 0 && string(in.InboxSnapshot) != "null"
		if hasSnap {
			if snap, serr := validateInboxSnapshot(in.InboxSnapshot); serr == nil {
				parsedSnap = snap
			} else {
				hasSnap = false
			}
		}
		var cronInboxNotice *inboxPushNotice
		err = re.App.RunInTransaction(func(tx core.App) error {
			if err := backupNodeStillActive(tx, re.Auth); err != nil {
				return err
			}
			state := "failed"
			if in.Success {
				state = "complete"
			}
			reason := sanitizeJobError(in.Error)
			if !in.Success && reason == "" {
				reason = "guest_rejected"
			}
			now := agentStateOf(tx).clock().Unix()
			r, err := tx.DB().NewQuery(`UPDATE drop_cron_jobs SET state={:s},status_code={:sc},duration_ms={:d},error={:e},finished_at={:now}
				WHERE id={:id} AND node={:n} AND state='pending'`).
				Bind(dbx.Params{"s": state, "sc": in.StatusCode, "d": max(int64(0), in.DurationMs), "e": reason, "now": now, "id": jobID, "n": node.Id}).Execute()
			if err != nil {
				return err
			}
			if rows, _ := r.RowsAffected(); rows == 0 {
				return NotFound("Cron job")
			}
			if err := waitExec(tx, `UPDATE drop_schedules SET last_run_at={:now},last_status={:s},last_error={:e},updated={:now} WHERE id={:sid}`,
				dbx.Params{"now": now, "s": state, "e": reason, "sid": cronRow.ScheduleID}); err != nil {
				return err
			}
			if hasSnap {
				if appRec, aerr := tx.FindRecordById("apps", cronRow.App); aerr == nil && actionInboxSupported(tx, appRec) == nil {
					if newItems, rerr := reconcileInboxSnapshot(tx, appRec, parsedSnap, now); rerr == nil && len(newItems) > 0 {
						cronInboxNotice = &inboxPushNotice{
							Owner:    appRec.GetString("owner"),
							AppID:    appRec.Id,
							AppSlug:  appRec.GetString("slug"),
							AppName:  appRec.GetString("name"),
							NewItems: newItems,
						}
					}
				}
			}
			return nil
		})
		if err != nil {
			return writeError(re, err)
		}
		if cronInboxNotice != nil {
			notifyPushInbox(re.App, *cronInboxNotice)
		}
		return re.NoContent(http.StatusNoContent)
	}
	if !errors.Is(cronErr, sql.ErrNoRows) {
		return writeError(re, cronErr)
	}

	// Otherwise handle backup capture or restore job.
	job, owner, err := readBackupJob(re.App, node.Id, jobID)
	if err != nil {
		return writeError(re, err)
	}
	if job.Kind == "capture" && in.Success {
		store := servicesOf(re.App).Backups
		if store == nil {
			return writeError(re, ServiceUnavailable("backups_unavailable", "Backup storage is unavailable."))
		}
		maxBytes := job.MaxBytes
		if maxBytes <= 0 || maxBytes > dropapi.MaxBackupBytes {
			maxBytes = dropapi.MaxBackupBytes
		}
		if in.Bytes < 1 || in.Bytes > maxBytes || !appspec.SHA256Pattern.MatchString(in.SHA256) {
			return writeError(re, Invalid("result", "Capture completion requires verified bytes and sha256."))
		}
		info, err := store.Head(re.Request.Context(), backupKey(owner, job.BackupID))
		if err != nil {
			return writeError(re, Conflict("backup_missing", "The uploaded archive could not be verified in object storage."))
		}
		if info.Size != in.Bytes || (info.SHA256 != "" && info.SHA256 != in.SHA256) {
			return writeError(re, Conflict("backup_corrupt", "The stored archive metadata does not match the reported receipt."))
		}
		err = re.App.RunInTransaction(func(tx core.App) error {
			if err := backupNodeStillActive(tx, re.Auth); err != nil {
				return err
			}
			if _, _, err := readBackupJob(tx, re.Auth.Id, job.ID); err != nil {
				return err
			}
			p := dbx.Params{"b": job.BackupID, "d": in.SHA256, "n": info.Size, "j": job.ID}
			if err := waitExec(tx, "UPDATE drop_backups SET state='ready',created=unixepoch(),sha256={:d},bytes={:n} WHERE id={:b}", p); err != nil {
				return err
			}
			return waitExec(tx, "UPDATE drop_backup_jobs SET state='complete' WHERE id={:j}", p)
		})
		if err != nil {
			return writeError(re, err)
		}
		return re.NoContent(http.StatusNoContent)
	}

	// Failure for capture, or success/failure for restore.
	err = re.App.RunInTransaction(func(tx core.App) error {
		if err := backupNodeStillActive(tx, re.Auth); err != nil {
			return err
		}
		if _, _, err := readBackupJob(tx, node.Id, job.ID); err != nil {
			return err
		}
		state := "failed"
		if in.Success {
			state = "complete"
		}
		reason := ""
		if !in.Success {
			reason = "guest_rejected"
			if in.Error == "archive_too_large" {
				reason = in.Error
			}
		}
		params := dbx.Params{"j": job.ID, "s": state, "b": job.BackupID, "e": reason}
		if job.Kind == "capture" {
			if err := waitExec(tx, "UPDATE drop_backups SET state='failed' WHERE id={:b}", params); err != nil {
				return err
			}
		}
		return waitExec(tx, "UPDATE drop_backup_jobs SET state={:s},error={:e} WHERE id={:j}", params)
	})
	if err != nil {
		return writeError(re, err)
	}
	return re.NoContent(http.StatusNoContent)
}

func nodeBackupJob(re *core.RequestEvent, app core.App) (dropapi.BackupJob, string, error) {
	var job dropapi.BackupJob
	node, err := agentNode(re, agentStateOf(re.App))
	if err != nil {
		return job, "", err
	}
	return readBackupJob(app, node.Id, re.Request.PathValue("job"))
}

func readBackupJob(app core.App, node, id string) (dropapi.BackupJob, string, error) {
	var job dropapi.BackupJob
	err := app.DB().NewQuery(authorizedBackupJobs + " AND j.id={:id}").Bind(dbx.Params{"node": node, "id": id, "metered": meteredSQLFlag(app)}).One(&job)
	if errors.Is(err, sql.ErrNoRows) {
		return job, "", NotFound("Backup operation")
	}
	if err != nil {
		return job, "", err
	}
	var owner string
	err = app.DB().NewQuery("SELECT owner FROM drop_backups WHERE id={:b}").Bind(dbx.Params{"b": job.BackupID}).Row(&owner)
	return job, owner, err
}

func backupKey(owner, id string) string { return "backups/" + owner + "/" + id }

func sendOwnerBackup(re *core.RequestEvent, owner, id string, size int64) error {
	services := servicesOf(re.App)
	store := services.Backups
	if store == nil {
		return writeError(re, ServiceUnavailable("backups_unavailable", "Backup storage is unavailable."))
	}
	filename := "backup-" + id + ".zip"
	if !services.LocalBackupPresignOnly {
		if presigner, ok := store.(awsx.BackupPresigner); ok {
			signed, err := presigner.PresignBackupGet(re.Request.Context(), backupKey(owner, id), filename, presignOwnerTTL)
			if err == nil {
				h := re.Response.Header()
				h.Set("Cache-Control", "private, no-store")
				h.Set("X-Content-Type-Options", "nosniff")
				if re.Request.URL.Query().Get("presign") == "1" || strings.Contains(re.Request.Header.Get("Accept"), "application/json") {
					return re.JSON(http.StatusOK, map[string]string{"url": signed.URL, "filename": filename})
				}
				return re.Redirect(http.StatusSeeOther, signed.URL)
			}
			if !errors.Is(err, awsx.ErrPresignUnsupported) {
				return writeError(re, err)
			}
		}
	}
	return sendBackupStream(re, owner, id, size)
}

func sendBackupStream(re *core.RequestEvent, owner, id string, size int64) error {
	store := servicesOf(re.App).Backups
	if store == nil {
		return writeError(re, ServiceUnavailable("backups_unavailable", "Backup storage is unavailable."))
	}
	reader, info, err := awsx.OpenBackup(re.Request.Context(), store, backupKey(owner, id))
	if err != nil {
		return writeError(re, err)
	}
	defer reader.Close()
	if info.Size != size {
		return writeError(re, Conflict("backup_corrupt", "The archive size does not match its receipt."))
	}
	h := re.Response.Header()
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	h.Set("Content-Disposition", `attachment; filename="backup-`+id+`.zip"`)
	_, err = io.Copy(re.Response, reader)
	return err
}

func receiveBackup(re *core.RequestEvent) error {
	job, owner, err := nodeBackupJob(re, re.App)
	if err != nil {
		return writeError(re, err)
	}
	if job.Kind != "capture" {
		return writeError(re, NotFound("Backup operation"))
	}
	store := servicesOf(re.App).Backups
	if store == nil {
		return writeError(re, ServiceUnavailable("backups_unavailable", "Backup storage is unavailable."))
	}
	f, err := os.CreateTemp("", "drop-backup-*")
	if err != nil {
		return writeError(re, err)
	}
	defer f.Close()
	if err := os.Remove(f.Name()); err != nil {
		return writeError(re, err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(re.Request.Body, dropapi.MaxLegacyBackupProxyBytes+1))
	if err != nil || n == 0 || n > dropapi.MaxLegacyBackupProxyBytes {
		return writeError(re, Invalid("archive", "The archive is empty, incomplete or too large."))
	}
	digest := hex.EncodeToString(h.Sum(nil))
	ctx := re.Request.Context()
	key := backupKey(owner, job.BackupID)
	created, err := store.PutIfAbsent(ctx, key, f, n, digest)
	if err != nil {
		return writeError(re, err)
	}
	if !created {
		body, info, err := awsx.OpenBackup(ctx, store, key)
		if err != nil {
			return writeError(re, err)
		}
		defer body.Close()
		h.Reset()
		n, err = io.Copy(h, io.LimitReader(body, dropapi.MaxLegacyBackupProxyBytes+1))
		if err != nil || n != info.Size || n > dropapi.MaxLegacyBackupProxyBytes {
			return writeError(re, Conflict("backup_corrupt", "The stored archive failed verification."))
		}
		digest = hex.EncodeToString(h.Sum(nil))
	}
	err = re.App.RunInTransaction(func(tx core.App) error {
		if err := backupNodeStillActive(tx, re.Auth); err != nil {
			return err
		}
		if _, _, err := readBackupJob(tx, re.Auth.Id, job.ID); err != nil {
			return err
		}
		p := dbx.Params{"b": job.BackupID, "d": digest, "n": n, "j": job.ID}
		if err := waitExec(tx, "UPDATE drop_backups SET state='ready',created=unixepoch(),sha256={:d},bytes={:n} WHERE id={:b}", p); err != nil {
			return err
		}
		return waitExec(tx, "UPDATE drop_backup_jobs SET state='complete' WHERE id={:j}", p)
	})
	if err != nil {
		return writeError(re, err)
	}
	return re.NoContent(http.StatusNoContent)
}

func finishBackupJob(re *core.RequestEvent) error {
	node, err := agentNode(re, agentStateOf(re.App))
	if err != nil {
		return writeError(re, err)
	}
	var in dropapi.BackupJobResult
	b, err := io.ReadAll(io.LimitReader(re.Request.Body, 4097))
	if err != nil || decodeStrict(b, &in) != nil {
		return writeError(re, Invalid("result", "Invalid backup result."))
	}
	err = re.App.RunInTransaction(func(tx core.App) error {
		if err := backupNodeStillActive(tx, re.Auth); err != nil {
			return err
		}
		job, _, err := readBackupJob(tx, node.Id, re.Request.PathValue("job"))
		if err != nil {
			return err
		}
		if in.Success && job.Kind == "capture" {
			return Invalid("archive", "Upload the archive to finish capturing a backup.")
		}
		state := "failed"
		if in.Success {
			state = "complete"
		}
		reason := ""
		if !in.Success {
			reason = "guest_rejected"
			if in.Error == "archive_too_large" {
				reason = in.Error
			}
		}
		params := dbx.Params{"j": job.ID, "s": state, "b": job.BackupID, "e": reason}
		if job.Kind == "capture" {
			if err := waitExec(tx, "UPDATE drop_backups SET state='failed' WHERE id={:b}", params); err != nil {
				return err
			}
		}
		return waitExec(tx, "UPDATE drop_backup_jobs SET state={:s},error={:e} WHERE id={:j}", params)
	})
	if err != nil {
		return writeError(re, err)
	}
	return re.NoContent(http.StatusNoContent)
}

func backupNodeStillActive(app core.App, auth *core.Record) error {
	node, err := app.FindRecordById(dropapi.NodeCollection, auth.Id)
	if err != nil || node.TokenKey() != auth.TokenKey() || node.GetString("state") == dropapi.NodeDisabled {
		return Forbidden("The backup node is no longer authorized.")
	}
	return nil
}
