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
	"net/netip"
	"net/url"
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
	maxConcurrentInboxJobs  = 4
)

// jobPool decouples cron webhook execution from long-running backup captures
// and restores using separate bounded semaphores, while preventing duplicate
// dispatch of already in-flight jobs across fallback polls and SSE wakeups.
type jobPool struct {
	mu           sync.Mutex
	inFlight     map[string]struct{}
	activeScheds map[string]struct{}
	appCancels   map[string]map[string]context.CancelFunc // appID -> jobID -> cancel
	cronSem      chan struct{}
	backupSem    chan struct{}
	inboxSem     chan struct{}
	wg           sync.WaitGroup
}

func (p *jobPool) ensureInit() {
	if p.inFlight == nil {
		p.inFlight = map[string]struct{}{}
		p.activeScheds = map[string]struct{}{}
		p.appCancels = map[string]map[string]context.CancelFunc{}
		p.cronSem = make(chan struct{}, maxConcurrentCronJobs)
		p.backupSem = make(chan struct{}, maxConcurrentBackupJobs)
		p.inboxSem = make(chan struct{}, maxConcurrentInboxJobs)
	}
}

// CancelApp cancels any in-flight backup or remote cron job for appID (called on handoff).
func (p *jobPool) CancelApp(appID string) {
	p.mu.Lock()
	var cancels []context.CancelFunc
	for _, fn := range p.appCancels[appID] {
		cancels = append(cancels, fn)
	}
	p.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

// ActiveForApp reports the number of in-flight backup or remote cron jobs for appID.
func (p *jobPool) ActiveForApp(appID string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.appCancels[appID])
}

func (p *jobPool) trackAppJob(parent context.Context, appID, jobID string) (context.Context, func()) {
	jobCtx, cancel := context.WithCancel(parent)
	p.mu.Lock()
	p.ensureInit()
	if p.appCancels[appID] == nil {
		p.appCancels[appID] = map[string]context.CancelFunc{}
	}
	p.appCancels[appID][jobID] = cancel
	p.mu.Unlock()
	return jobCtx, func() {
		cancel()
		p.mu.Lock()
		delete(p.appCancels[appID], jobID)
		if len(p.appCancels[appID]) == 0 {
			delete(p.appCancels, appID)
		}
		p.mu.Unlock()
	}
}

func (a *Agent) allowFakePresignLoopback() bool {
	if a.cfg.FakeAWS != "" {
		return true
	}
	if a.client != nil {
		if u, err := url.Parse(a.client.base); err == nil && u.Scheme == "http" {
			h := u.Hostname()
			return h == "127.0.0.1" || h == "localhost" || h == "::1"
		}
	}
	return false
}

// validatePresignedURL enforces the root node agent's SSRF boundary on
// control-plane-supplied presigned S3 URLs. Only HTTPS URLs without userinfo
// are allowed in production; loopback HTTP is permitted only under --fake-aws.
func validatePresignedURL(raw string, allowFakeLoopback bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" {
		return errors.New("invalid presigned URL")
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("invalid presigned URL host")
	}
	if u.Scheme == "https" {
		if !allowFakeLoopback && isDisallowedPresignHost(host) {
			return errors.New("presigned URL targets disallowed host")
		}
		return nil
	}
	if allowFakeLoopback && u.Scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "::1") {
		return nil
	}
	return errors.New("presigned URL must use https")
}

func isDisallowedPresignHost(host string) bool {
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".local") || strings.HasSuffix(strings.ToLower(host), ".internal") {
		return true
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return isDisallowedPresignIP(ip)
	}
	return false
}

func isDisallowedPresignIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() ||
		netip.MustParsePrefix("100.64.0.0/10").Contains(ip) ||
		netip.MustParsePrefix("169.254.0.0/16").Contains(ip) ||
		netip.MustParsePrefix("192.0.0.0/24").Contains(ip) ||
		netip.MustParsePrefix("198.18.0.0/15").Contains(ip)
}

func isAllowedPresignedHeader(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	case "Content-Type", "If-None-Match", "Content-Md5", "Content-Disposition", "Cache-Control":
		return true
	}
	return strings.HasPrefix(http.CanonicalHeaderKey(name), "X-Amz-")
}

func presignedHTTPClient(allowFakeLoopback bool) *http.Client {
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy:                 nil,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       60 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if allowFakeLoopback {
				return dialer.DialContext(ctx, network, addr)
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil || len(ips) == 0 {
				return nil, errors.New("could not resolve presigned host")
			}
			for _, ip := range ips {
				if isDisallowedPresignIP(ip) {
					return nil, errors.New("presigned URL resolved to disallowed IP")
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
		},
	}
	return &http.Client{
		Transport:     tr,
		Timeout:       15 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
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
	} else if j.Kind == "inbox_sync" || j.Kind == "inbox_action" {
		sem = p.inboxSem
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
			} else if job.Kind == "inbox_sync" || job.Kind == "inbox_action" {
				timeout = 45 * time.Second
			}
			jctx, jcancel := context.WithTimeout(ctx, timeout)
			defer jcancel()
			trackedCtx, untrack := a.jobs.trackAppJob(jctx, job.AppID, job.ID)
			defer untrack()
			a.runJob(trackedCtx, job)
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
	case "inbox_sync":
		a.runInboxSyncJob(ctx, j)
	case "inbox_action":
		a.runInboxActionJob(ctx, j)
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
	var snap json.RawMessage
	if ok && j.SyncInboxAfter {
		// Opportunistic zero-extra-wake refresh while the VM is already awake after cron.
		if fetched, _, _, ferr := a.fetchGuestInbox(ctx, j.AppID, j.InstanceID); ferr == nil {
			snap = fetched
		}
	}
	if ok {
		_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{Success: true, StatusCode: statusCode, DurationMs: dur, InboxSnapshot: snap}, nil)
		return
	}
	_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{Success: false, StatusCode: statusCode, DurationMs: dur, Error: reason}, nil)
}

func validateGuestInboxBytes(raw []byte) (json.RawMessage, error) {
	if len(raw) == 0 || len(raw) > dropapi.MaxInboxSnapshotBytes {
		return nil, errors.New("inbox_snapshot_too_large")
	}
	var snap dropapi.InboxSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, errors.New("invalid_inbox_json")
	}
	if snap.Schema != dropapi.InboxSnapshotSchema {
		return nil, errors.New("unsupported_inbox_schema")
	}
	if len(snap.Items) > dropapi.MaxInboxItems {
		snap.Items = snap.Items[:dropapi.MaxInboxItems]
	}
	reencoded, err := json.Marshal(snap)
	if err != nil || len(reencoded) > dropapi.MaxInboxSnapshotBytes {
		return nil, errors.New("inbox_snapshot_too_large")
	}
	return json.RawMessage(reencoded), nil
}

func (a *Agent) fetchGuestInbox(ctx context.Context, appID, deploymentID string) (json.RawMessage, int, int64, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	gc, tr := a.guestControlClient()
	defer tr.CloseIdleConnections()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, guestControlURL(appID, deploymentID, "inbox"), nil)
	if err != nil {
		return nil, 0, 0, errors.New("invalid_request")
	}
	started := time.Now()
	res, err := gc.Do(req)
	dur := time.Since(started).Milliseconds()
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || reqCtx.Err() == context.DeadlineExceeded {
			return nil, 0, dur, errors.New("timeout")
		}
		return nil, 0, dur, errors.New("guest_unreachable")
	}
	defer res.Body.Close()

	body, err := io.ReadAll(io.LimitReader(res.Body, dropapi.MaxInboxSnapshotBytes+1))
	if err != nil {
		return nil, res.StatusCode, dur, errors.New("read_failed")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, res.StatusCode, dur, errors.New(extractGuestError(body, res.StatusCode))
	}
	valid, err := validateGuestInboxBytes(body)
	if err != nil {
		return nil, res.StatusCode, dur, err
	}
	return valid, res.StatusCode, dur, nil
}

func (a *Agent) runInboxSyncJob(ctx context.Context, j dropapi.AgentJob) {
	path := dropapi.AgentJobsRoute + "/" + j.ID
	snap, statusCode, dur, err := a.fetchGuestInbox(ctx, j.AppID, j.InstanceID)
	if err != nil {
		_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{
			Success:    false,
			StatusCode: statusCode,
			DurationMs: dur,
			Error:      err.Error(),
		}, nil)
		return
	}
	_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{
		Success:       true,
		StatusCode:    statusCode,
		DurationMs:    dur,
		InboxSnapshot: snap,
	}, nil)
}

func (a *Agent) runInboxActionJob(ctx context.Context, j dropapi.AgentJob) {
	path := dropapi.AgentJobsRoute + "/" + j.ID
	payload := []byte(strings.TrimSpace(j.InboxPayload))
	if len(payload) == 0 || len(payload) > dropapi.MaxInboxActionBytes || !json.Valid(payload) {
		_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{Success: false, Error: "invalid_payload"}, nil)
		return
	}

	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	gc, tr := a.guestControlClient()
	defer tr.CloseIdleConnections()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, guestControlURL(j.AppID, j.InstanceID, "inbox/action"), bytes.NewReader(payload))
	if err != nil {
		_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{Success: false, Error: "invalid_request"}, nil)
		return
	}
	req.Header.Set("Content-Type", "application/json")

	started := time.Now()
	res, err := gc.Do(req)
	dur := time.Since(started).Milliseconds()
	if err != nil {
		reason := "guest_unreachable"
		if errors.Is(err, context.DeadlineExceeded) || reqCtx.Err() == context.DeadlineExceeded {
			reason = "timeout"
		}
		_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{Success: false, DurationMs: dur, Error: reason}, nil)
		return
	}
	defer res.Body.Close()

	const maxActionRespBytes = dropapi.MaxInboxSnapshotBytes + (16 << 10)
	body, err := io.ReadAll(io.LimitReader(res.Body, maxActionRespBytes+1))
	if err != nil || len(body) > maxActionRespBytes {
		_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{Success: false, StatusCode: res.StatusCode, DurationMs: dur, Error: "response_too_large"}, nil)
		return
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{
			Success:    false,
			StatusCode: res.StatusCode,
			DurationMs: dur,
			Error:      extractGuestError(body, res.StatusCode),
		}, nil)
		return
	}

	var parsed dropapi.InboxActionResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{Success: false, StatusCode: res.StatusCode, DurationMs: dur, Error: "invalid_guest_response"}, nil)
		return
	}
	var snap json.RawMessage
	if parsed.Inbox != nil {
		if rawSnap, merr := json.Marshal(parsed.Inbox); merr == nil {
			if valid, verr := validateGuestInboxBytes(rawSnap); verr == nil {
				snap = valid
			}
		}
	}
	var actionResult json.RawMessage
	if len(parsed.Result) > 0 && len(parsed.Result) <= 16<<10 && json.Valid(parsed.Result) {
		actionResult = parsed.Result
	}
	_ = a.client.authed(ctx, http.MethodPost, path+"/result", dropapi.AgentJobResult{
		Success:       true,
		StatusCode:    res.StatusCode,
		DurationMs:    dur,
		InboxSnapshot: snap,
		ActionResult:  actionResult,
	}, nil)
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
	allowFake := a.allowFakePresignLoopback()
	if err := validatePresignedURL(signed.URL, allowFake); err != nil {
		a.logf("backup restore %s: refused presigned URL: %v", j.ID, err)
		return
	}
	dlReq, err := http.NewRequestWithContext(ctx, http.MethodGet, signed.URL, nil)
	if err != nil {
		return
	}
	for k, v := range signed.Headers {
		if isAllowedPresignedHeader(k) {
			dlReq.Header.Set(k, v)
		}
	}
	dlClient := presignedHTTPClient(allowFake)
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
	if signed.Method != "" && signed.Method != http.MethodPut {
		return fmt.Errorf("presigned upload method %q refused", signed.Method)
	}
	allowFake := a.allowFakePresignLoopback()
	if err := validatePresignedURL(signed.URL, allowFake); err != nil {
		return fmt.Errorf("presigned upload URL refused: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, signed.URL, body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	for k, v := range signed.Headers {
		if isAllowedPresignedHeader(k) {
			req.Header.Set(k, v)
		}
	}
	c := presignedHTTPClient(allowFake)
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
