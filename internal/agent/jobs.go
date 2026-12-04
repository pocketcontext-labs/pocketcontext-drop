package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/nodescheduler"
)

const (
	maxConcurrentCronJobs   = 4
	maxConcurrentBackupJobs = 2
)

// jobPool decouples cron webhook execution from long-running backup captures
// and restores using separate bounded semaphores, while preventing duplicate
// dispatch of already in-flight jobs across fallback polls and SSE wakeups.
type jobPool struct {
	mu           sync.Mutex
	inFlight     map[string]struct{}
	activeScheds map[string]struct{}
	cronSem      chan struct{}
	backupSem    chan struct{}
	wg           sync.WaitGroup
}

func (p *jobPool) ensureInit() {
	if p.inFlight == nil {
		p.inFlight = map[string]struct{}{}
		p.activeScheds = map[string]struct{}{}
		p.cronSem = make(chan struct{}, maxConcurrentCronJobs)
		p.backupSem = make(chan struct{}, maxConcurrentBackupJobs)
	}
}

func (p *jobPool) tryAcquire(j dropapi.AgentJob) (release func(), ok bool) {
	p.mu.Lock()
	p.ensureInit()
	if _, busy := p.inFlight[j.ID]; busy {
		p.mu.Unlock()
		return nil, false
	}
	if j.Kind == "cron" && j.ScheduleID != "" {
		if _, busy := p.activeScheds[j.ScheduleID]; busy {
			p.mu.Unlock()
			return nil, false
		}
	}
	sem := p.backupSem
	if j.Kind == "cron" {
		sem = p.cronSem
	}
	select {
	case sem <- struct{}{}:
	default:
		p.mu.Unlock()
		return nil, false
	}
	p.inFlight[j.ID] = struct{}{}
	if j.Kind == "cron" && j.ScheduleID != "" {
		p.activeScheds[j.ScheduleID] = struct{}{}
	}
	p.wg.Add(1)
	p.mu.Unlock()

	return func() {
		p.mu.Lock()
		delete(p.inFlight, j.ID)
		if j.Kind == "cron" && j.ScheduleID != "" {
			delete(p.activeScheds, j.ScheduleID)
		}
		p.mu.Unlock()
		<-sem
		p.wg.Done()
	}, true
}

func (p *jobPool) wait() { p.wg.Wait() }

var (
	backupIDPattern    = regexp.MustCompile("^[a-z0-9]{15}$")
	errArchiveTooLarge = errors.New("backup exceeds size limit")
)

// jobLoop dispatches pending cron webhooks, backup captures, and backup restores
// through NibRunner's local guest-control socket (vsock 51008) and direct
// presigned S3 transfers. It wakes immediately on SSE nodes/<id> job_seq bumps
// and also polls every 15 seconds as a fallback. Cron jobs and backup jobs run
// in separate bounded worker pools so a slow backup never stalls cron webhooks.
func (a *Agent) jobLoop(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	defer a.jobs.wait()
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.jobWake:
		case <-ticker.C:
		}
		a.dispatchJobs(ctx)
	}
}

// drainJobs dispatches all currently authorized jobs and waits for them to
// complete. Used by tests and synchronous callers; jobLoop uses dispatchJobs
// directly so slow backups never block subsequent cron polls or wakeups.
func (a *Agent) drainJobs(ctx context.Context) {
	a.dispatchJobs(ctx)
	a.jobs.wait()
}

func (a *Agent) dispatchJobs(ctx context.Context) {
	q, cancel := context.WithTimeout(ctx, PullTimeout)
	var list dropapi.AgentJobsResult
	err := a.client.authed(q, http.MethodGet, dropapi.AgentJobsRoute, nil, &list)
	cancel()
	if err != nil {
		return
	}
	for _, j := range list.Jobs {
		if ctx.Err() != nil {
			return
		}
		if !backupIDPattern.MatchString(j.ID) || !appspec.AppIDPattern.MatchString(j.AppID) || !appspec.DeploymentIDOK(j.AppID, j.InstanceID) {
			continue
		}
		if !a.appliedInstance(j.AppID, j.InstanceID) {
			continue
		}
		release, ok := a.jobs.tryAcquire(j)
		if !ok {
			continue
		}
		job := j
		go func() {
			defer release()
			timeout := 15 * time.Minute
			if job.Kind == "cron" {
				sec := job.TimeoutSec
				if sec < 1 || sec > dropapi.MaxCronTimeoutSec {
					sec = dropapi.DefaultCronTimeoutSec
				}
				timeout = time.Duration(sec+35) * time.Second
			}
			jctx, jcancel := context.WithTimeout(ctx, timeout)
			defer jcancel()
			a.runJob(jctx, job)
		}()
	}
}

// appliedInstance verifies that the job's target app and exact deployment are
// currently active in desired.json.
func (a *Agent) appliedInstance(appID, deploymentID string) bool {
	var d struct {
		Instances []struct {
			AppID, DeploymentID, DesiredState string
		}
	}
	raw, err := os.ReadFile(a.cfg.Desired)
	if err != nil || json.Unmarshal(raw, &d) != nil {
		return false
	}
	for _, i := range d.Instances {
		if i.AppID == appID && i.DeploymentID == deploymentID && (i.DesiredState == "running" || i.DesiredState == "on-request") {
			return true
		}
	}
	return false
}

// guestControlClient returns an HTTP client bound to NibRunner's local
// guest-connections Unix socket. NibRunner handles deployment fencing, native
// VM wake-up, GuestActivity retention, bearer injection, and vsock 51008.
func (a *Agent) guestControlClient() (*http.Client, *http.Transport) {
	sock := a.cfg.GuestControlSocket
	if sock == "" {
		sock = DefaultGuestControlSocket
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "unix", sock)
		},
		DisableCompression: true,
	}
	c := &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c, tr
}

func guestControlURL(appID, deploymentID, controlSubpath string) string {
	return fmt.Sprintf("http://nibrunner/v1/apps/%s/deployments/%s/control/%s", appID, deploymentID, strings.TrimPrefix(controlSubpath, "/"))
}

func (a *Agent) runJob(ctx context.Context, j dropapi.AgentJob) {
	switch j.Kind {
	case "cron":
		a.runCronJob(ctx, j)
	case "backup_capture":
		if j.AppID != j.SourceApp || !backupIDPattern.MatchString(j.BackupID) {
			return
		}
		a.runBackupCapture(ctx, j)
	case "backup_restore":
		if !backupIDPattern.MatchString(j.BackupID) || (j.SourceApp != "external" && !appspec.AppIDPattern.MatchString(j.SourceApp)) || j.Bytes < 1 || j.Bytes > dropapi.MaxBackupBytes || !appspec.SHA256Pattern.MatchString(j.SHA256) {
			return
		}
		a.runBackupRestore(ctx, j)
	}
}

func (a *Agent) dispatchLocalCron(ctx context.Context, run nodescheduler.DueRun, deliveryID string) (int, int64, string, bool) {
	return a.dispatchCronToGuest(ctx, run.AppID, run.DeploymentID, run.ScheduleID, deliveryID, run.JobName, run.ParamsJSON, run.ScheduledAt, run.TimeoutSec)
}

func (a *Agent) dispatchCronToGuest(ctx context.Context, appID, deploymentID, scheduleID, deliveryID, jobName, paramsJSON string, scheduledAt int64, timeoutSec int) (int, int64, string, bool) {
	sec := timeoutSec
	if sec < 1 || sec > dropapi.MaxCronTimeoutSec {
		sec = dropapi.DefaultCronTimeoutSec
	}
	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(sec)*time.Second)
	defer cancel()

	params := json.RawMessage("{}")
	if strings.TrimSpace(paramsJSON) != "" && json.Valid([]byte(paramsJSON)) {
		params = json.RawMessage(paramsJSON)
	}
	body, err := json.Marshal(struct {
		Job    string          `json:"job"`
		Params json.RawMessage `json:"params"`
	}{Job: jobName, Params: params})
	if err != nil {
		return 0, 0, "invalid_params", false
	}
	gc, tr := a.guestControlClient()
	defer tr.CloseIdleConnections()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, guestControlURL(appID, deploymentID, "cron"), bytes.NewReader(body))
	if err != nil {
		return 0, 0, "invalid_request", false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Drop-Delivery-Id", deliveryID)
	if scheduleID != "" {
		req.Header.Set("X-Drop-Schedule-Id", scheduleID)
	}
	if scheduledAt > 0 {
		req.Header.Set("X-Drop-Scheduled-At", time.Unix(scheduledAt, 0).UTC().Format(time.RFC3339))
	}

	started := time.Now()
	res, err := gc.Do(req)
	dur := time.Since(started).Milliseconds()
	if err != nil {
		reason := "guest_unreachable"
		if errors.Is(err, context.DeadlineExceeded) || reqCtx.Err() == context.DeadlineExceeded {
			reason = "timeout"
		}
		return 0, dur, reason, false
	}
	defer res.Body.Close()
	snippet, _ := io.ReadAll(io.LimitReader(res.Body, dropapi.MaxCronResponseBytes))
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return res.StatusCode, dur, "", true
	}
	return res.StatusCode, dur, extractGuestError(snippet, res.StatusCode), false
}

func (a *Agent) runCronJob(ctx context.Context, j dropapi.AgentJob) {
	path := dropapi.AgentJobsRoute + "/" + j.ID
	statusCode, dur, reason, ok := a.dispatchCronToGuest(ctx, j.AppID, j.InstanceID, j.ScheduleID, j.ID, j.JobName, j.ParamsJSON, j.ScheduledAt, j.TimeoutSec)
	if ok {
		_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{Success: true, StatusCode: statusCode, DurationMs: dur}, nil)
		return
	}
	_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{Success: false, StatusCode: statusCode, DurationMs: dur, Error: reason}, nil)
}

func extractGuestError(body []byte, status int) string {
	var parsed struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &parsed) == nil && strings.TrimSpace(parsed.Error) != "" {
		return strings.TrimSpace(parsed.Error)
	}
	return fmt.Sprintf("http_%d", status)
}

func (a *Agent) runBackupCapture(ctx context.Context, j dropapi.AgentJob) {
	path := dropapi.AgentJobsRoute + "/" + j.ID
	maxBytes := j.MaxBytes
	if maxBytes < 1 || maxBytes > dropapi.MaxBackupBytes {
		maxBytes = dropapi.MaxBackupBytes
	}
	gc, tr := a.guestControlClient()
	defer tr.CloseIdleConnections()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, guestControlURL(j.AppID, j.InstanceID, "backup"), nil)
	if err != nil {
		return
	}
	req.Header.Set("X-Drop-Job", j.ID)
	req.Header.Set("X-Drop-Max-Bytes", strconv.FormatInt(maxBytes, 10))
	res, err := gc.Do(req)
	if err != nil {
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		a.reportBackupGuestError(ctx, path, res.StatusCode)
		return
	}
	f, digest, size, err := a.stageBackup(res.Body, maxBytes)
	if err != nil {
		if errors.Is(err, errArchiveTooLarge) {
			a.reportBackupGuestError(ctx, path, http.StatusRequestEntityTooLarge)
		}
		return
	}
	defer f.Close()

	// Obtain a short-lived presigned PUT URL pinned to size and SHA-256.
	var signed dropapi.AgentJobURLResult
	if err := a.client.authed(ctx, http.MethodPost, path+"/upload-url", dropapi.AgentJobUploadURLInput{Bytes: size, SHA256: digest}, &signed); err != nil {
		return
	}
	if signed.URL == "" {
		return
	}
	if err := a.putPresigned(ctx, signed, f, size); err != nil {
		return
	}
	_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{Success: true, Bytes: size, SHA256: digest}, nil)
}

func (a *Agent) runBackupRestore(ctx context.Context, j dropapi.AgentJob) {
	path := dropapi.AgentJobsRoute + "/" + j.ID
	gc, tr := a.guestControlClient()
	defer tr.CloseIdleConnections()

	statusReq, err := http.NewRequestWithContext(ctx, http.MethodGet, guestControlURL(j.AppID, j.InstanceID, "restore-status"), nil)
	if err != nil {
		return
	}
	statusReq.Header.Set("X-Drop-Job", j.ID)
	res, err := gc.Do(statusReq)
	if err != nil {
		return
	}
	status := res.StatusCode
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 8192))
	res.Body.Close()
	switch status {
	case http.StatusOK:
		_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{Success: true}, nil)
		return
	case http.StatusAccepted:
		return
	case http.StatusNotFound:
	default:
		a.reportBackupGuestError(ctx, path, status)
		return
	}

	// Obtain a short-lived presigned GET URL and download directly from S3.
	var signed dropapi.AgentJobURLResult
	if err := a.client.authed(ctx, http.MethodPost, path+"/download-url", nil, &signed); err != nil || signed.URL == "" {
		return
	}
	dlReq, err := http.NewRequestWithContext(ctx, http.MethodGet, signed.URL, nil)
	if err != nil {
		return
	}
	for k, v := range signed.Headers {
		dlReq.Header.Set(k, v)
	}
	dlClient := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	dlRes, err := dlClient.Do(dlReq)
	if err != nil {
		return
	}
	defer dlRes.Body.Close()
	if dlRes.StatusCode != http.StatusOK {
		return
	}
	f, digest, size, err := a.stageBackup(dlRes.Body, j.Bytes)
	if errors.Is(err, errArchiveTooLarge) {
		a.reportBackupGuestError(ctx, path, http.StatusUnprocessableEntity)
		return
	}
	if err != nil {
		return
	}
	defer f.Close()
	if digest != j.SHA256 || size != j.Bytes {
		a.reportBackupGuestError(ctx, path, http.StatusUnprocessableEntity)
		return
	}
	if !a.appliedInstance(j.AppID, j.InstanceID) {
		return
	}
	restoreReq, err := http.NewRequestWithContext(ctx, http.MethodPost, guestControlURL(j.AppID, j.InstanceID, "restore"), f)
	if err != nil {
		return
	}
	restoreReq.ContentLength = size
	restoreReq.Header.Set("Content-Type", "application/zip")
	restoreReq.Header.Set("X-Drop-Job", j.ID)
	restoreReq.Header.Set("X-Drop-Source-App", j.SourceApp)
	restoreReq.Header.Set("X-Drop-Max-Bytes", strconv.FormatInt(max(size, j.MaxBytes), 10))
	applied, err := gc.Do(restoreReq)
	if err != nil {
		return
	}
	defer applied.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(applied.Body, 8192))
	if applied.StatusCode == http.StatusOK {
		_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{Success: true}, nil)
		return
	}
	if applied.StatusCode == http.StatusAccepted {
		// Poll restore-status briefly so fast guest restarts finish immediately
		// rather than waiting for the next 15 s job poll interval.
		for _, wait := range []time.Duration{200 * time.Millisecond, 500 * time.Millisecond, time.Second} {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			checkReq, err := http.NewRequestWithContext(ctx, http.MethodGet, guestControlURL(j.AppID, j.InstanceID, "restore-status"), nil)
			if err != nil {
				return
			}
			checkReq.Header.Set("X-Drop-Job", j.ID)
			checkRes, err := gc.Do(checkReq)
			if err != nil {
				continue
			}
			code := checkRes.StatusCode
			_, _ = io.Copy(io.Discard, io.LimitReader(checkRes.Body, 8192))
			checkRes.Body.Close()
			if code == http.StatusOK {
				_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{Success: true}, nil)
				return
			}
			if code != http.StatusAccepted && code != http.StatusServiceUnavailable {
				a.reportBackupGuestError(ctx, path, code)
				return
			}
		}
		return
	}
	a.reportBackupGuestError(ctx, path, applied.StatusCode)
}

func (a *Agent) putPresigned(ctx context.Context, signed dropapi.AgentJobURLResult, body *os.File, size int64) error {
	method := signed.Method
	if method == "" {
		method = http.MethodPut
	}
	req, err := http.NewRequestWithContext(ctx, method, signed.URL, body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	for k, v := range signed.Headers {
		req.Header.Set(k, v)
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	// 412 means the immutable first upload already landed on S3.
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusPreconditionFailed {
		return nil
	}
	return fmt.Errorf("presigned upload status %d", resp.StatusCode)
}

func (a *Agent) reportBackupGuestError(ctx context.Context, path string, status int) {
	switch status {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		code := "guest_rejected"
		if status == http.StatusRequestEntityTooLarge {
			code = "archive_too_large"
		}
		_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{Success: false, Error: code}, nil)
	}
}

// Unlink immediately so even a killed worker cannot leave customer data behind.
func (a *Agent) stageBackup(r io.Reader, limit int64) (*os.File, string, int64, error) {
	f, err := os.CreateTemp(a.cfg.StateDir, ".backup-*")
	if err != nil {
		return nil, "", 0, err
	}
	if err = os.Remove(f.Name()); err != nil {
		f.Close()
		return nil, "", 0, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, limit+1))
	if err == nil && n > limit {
		err = errArchiveTooLarge
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return nil, "", 0, err
	}
	return f, hex.EncodeToString(h.Sum(nil)), n, nil
}
