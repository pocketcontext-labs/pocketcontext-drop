package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/manifestprobe"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/nodescheduler"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/render"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/wakebroker"
)

// Refusal is a condition only the operator can fix: entries in desired.json
// that Drop did not create, a desired.json Drop cannot read as its own, or
// a host whose hostId differs from the node's. The agent stops (exit 3) and
// writes nothing.
type Refusal struct{ Message string }

func (r *Refusal) Error() string { return r.Message }

// IsRefusal reports whether err is a Refusal.
func IsRefusal(err error) bool {
	var r *Refusal
	return errors.As(err, &r)
}

// Stores are the AWS views the agent uses: read only.
type Stores struct {
	Blobs   awsx.BlobReader
	Secrets awsx.SecretReader
}

// Local is what the agent learned from the host's files at start.
type Local struct {
	HostID  string
	Desired []byte // current desired.json, nil when missing
	AppIDs  []string
}

// docAppIDs returns the sorted distinct appIds of instances and volumes in a
// desired document read loosely.
func docAppIDs(doc []byte) []string {
	var loose struct {
		Instances []struct {
			AppID string `json:"appId"`
		} `json:"instances"`
		Volumes []struct {
			AppID string `json:"appId"`
		} `json:"volumes"`
	}
	if json.Unmarshal(doc, &loose) != nil {
		return nil
	}
	seen := map[string]bool{}
	for _, i := range loose.Instances {
		seen[i.AppID] = true
	}
	for _, v := range loose.Volumes {
		seen[v.AppID] = true
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// docArtifactSHAs returns all layer digests and objectKeys referenced in a
// desired document so Stager.Prune never removes an active binary.
func docArtifactSHAs(doc []byte) []string {
	var loose struct {
		Instances []struct {
			Layers []struct {
				Digest    string `json:"digest"`
				ObjectKey string `json:"objectKey"`
			} `json:"layers"`
		} `json:"instances"`
	}
	if json.Unmarshal(doc, &loose) != nil {
		return nil
	}
	var shas []string
	for _, inst := range loose.Instances {
		for _, layer := range inst.Layers {
			if layer.Digest != "" {
				shas = append(shas, layer.Digest)
			}
			if layer.ObjectKey != "" {
				shas = append(shas, layer.ObjectKey)
			}
		}
	}
	return shas
}

func docField(doc []byte, field string) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(doc, &m) != nil {
		return ""
	}
	var s string
	_ = json.Unmarshal(m[field], &s)
	return s
}

// foreignRefusal names the entries Drop did not create.
func foreignRefusal(path string, ids []string) *Refusal {
	return &Refusal{Message: fmt.Sprintf("%s holds entries Drop did not create: %s. Drop owns the whole file and never deletes what it did not create; remove these entries (and their volumes) from desired.json, let nibrunner converge, then start the agent again",
		path, strings.Join(ids, ", "))}
}

// CheckLocal reads desired.json and reported.json and refuses what only the
// operator can fix. It writes nothing. A missing desired.json is accepted
// (the agent will create it) when reported.json names the host.
func CheckLocal(cfg Config, limits render.Limits) (*Local, error) {
	doc, err := readOptional(cfg.Desired)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", cfg.Desired, err)
	}
	rep, repErr := readReported(cfg.Reported)
	l := &Local{Desired: doc}
	if doc != nil {
		ids, err := render.ForeignAppIDs(doc)
		if err != nil {
			return nil, &Refusal{Message: fmt.Sprintf("%s is not a nibrunner desired document: %v", cfg.Desired, err)}
		}
		if len(ids) > 0 {
			return nil, foreignRefusal(cfg.Desired, ids)
		}
		l.HostID = docField(doc, "hostId")
		if l.HostID == "" {
			return nil, &Refusal{Message: cfg.Desired + " has no hostId"}
		}
		// Read it strictly, as Render will: only shapes Drop writes.
		if _, err := render.Render(render.Input{HostID: l.HostID, Previous: doc, Limits: limits}); err != nil {
			return nil, &Refusal{Message: fmt.Sprintf("%s is not a document Drop can take over: %v", cfg.Desired, err)}
		}
		l.AppIDs = docAppIDs(doc)
	}
	if repErr != nil {
		if l.HostID == "" {
			return nil, repErr
		}
	} else if rep != nil {
		if l.HostID == "" {
			l.HostID = rep.HostID
		} else if rep.HostID != "" && rep.HostID != l.HostID {
			return nil, &Refusal{Message: fmt.Sprintf("%s is for host %q but %s for %q", cfg.Desired, l.HostID, cfg.Reported, rep.HostID)}
		}
	}
	if l.HostID == "" {
		return nil, fmt.Errorf("neither %s nor %s names nibrunner's hostId; is nibrunner installed?", cfg.Desired, cfg.Reported)
	}
	return l, nil
}

// Agent is one running `drop agent run`.
type Agent struct {
	cfg     Config
	version string
	client  *Client
	stores  Stores
	secrets *Secrets
	stager  *Stager
	logf    func(string, ...any)
	now     func() time.Time

	hostID          string
	state           State
	deleted         []string
	intents         []appIntent
	appliedSeq      int64
	appliedHash     string
	writtenRevision string
	pullSoon        bool
	// host is what the last applied desired document grants on host
	// services; report passes revoke from it as VMs stop (hostservices.go).
	host *hostPlan
	// probes holds the manifest probe jobs and answers (probes.go);
	// runProbe is nil when this node runs none (and does not advertise
	// dropapi.ManifestProbeCapability). reportNow asks for a report.
	probes         *probeWorker
	runProbe       probeRunner
	httpMetrics    *httpMetricsCollector
	runtimeMetrics *runtimeMetricsCollector
	probeReady     func(context.Context) bool
	readBootID     func() string
	reportNow      chan struct{}
	jobWake     chan struct{}
	jobSeq      int64
	jobs        jobPool
	inboxPushes inboxPushBuffer
	wakeRings   wakeRingBuffer
	schedStore  *nodescheduler.Store
	scheduler   *nodescheduler.Runner
}

// New prepares an agent. version must match dropapi.AgentVersionPattern.
func New(cfg Config, secret, version string, stores Stores, logf func(string, ...any)) *Agent {
	if !dropapi.AgentVersionPattern.MatchString(version) {
		version = "dev"
	}
	a := &Agent{
		cfg: cfg, version: version, client: NewClient(cfg, secret, version), stores: stores,
		secrets: &Secrets{Store: stores.Secrets, Prefix: cfg.SSMPrefix},
		logf:    logf, now: time.Now,
		readBootID: func() string { return readBootIDFile(defaultBootIDPath) },
		probes:     newProbeWorker(), reportNow: make(chan struct{}, 1), jobWake: make(chan struct{}, 1),
	}
	if cfg.ManifestProbe {
		a.probeReady = func(ctx context.Context) bool { return manifestprobe.Ready(ctx, cfg.ManifestProbeSocket) }
		a.runProbe = a.inspectWithHelper
	}
	return a
}

func (a *Agent) limits(rep *nibReported) render.Limits {
	vcpu, mem := rep.capacity()
	var versions map[string]any
	if rep != nil {
		versions = sanitizeVersions(rep.Versions)
	}
	receipts := map[string]render.ObservedResize{}
	if rep != nil {
		for _, v := range rep.Volumes {
			if v.VolumeID == appspec.VolumeID(v.AppID) && v.LocalResize != nil && v.LocalResize.Valid() {
				receipts[v.VolumeID] = render.ObservedResize{ResizeReceipt: *v.LocalResize, SizeBytes: v.SizeBytes}
			}
		}
	}
	return render.Limits{DeferUntilRequest: versions["deferUntilRequest"] == true, LocalVolumeResize: versions["localVolumeResize"] == true, ResizeReceipts: receipts, CPUQuarterQuota: versions["cpuQuarterQuota"] == true, CPUWeight: versions["cpuWeight"] == true, AllowedHostSuffix: a.cfg.AllowedHostSuffix, SSMPrefix: a.cfg.SSMPrefix, AllocatableVCPU: vcpu, AllocatableMemoryMib: mem}
}

// Run starts the agent and blocks until ctx ends (nil) or a Refusal stops it.
func (a *Agent) Run(ctx context.Context) error {
	local, err := CheckLocal(a.cfg, a.limits(nil))
	if err != nil {
		return err
	}
	a.hostID = local.HostID
	state, err := loadState(a.cfg.StatePath())
	if err != nil {
		a.logf("%v", err)
	}
	a.state = state
	if a.state.HostID != "" && a.state.HostID != a.hostID {
		a.logf("state file was for host %q; starting a new one for %q", a.state.HostID, a.hostID)
		a.state = State{Schema: StateSchema, Artifacts: map[string]ArtifactInfo{}}
	}
	a.state.Node, a.state.HostID = a.cfg.Node, a.hostID
	a.appliedSeq, a.appliedHash = a.state.LastSeq, a.state.LastDesiredHash
	a.writtenRevision = docField(local.Desired, "revision")
	a.stager = &Stager{Dir: a.cfg.Artifacts, Blobs: a.stores.Blobs, Cache: a.state.Artifacts}
	a.logf("starting for node %s on host %s (server %s, desired.json %s, %d apps)", a.cfg.Node, a.hostID, a.cfg.Server, a.cfg.Desired, len(local.AppIDs))

	if err := a.cfg.identity.clearGuestFiles(); err != nil {
		return err
	}
	a.clearProbeFiles()
	// Start the node-local cron scheduler from persisted scheduler.db BEFORE
	// signIn so a node reboot during a control-plane outage resumes scheduled
	// cron execution immediately.
	if a.cfg.StateDir != "" {
		a.schedStore, err = nodescheduler.Open(a.cfg.StateDir)
		if err != nil {
			return err
		}
		defer a.schedStore.Close()
		a.scheduler = nodescheduler.NewRunner(nodescheduler.RunnerOptions{
			Store:     a.schedStore,
			IsApplied: a.appliedInstance,
			Dispatch:  a.dispatchLocalCron,
			OnReceipt: a.nudgeReport,
			Now:       a.now,
			Logf:      a.logf,
		})
		schedCtx, stopSched := context.WithCancel(ctx)
		defer func() {
			stopSched()
			a.scheduler.Wait()
		}()
		if count, cerr := a.schedStore.ScheduleCount(); cerr == nil && count > 0 {
			a.logf("node scheduler: loaded %d persisted cron schedule(s)", count)
		}
		go a.scheduler.Run(schedCtx)
	}
	if err := a.signIn(ctx); err != nil || ctx.Err() != nil {
		return err
	}
	wakes := make(chan Wake, 16)
	rtCtx, stopRealtime := context.WithCancel(ctx)
	var bgWG sync.WaitGroup
	defer func() {
		stopRealtime()
		bgWG.Wait()
	}()
	bgWG.Add(4)
	go func() { defer bgWG.Done(); a.jobLoop(rtCtx) }()
	go func() { defer bgWG.Done(); a.probeLoop(rtCtx) }()
	go func() { defer bgWG.Done(); a.runInboxHostServices(rtCtx) }()
	go func() {
		defer bgWG.Done()
		(&Realtime{client: a.client, logf: a.logf, min: time.Second, max: 30 * time.Second}).Run(rtCtx, wakes)
	}()

	pull := time.NewTicker(a.cfg.PullInterval)
	defer pull.Stop()
	report := time.NewTicker(a.cfg.ReportInterval)
	defer report.Stop()
	refresh := time.NewTicker(RefreshInterval)
	defer refresh.Stop()

	if err := a.cycle(ctx); err != nil {
		return err
	}
	for {
		var err error
		select {
		case <-ctx.Done():
			return nil
		case w := <-wakes:
			if w.Connected || w.JobSeq > a.jobSeq {
				if w.JobSeq > a.jobSeq {
					a.jobSeq = w.JobSeq
				}
				select {
				case a.jobWake <- struct{}{}:
				default:
				}
			}
			if w.Connected || w.Seq > a.appliedSeq {
				err = a.cycle(ctx)
			}
		case <-pull.C:
			err = a.cycle(ctx)
		case <-report.C:
			err = a.report(ctx)
		case <-a.reportNow:
			err = a.report(ctx)
		case <-refresh.C:
			if rerr := a.client.Refresh(ctx); rerr != nil && ctx.Err() == nil {
				a.logf("token refresh: %v", rerr)
			}
		}
		for err == nil && a.pullSoon && ctx.Err() == nil {
			a.pullSoon = false
			err = a.cycle(ctx)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
}

// signIn signs in, retrying until it works or ctx ends. A wrong secret or a
// disabled node keeps retrying slowly and never touches desired.json.
func (a *Agent) signIn(ctx context.Context) error {
	backoff := time.Second
	for {
		err := a.client.Login(ctx)
		if err == nil {
			a.state.NodeID = a.client.NodeID()
			a.logf("signed in as node %s", a.cfg.Node)
			return nil
		}
		if ctx.Err() != nil {
			return nil
		}
		wait := backoff
		switch statusOf(err) {
		case http.StatusBadRequest:
			wait = time.Minute
			a.logf("sign-in refused: wrong node name or secret (rotated?); keeping desired.json, retrying in %s", wait)
		case http.StatusForbidden:
			wait = time.Minute
			a.logf("sign-in refused: the node is disabled; keeping desired.json, retrying in %s", wait)
		case http.StatusTooManyRequests:
			var api *APIError
			if errors.As(err, &api) && api.RetryAfter > 0 {
				wait = api.RetryAfter
			}
			a.logf("sign-in rate limited; retrying in %s", wait)
		default:
			a.logf("sign-in: %v; retrying in %s", err, wait)
			backoff = min(backoff*2, 30*time.Second)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// cycle is one reconcile followed by a report (the report carries each
// app's phase, which a pull can change without a write).
func (a *Agent) cycle(ctx context.Context) error {
	_, err := a.reconcile(ctx)
	if err != nil {
		if IsRefusal(err) {
			return err
		}
		a.state.LastError = err.Error()
		a.logf("pull: %v; desired.json left unchanged", err)
		a.saveState()
		if codeOf(err) == "desired_unavailable" {
			// A restarted control plane serves documents once every recent
			// node has reported what it runs (docs/agent-api.md).
			return a.report(ctx)
		}
		return nil
	}
	return a.report(ctx)
}

func (a *Agent) saveState() {
	if err := saveState(a.cfg.StateDir, a.cfg.StatePath(), a.state); err != nil {
		a.logf("writing %s: %v", a.cfg.StatePath(), err)
	}
}

// checkEnvelope checks the whole snapshot before an omitted app can be treated as removed.
func checkEnvelope(d *dropapi.Desired) error {
	switch {
	case d.Schema != dropapi.DesiredSchema:
		return errors.New("unsupported desired document schema")
	case !dropapi.HostIDPattern.MatchString(d.HostID) || !dropapi.NodeNamePattern.MatchString(d.Node) || d.NodeID == "":
		return errors.New("invalid desired document identity")
	case d.State != "active" && d.State != "draining":
		return errors.New("invalid desired document state")
	case d.DesiredSeq < 1 || d.DesiredSeq > appspec.MaxDeploymentSeq:
		return errors.New("invalid desired sequence")
	case d.Apps == nil || d.Rejected == nil:
		return errors.New("desired document needs apps and rejected arrays")
	}
	if err := checkProbeJobs(d.Probes); err != nil {
		return err
	}
	hash, err := d.ComputeContentHash()
	if err != nil || hash != d.ContentHash {
		return errors.New("desired document content hash mismatch")
	}
	seen := map[string]bool{}
	for i, app := range d.Apps {
		if !appspec.AppIDPattern.MatchString(app.AppID) || (i > 0 && d.Apps[i-1].AppID >= app.AppID) {
			return errors.New("desired apps must have unique, sorted Drop app IDs")
		}
		seen[app.AppID] = true
	}
	for i, app := range d.Rejected {
		if !appspec.AppIDPattern.MatchString(app.AppID) || seen[app.AppID] || (i > 0 && d.Rejected[i-1].AppID >= app.AppID) {
			return errors.New("rejected apps must have unique, sorted Drop app IDs separate from apps")
		}
	}
	return nil
}

// reconcile pulls the whole desired document and, when the rendered file
// differs from desired.json, writes it. Any failure before the write leaves
// desired.json untouched.
func (a *Agent) reconcile(ctx context.Context) (wrote bool, err error) {
	d, err := a.client.Desired(ctx)
	if err != nil {
		if codeOf(err) == "node_disabled" {
			return false, errors.New("the node is disabled; keeping desired.json as it is")
		}
		return false, err
	}
	if d.HostID != a.hostID {
		return false, &Refusal{Message: fmt.Sprintf("the server's node %s is for host %q but this host is %q; check the node host_id", d.Node, d.HostID, a.hostID)}
	}
	a.state.LastPullAt = a.now().UTC().Format(time.RFC3339)
	// Probe jobs need nothing from desired.json; they run beside it.
	a.probes.set(d.Probes)

	current, err := readOptional(a.cfg.Desired)
	if err != nil {
		return false, err
	}
	previous := map[string]bool{}
	if current != nil {
		ids, err := render.ForeignAppIDs(current)
		if err != nil {
			return false, &Refusal{Message: fmt.Sprintf("%s is not a nibrunner desired document: %v", a.cfg.Desired, err)}
		}
		if len(ids) > 0 {
			return false, foreignRefusal(a.cfg.Desired, ids)
		}
		for _, id := range docAppIDs(current) {
			previous[id] = true
		}
	}

	var (
		apps    []render.App
		keep    []string
		intents []appIntent
		used    = map[secretKey]bool{}
		phases  = map[string]StateApp{}
	)
	fail := func(id, deployment, phase, message string) {
		intents = append(intents, appIntent{AppID: id, DeploymentID: deployment, AgentPhase: phase, Message: message})
		st := StateApp{AppID: id, DeploymentID: deployment, Phase: phase, Message: message}
		if previous[id] {
			keep = append(keep, id)
		}
		phases[id] = st
	}
	for _, r := range d.Rejected {
		fail(r.AppID, "", "failed", "The server rejected this app's configuration.")
	}
	hostApps := map[string]dropapi.DesiredApp{}
	localOnly := map[string]bool{}
	schedApps := make([]nodescheduler.SyncApp, 0, len(d.Apps))
	prevWake := map[string]wakebroker.HostEntry{}
	nextWake := map[string]wakebroker.HostEntry{}
	if a.cfg.WakeHosts != "" {
		if wf, werr := wakebroker.ReadHostsFile(a.cfg.WakeHosts); werr == nil {
			for _, e := range wf.Apps {
				prevWake[e.AppID] = e
			}
		}
	}
	for _, app := range d.Apps {
		id := app.AppID
		localOnly[id] = app.LocalOnly || app.S3Blocked
		if app.Handoff < 0 || (app.Handoff > 0 && app.DesiredState != appspec.StateStopped) {
			fail(id, app.DeploymentID, "failed", "refused on the node: a handoff needs desiredState stopped")
			continue
		}
		if app.PrivateRoute != nil && !a.cfg.PrivateIngress {
			fail(id, app.DeploymentID, "failed", "Private app ingress is disabled on this node.")
			continue
		}
		if !app.Limits.Valid() {
			fail(id, app.DeploymentID, "failed", "refused on the node: invalid host services limits")
			continue
		}
		if app.ManagedCrew && !app.LocalOnly && !a.cfg.HostServices {
			fail(id, app.DeploymentID, "failed", "Platform storage needs the node S3 proxy.")
			continue
		}
		if a.cfg.HostServices && app.ManagedCrew && !app.LocalOnly {
			app.HostS3 = true
		}
		if app.Handoff > 0 {
			a.jobs.CancelApp(id)
		}
		if !appspec.AppIDPattern.MatchString(id) || !appspec.DeploymentIDOK(id, app.DeploymentID) {
			fail(id, app.DeploymentID, "failed", "refused on the node: invalid app or deployment id")
			continue
		}
		if len(app.Secrets) > appspec.MaxEnvEntries {
			fail(id, app.DeploymentID, "failed", "refused on the node: too many secrets")
			continue
		}
		badSecret := ""
		for _, s := range app.Secrets {
			if reason := appspec.CheckAppEnvName(s.Name, app.ManagedCrew); reason != "" {
				badSecret = reason
				break
			}
		}
		if badSecret != "" {
			fail(id, app.DeploymentID, "failed", cut("refused on the node: "+badSecret, dropapi.MaxReportMessage))
			continue
		}
		if err := a.stager.Stage(ctx, app.Release); err != nil {
			fail(id, app.DeploymentID, "staging_failed", cut(err.Error(), dropapi.MaxReportMessage))
			continue
		}
		values, err := a.secrets.Resolve(ctx, id, app.DeploymentID, app.Secrets)
		if err != nil {
			fail(id, app.DeploymentID, "secret_failed", cut(err.Error(), dropapi.MaxReportMessage))
			continue
		}
		for _, s := range app.Secrets {
			used[secretKey{app.DeploymentID, s.Parameter, s.Version}] = true
		}
		renderApp := app.RenderApp(values)
		if a.cfg.WakeHosts != "" && app.WakeStream && app.DesiredState != appspec.StateStopped {
			sec := prevWake[id].Secret
			if len(sec) < 16 {
				sec, err = wakebroker.GenerateSecret()
				if err != nil {
					fail(id, app.DeploymentID, "failed", "refused on the node: could not generate wake secret")
					continue
				}
			}
			renderApp.WakeSecret = sec
			// Register ONLY the platform / private workspace hostname in wake-hosts.json,
			// never public custom domains (Sites, Links, Forms keep custom domains strictly
			// isolated to public serving and return 404 on /.well-known/*).
			var hosts []string
			if app.PrivateRoute != nil && app.PrivateRoute.Hostname != "" {
				hosts = append(hosts, app.PrivateRoute.Hostname)
			} else {
				for _, h := range app.Hostnames {
					if h.Kind == "platform" && h.Hostname != "" {
						hosts = append(hosts, h.Hostname)
					}
				}
			}
			if len(hosts) > 0 {
				nextWake[id] = wakebroker.HostEntry{AppID: id, Hostnames: hosts, Secret: sec}
			}
		}
		apps = append(apps, renderApp)
		// A stopped app never gains host services; one it already holds is kept
		// while its VM is alive (hostPlan). Include both S3-backed and sign-in-email
		// apps so host-services.json is the sole source of truth for host-services.
		if app.DesiredState != appspec.StateStopped && ((app.HostS3 && !app.S3Blocked) || (app.SignInEmailEnabled && app.CrewOwnerEmail != "") || app.ActionInbox) {
			hostApps[id] = app
		}
		isCustom := app.DeveloperPrivate || app.Release.PrivateKey != ""
		var secretVals []string
		if isCustom {
			for _, v := range values {
				if len(v) >= 4 {
					secretVals = append(secretVals, v)
				}
			}
		}
		intents = append(intents, appIntent{
			AppID:            id,
			DeploymentID:     app.DeploymentID,
			DeveloperPrivate: isCustom,
			SecretValues:     secretVals,
			Stopped:          app.DesiredState == appspec.StateStopped,
			Handoff:          app.Handoff,
		})
		schedApps = append(schedApps, nodescheduler.SyncApp{
			AppID:        id,
			DeploymentID: app.DeploymentID,
			Active:       app.DesiredState != appspec.StateStopped,
			Handoff:      app.Handoff,
			Schedules:    app.Schedules,
		})
		phases[id] = StateApp{AppID: id, DeploymentID: app.DeploymentID, Phase: "rendered"}
	}
	a.secrets.Forget(used)

	rep, repErr := readReported(a.cfg.Reported)
	if repErr != nil {
		a.logf("%v", repErr)
	}
	if rep != nil && rep.HostID != a.hostID {
		rep = nil
	}
	sort.Strings(keep)
	out, err := render.Render(render.Input{HostID: a.hostID, DesiredSeq: d.DesiredSeq, Apps: apps, Keep: keep, Deleted: d.Deleted, Previous: current, Limits: a.limits(rep)})
	if err != nil {
		var rerr *render.Error
		if errors.As(err, &rerr) && (rerr.Code == render.CodeForeignEntries || rerr.Code == render.CodeHostMismatch ||
			rerr.Code == render.CodeInvalidPrevious || rerr.Code == render.CodeUnsupportedEntries) {
			return false, &Refusal{Message: fmt.Sprintf("%s: %v", a.cfg.Desired, err)}
		}
		return false, fmt.Errorf("render: %w", err)
	}
	for _, r := range out.Rejected {
		msg := cut(fmt.Sprintf("refused on the node: %s %s: %s", r.Code, r.Field, r.Message), dropapi.MaxReportMessage)
		for i := range intents {
			if intents[i].AppID == r.AppID && intents[i].AgentPhase == "" {
				intents[i].AgentPhase, intents[i].Message = "failed", msg
			}
		}
		phases[r.AppID] = StateApp{AppID: r.AppID, DeploymentID: phases[r.AppID].DeploymentID, Phase: "failed", Message: msg}
	}
	for _, id := range keep {
		st := phases[id]
		st.Phase, st.Message = "kept", st.Phase+": "+st.Message
		phases[id] = st
	}
	for _, id := range out.Tombstoned {
		phases[id] = StateApp{AppID: id, Phase: "tombstoned"}
	}

	plan := newHostPlan(hostApps, out.Rejected, keep, localOnly)
	// Before desired.json: a new deployment is known to the proxy when it
	// starts. Every VM counts as alive here; report passes revoke.
	if _, err := a.writeHostApps(plan, nil); err != nil {
		return false, fmt.Errorf("writing %s: %w", HostServicesAppsFile, err)
	}
	if a.cfg.WakeHosts != "" {
		rejectedSet := map[string]bool{}
		for _, r := range out.Rejected {
			rejectedSet[r.AppID] = true
		}
		keepSet := map[string]bool{}
		for _, id := range keep {
			keepSet[id] = true
		}
		wakeEntries := make([]wakebroker.HostEntry, 0, len(nextWake)+len(keep))
		for id, entry := range nextWake {
			if rejectedSet[id] {
				if old, ok := prevWake[id]; ok {
					wakeEntries = append(wakeEntries, old)
				}
				continue
			}
			wakeEntries = append(wakeEntries, entry)
		}
		for id := range keepSet {
			if _, ok := nextWake[id]; !ok {
				if old, ok := prevWake[id]; ok {
					wakeEntries = append(wakeEntries, old)
				}
			}
		}
		if err := wakebroker.WriteHostsFile(a.cfg.WakeHosts, wakeEntries); err != nil {
			return false, fmt.Errorf("writing %s: %w", a.cfg.WakeHosts, err)
		}
	}

	currentHash := ""
	if current != nil {
		currentHash, _ = render.ContentHash(current)
	}
	if currentHash != out.ContentHash {
		if err := writeDesired(a.cfg.Desired, a.cfg.BackupPath(), current, out.Document); err != nil {
			if a.host != nil {
				_, _ = a.writeHostApps(*a.host, nil)
			}
			return false, fmt.Errorf("writing %s: %w", a.cfg.Desired, err)
		}
		wrote = true
		a.writtenRevision = out.Revision
		a.state.LastWriteAt = a.now().UTC().Format(time.RFC3339)
		a.logf("wrote %s revision %s (%d apps, %d kept, %d tombstoned, %d refused)", a.cfg.Desired, out.Revision, len(apps), len(keep), len(out.Tombstoned), len(out.Rejected))
	} else {
		a.writtenRevision = docField(current, "revision")
		if rep != nil && rep.AcceptedRevision != nil && *rep.AcceptedRevision == a.writtenRevision && a.writtenRevision != "" {
			keepSHAs := make(map[string]bool, len(d.Apps))
			for _, app := range d.Apps {
				if app.Release.SHA256 != "" {
					keepSHAs[app.Release.SHA256] = true
				}
			}
			for _, sha := range docArtifactSHAs(out.Document) {
				keepSHAs[sha] = true
			}
			a.stager.Prune(keepSHAs)
		}
	}
	if a.schedStore != nil {
		keepSched := append([]string(nil), keep...)
		for _, r := range out.Rejected {
			keepSched = append(keepSched, r.AppID)
		}
		if refused, serr := a.schedStore.Sync(schedApps, keepSched, a.now()); serr != nil {
			a.logf("node scheduler: syncing schedules: %v", serr)
		} else {
			for id, reason := range refused {
				a.logf("node scheduler: refused schedules for %s: %s", id, reason)
			}
		}
		if a.scheduler != nil {
			for _, sa := range schedApps {
				if !sa.Active || sa.Handoff > 0 {
					a.scheduler.CancelApp(sa.AppID)
				}
			}
			for _, id := range out.Tombstoned {
				a.scheduler.CancelApp(id)
			}
			a.scheduler.Notify()
		}
	}
	a.deleted = d.Deleted
	a.appliedSeq, a.appliedHash = d.DesiredSeq, d.ContentHash
	a.intents = intents
	a.host = &plan
	a.state.NodeID = a.client.NodeID()
	a.state.LastSeq, a.state.LastDesiredHash = d.DesiredSeq, d.ContentHash
	a.state.LastRevision = a.writtenRevision
	a.state.LastContentHash = out.ContentHash
	a.state.LastError = ""
	a.state.Apps = a.state.Apps[:0]
	for _, st := range phases {
		a.state.Apps = append(a.state.Apps, st)
	}
	sort.Slice(a.state.Apps, func(i, j int) bool { return a.state.Apps[i].AppID < a.state.Apps[j].AppID })
	a.saveState()
	return wrote, nil
}

// report sends the heartbeat: the host part of reported.json and each app's
// phase.
func (a *Agent) report(ctx context.Context) error {
	rep, err := readReported(a.cfg.Reported)
	if err != nil {
		a.logf("%v", err)
	}
	body := buildReport(a.hostID, a.version, a.appliedSeq, a.intents, rep, a.writtenRevision, a.now())
	if a.readBootID != nil {
		body.BootID = a.readBootID()
	}
	a.fence(body.Apps, rep)
	body.DesiredHash = a.appliedHash
	if current, err := readOptional(a.cfg.Desired); err == nil {
		addHoldings(&body, current, rep, a.now())
	}
	body.Tunnel = a.cfg.TunnelID
	if body.Nibrunner != nil {
		if body.Nibrunner.Versions == nil {
			body.Nibrunner.Versions = map[string]any{}
		}
		body.Nibrunner.Versions[dropapi.CustomPublicIngress] = true
		body.Nibrunner.Versions[dropapi.AppManageURLCapability] = true
		body.Nibrunner.Versions[dropapi.AppSupportURLCapability] = true
		body.Nibrunner.Versions[dropapi.ActionInboxCapability] = true
		if a.schedStore != nil {
			body.Nibrunner.Versions[dropapi.NodeSchedulerCapability] = true
		}
		if a.cfg.PrivateIngress {
			body.Nibrunner.Versions["privateIngress"] = true
		}
		if a.probeReady != nil && a.probeReady(ctx) {
			body.Nibrunner.Versions[dropapi.ManifestProbeCapability] = true
		}
		if a.cfg.NibrunnerMetricsURL != "" {
			body.Nibrunner.Metrics = scrapeNibrunnerMetrics(ctx, a.cfg.NibrunnerMetricsURL)
		}
	}
	body.Probes = a.probes.answers()
	if a.schedStore != nil {
		receipts, rerr := a.schedStore.PendingReceipts(dropapi.MaxReportCronReceipts)
		if rerr != nil {
			a.logf("node scheduler: reading pending receipts: %v", rerr)
		} else {
			body.CronReceipts = receipts
		}
	}
	body.Deleted = confirmedVolumeRemovals(a.deleted, rep, a.hostID, a.writtenRevision)
	logs := filepath.Join(filepath.Dir(a.cfg.Reported), "logs")
	if a.httpMetrics == nil {
		a.httpMetrics = newHTTPMetricsCollector(a.now())
	}
	if a.runtimeMetrics == nil {
		a.runtimeMetrics = newRuntimeMetricsCollector(a.now())
	}
	stoppedByApp := make(map[string]bool, len(a.intents))
	for _, intent := range a.intents {
		if intent.Stopped {
			stoppedByApp[intent.AppID] = true
		}
	}
	for i := range body.Apps {
		app := &body.Apps[i]
		if !app.Tombstone && app.DeploymentID != "" && !stoppedByApp[app.AppID] {
			app.HTTPMetrics = a.httpMetrics.Read(logs, app.AppID, app.DeploymentID)
			app.RuntimeMetrics = a.runtimeMetrics.Read(logs, app.AppID, app.DeploymentID)
		}
	}
	for _, intent := range a.intents {
		if !intent.DeveloperPrivate {
			continue
		}
		for i := range body.Apps {
			app := &body.Apps[i]
			if !app.Tombstone && app.AppID == intent.AppID && app.DeploymentID == intent.DeploymentID {
				app.LogTail = developerLogTail(logs, app.AppID, app.DeploymentID, intent.SecretValues)
				break
			}
		}
	}
	if usage := hostUsage(filepath.Join(a.cfg.StateDir, HostServicesUsageFile)); len(usage) > 0 {
		for i := range body.Apps {
			if body.Apps[i].Tombstone {
				continue
			}
			if u := usage[body.Apps[i].DeploymentID]; u != nil && body.Apps[i].DeploymentID != "" {
				body.Apps[i].Usage = u
			}
		}
	}
	body.HostServices = hostServicesReport(a.cfg.HostServices, a.cfg.HostServicesSocket, filepath.Join(a.cfg.StateDir, HostServicesUsageFile))
	pushedInbox, moreInbox := a.inboxPushes.takeBatch()
	if len(pushedInbox) > 0 {
		body.InboxSnapshots = pushedInbox
	}
	pushedWakes, moreWakes := a.wakeRings.takeBatch()
	if len(pushedWakes) > 0 {
		body.WakeRings = pushedWakes
	}
	res, err := a.client.Report(ctx, body)
	if err != nil {
		if statusOf(err) == http.StatusConflict && codeOf(err) == "host_mismatch" {
			return &Refusal{Message: fmt.Sprintf("the server says this host (%s) is not node %s's host; stopping", a.hostID, a.cfg.Node)}
		}
		if ctx.Err() == nil {
			a.logf("report: %v", err)
		}
		return nil
	}
	if len(pushedInbox) > 0 {
		hasMore := a.inboxPushes.ack(pushedInbox, res.AcceptedInbox)
		if hasMore || moreInbox {
			a.nudgeReport()
		}
	}
	if len(pushedWakes) > 0 {
		hasMore := a.wakeRings.ack(pushedWakes, res.AcceptedWakeRings)
		if hasMore || moreWakes {
			a.nudgeReport()
		}
	}
	if a.schedStore != nil && len(res.AcceptedCronReceipts) > 0 {
		if err := a.schedStore.AckReceipts(res.AcceptedCronReceipts); err != nil {
			a.logf("node scheduler: acknowledging receipts: %v", err)
		} else if len(body.CronReceipts) >= dropapi.MaxReportCronReceipts {
			a.nudgeReport()
		}
	}
	a.state.LastReportAt = a.now().UTC().Format(time.RFC3339)
	if res.DesiredSeq > a.appliedSeq {
		a.pullSoon = true
	}
	return nil
}

func (a *Agent) nudgeReport() {
	if a.reportNow == nil {
		return
	}
	select {
	case a.reportNow <- struct{}{}:
	default:
	}
}
