package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/render"
)

const defaultBootIDPath = "/proc/sys/kernel/random/boot_id"

// readBootIDFile reads and trims the Linux kernel boot UUID from path.
// Returns empty string when unavailable (non-Linux or unreadable) or invalid.
func readBootIDFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(string(data))
	if id == "" || !dropapi.BootIDPattern.MatchString(id) {
		return ""
	}
	return id
}

// nibReported is the part of nibrunner's reported.json the agent reads.
// Everything else (cron with its tenant environment, checkpoints, exports,
// restart details) is never decoded, so it can
// never reach a report.
type nibReported struct {
	HostID           string          `json:"hostId"`
	State            string          `json:"state"`
	ReportedAt       string          `json:"reportedAt"`
	AcceptedRevision *string         `json:"acceptedRevision"`
	AcceptedDigest   *string         `json:"acceptedDigest"`
	Capacity         json.RawMessage `json:"capacity"`
	Allocatable      json.RawMessage `json:"allocatable"`
	Versions         json.RawMessage `json:"versions"`
	Volumes          []struct {
		AppID       string                `json:"appId"`
		VolumeID    string                `json:"volumeId"`
		Usage       *dropapi.VolumeUsage  `json:"usage"`
		SizeBytes   int64                 `json:"sizeBytes"`
		LocalResize *render.ResizeReceipt `json:"localResize"`
		State       string                `json:"state"`
	} `json:"volumes"`
	Instances []nibInstance `json:"instances"`
}

type guestCompute struct {
	UsedBytes  *uint64 `json:"memoryUsedBytes"`
	TotalBytes uint64  `json:"memoryTotalBytes"`
	MeasuredAt string  `json:"measuredAt"`
}

type nibTenantMemory struct {
	WorkingSetBytes     uint64 `json:"workingSetBytes"`
	WindowPeakBytes     uint64 `json:"windowPeakBytes"`
	DeploymentPeakBytes uint64 `json:"deploymentPeakBytes"`
	LimitBytes          uint64 `json:"limitBytes"`
	OOMKills            uint64 `json:"oomKills"`
	ThrashKills         uint64 `json:"thrashKills"`
	MajorFaults         uint64 `json:"majorFaults"`
	ActiveSampleSeconds uint64 `json:"activeSampleSeconds"`
	MeasuredAt          string `json:"measuredAt"`
}

type nibInstance struct {
	Compute      *guestCompute         `json:"compute"`
	Memory       *nibTenantMemory      `json:"memory"`
	AwakeCounter *dropapi.AwakeCounter `json:"awakeCounter"`
	LastHook     *dropapi.HookResult   `json:"lastHook"`
	AppID        string                `json:"appId"`
	DeploymentID string                `json:"deploymentId"`
	State        string                `json:"state"`
	RestartCount int                   `json:"restartCount"`
	LastExitCode *int                  `json:"lastExitCode"`
	ConvergedAt  *string               `json:"convergedAt"`
}

type nibCapacity struct {
	VCPUCount  *int64 `json:"vcpuCount"`
	MemoryMib  *int64 `json:"memoryMib"`
	CacheBytes *int64 `json:"cacheBytes"`
}

// readReported reads reported.json. It returns nil (no error) when the file
// is missing.
func readReported(path string) (*nibReported, error) {
	data, err := readOptional(path)
	if err != nil || data == nil {
		return nil, err
	}
	if len(data) > 16<<20 {
		return nil, fmt.Errorf("%s is larger than 16 MiB", path)
	}
	var r nibReported
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("%s is not a nibrunner report", path)
	}
	return &r, nil
}

// capacity returns nibrunner's static host capacity vCPU and memory (falling
// back to allocatable when capacity is absent), or zeros when unknown.
func (r *nibReported) capacity() (vcpu, memoryMib int) {
	if r == nil {
		return 0, 0
	}
	var c nibCapacity
	if json.Unmarshal(r.Capacity, &c) == nil && c.VCPUCount != nil && c.MemoryMib != nil {
		return int(max(*c.VCPUCount, 0)), int(max(*c.MemoryMib, 0))
	}
	return r.allocatable()
}

// allocatable returns nibrunner's allocatable vCPU and memory, or zeros
// (which skip the check) when unknown.
func (r *nibReported) allocatable() (vcpu, memoryMib int) {
	if r == nil {
		return 0, 0
	}
	var c nibCapacity
	if json.Unmarshal(r.Allocatable, &c) != nil || c.VCPUCount == nil || c.MemoryMib == nil {
		return 0, 0
	}
	return int(max(*c.VCPUCount, 0)), int(max(*c.MemoryMib, 0))
}

// sanitizeCapacity keeps only the three numbers of a capacity object.
func sanitizeCapacity(raw json.RawMessage) map[string]any {
	var c nibCapacity
	if json.Unmarshal(raw, &c) != nil {
		return nil
	}
	out := map[string]any{}
	if c.VCPUCount != nil {
		out["vcpuCount"] = *c.VCPUCount
	}
	if c.MemoryMib != nil {
		out["memoryMib"] = *c.MemoryMib
	}
	if c.CacheBytes != nil {
		out["cacheBytes"] = *c.CacheBytes
	}
	return out
}

// sanitizeVersions keeps only the four version strings, cut to 128 bytes.
func sanitizeVersions(raw json.RawMessage) map[string]any {
	var v map[string]any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	out := map[string]any{}
	if v["deferUntilRequest"] == true {
		out["deferUntilRequest"] = true
	}
	if v["localVolumeResize"] == true {
		out["localVolumeResize"] = true
	}
	if v["cpuQuarterQuota"] == true {
		out["cpuQuarterQuota"] = true
	}
	if v["cpuWeight"] == true {
		out["cpuWeight"] = true
	}
	if v["tenantMemory"] == true {
		out["tenantMemory"] = true
	}
	for _, k := range []string{"agent", "firecracker", "guestImage", "zerofs"} {
		if s, ok := v[k].(string); ok {
			out[k] = cut(s, 128)
		}
	}
	return out
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// hostReport maps nibrunner's host part: state, reportedAt,
// capacity, allocatable and versions only.
func hostReport(r *nibReported) *dropapi.HostReport {
	if r == nil {
		return nil
	}
	return &dropapi.HostReport{
		State:       cut(r.State, 64),
		ReportedAt:  r.ReportedAt,
		Capacity:    sanitizeCapacity(r.Capacity),
		Allocatable: sanitizeCapacity(r.Allocatable),
		Versions:    sanitizeVersions(r.Versions),
	}
}

// appIntent is what the agent wanted for one app at the last reconcile.
type appIntent struct {
	AppID            string
	DeploymentID     string
	DeveloperPrivate bool
	// SecretValues stays in memory only to redact developer log tails.
	SecretValues []string
	// AgentPhase is set when the agent itself failed the app
	// (staging_failed, secret_failed, failed); Message explains it.
	AgentPhase string
	Message    string
	// Stopped and Handoff come from the desired entry: Handoff > 0 asks for
	// a fence once the stopped app's VM is down and its S3 access cut.
	Stopped bool
	Handoff int64
}

// vmView answers, from one reported.json, whether an app's VM is down. It
// answers only for a fresh report of this host that has accepted the
// desired.json the agent last wrote (so NibRunner will not start the VM
// again from an older document); otherwise every VM counts as alive.
type vmView struct {
	settled   bool
	instances map[string]nibInstance
}

func newVMView(r *nibReported, hostID, writtenRevision string, now time.Time) vmView {
	v := vmView{instances: map[string]nibInstance{}}
	if r == nil || r.HostID != hostID || writtenRevision == "" || deref(r.AcceptedRevision) != writtenRevision {
		return v
	}
	at, err := time.Parse(time.RFC3339Nano, r.ReportedAt)
	if err != nil || now.Sub(at) > StaleReport {
		return v
	}
	for _, inst := range r.Instances {
		if _, dup := v.instances[inst.AppID]; dup || (inst.DeploymentID != "" && !appDeploymentOK(inst.AppID, inst.DeploymentID)) {
			return vmView{instances: map[string]nibInstance{}}
		}
		v.instances[inst.AppID] = inst
	}
	v.settled = true
	return v
}

// down reports whether no VM of the app runs: NibRunner lists no instance
// for it, or lists it stopped (stopping is still alive: the terminate hook
// may be syncing).
func (v vmView) down(appID string) bool {
	if !v.settled {
		return false
	}
	inst, ok := v.instances[appID]
	return !ok || inst.State == "stopped"
}

// deploymentDown reports whether the VM of this deployment is gone: the app
// is down, or NibRunner now runs another deployment of it.
func (v vmView) deploymentDown(appID, deploymentID string) bool {
	if !v.settled {
		return false
	}
	inst, ok := v.instances[appID]
	return !ok || inst.State == "stopped" || inst.DeploymentID != deploymentID
}

// hookOutcome is the terminate hook's outcome for a down app, or
// dropapi.FenceNoVM when no terminate hook ran (no VM was running).
func (v vmView) hookOutcome(appID string) string {
	inst, ok := v.instances[appID]
	if ok && inst.LastHook != nil && inst.LastHook.Valid() && inst.LastHook.Event == "terminate" {
		return inst.LastHook.Outcome
	}
	return dropapi.FenceNoVM
}

// nibPhase maps a nibrunner instance state to a report phase (plan 7.7).
func nibPhase(state string) string {
	switch state {
	case "pending", "starting":
		return "starting"
	case "running":
		return "running"
	case "idle":
		return "sleeping"
	case "unhealthy":
		return "unhealthy"
	case "stopping", "stopped":
		return "stopped"
	case "failed":
		return "failed"
	}
	return "unknown"
}

// appReports builds the per-app part of a report from the agent's intents
// and nibrunner's report. writtenRevision is the revision of the
// desired.json the agent last wrote or confirmed.
func appReports(intents []appIntent, r *nibReported, writtenRevision string, now time.Time) []dropapi.AppReport {
	byApp := map[string]nibInstance{}
	usageByApp := map[string]*dropapi.VolumeUsage{}
	resizeByApp := map[string]*dropapi.ResizeObservation{}
	stale := true
	accepted := ""
	if r != nil {
		for _, v := range r.Volumes {
			if v.VolumeID == appspec.VolumeID(v.AppID) && v.LocalResize != nil && v.LocalResize.Valid() {
				resizeByApp[v.AppID] = &dropapi.ResizeObservation{ResizeReceipt: *v.LocalResize, SizeBytes: v.SizeBytes}
			}
			if v.VolumeID == appspec.VolumeID(v.AppID) && v.State == "ready" && v.Usage.Fresh(now) {
				usageByApp[v.AppID] = v.Usage
			}
		}
		for _, inst := range r.Instances {
			byApp[inst.AppID] = inst
		}
		if at, err := time.Parse(time.RFC3339Nano, r.ReportedAt); err == nil && now.Sub(at) <= StaleReport {
			stale = false
		}
		accepted = deref(r.AcceptedRevision)
	}
	out := make([]dropapi.AppReport, 0, len(intents))
	for _, in := range intents {
		// deploymentId is the deployment nibrunner runs (empty until it runs one).
		rep := dropapi.AppReport{AppID: in.AppID}
		if !stale && accepted == writtenRevision && writtenRevision != "" {
			rep.LocalResize = resizeByApp[in.AppID]
			if rep.LocalResize != nil {
				rep.LocalResize.DeploymentID = in.DeploymentID
			}
		}
		inst, seen := byApp[in.AppID]
		switch {
		case in.AgentPhase != "":
			rep.Phase, rep.Message = in.AgentPhase, in.Message
		case r == nil:
			rep.Phase, rep.Message = "unknown", "nibrunner report unavailable"
		case stale:
			rep.Phase, rep.Message = "unknown", "nibrunner report stale"
		case !seen:
			rep.Phase = "pending"
		case in.Stopped && inst.State == "stopped":
			rep.Phase = "stopped"
		case inst.DeploymentID != in.DeploymentID:
			rep.Phase = "deploying"
		default:
			rep.Phase = nibPhase(inst.State)
		}
		if seen {
			rep.RestartCount = max(inst.RestartCount, 0)
			rep.LastExitCode = inst.LastExitCode
			if c := deref(inst.ConvergedAt); c != "" {
				if _, err := time.Parse(time.RFC3339Nano, c); err == nil {
					rep.ConvergedAt = c
				}
			}
			if appDeploymentOK(in.AppID, inst.DeploymentID) {
				rep.DeploymentID = inst.DeploymentID
				if !stale && inst.DeploymentID == in.DeploymentID {
					rep.VolumeUsage = usageByApp[in.AppID]
				}
				if !stale && inst.AwakeCounter.Valid() {
					rep.AwakeCounter = inst.AwakeCounter
				}
				if !stale && inst.DeploymentID == in.DeploymentID {
					rep.Memory = appMemoryTelemetry(inst)
				}
				if inst.LastHook.Valid() {
					rep.LastHook = inst.LastHook
				}
			}
		}
		out = append(out, rep)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AppID < out[j].AppID })
	if len(out) > dropapi.MaxReportApps {
		out = out[:dropapi.MaxReportApps]
	}
	return out
}

func appDeploymentOK(appID, id string) bool { return appspec.DeploymentIDOK(appID, id) }

// buildReport assembles one drop.report/v1.
func buildReport(hostID, version string, seq int64, intents []appIntent, r *nibReported, writtenRevision string, now time.Time) dropapi.Report {
	rep := dropapi.Report{
		Schema:       dropapi.ReportSchema,
		HostID:       hostID,
		AgentVersion: version,
		DesiredSeq:   seq,
	}
	if r != nil && r.HostID != hostID {
		r = nil // another host's report says nothing about this one
	}
	rep.Apps = appReports(intents, r, writtenRevision, now)
	if r != nil {
		rep.AcceptedRevision = cut(deref(r.AcceptedRevision), 128)
		rep.Nibrunner = hostReport(r)
		rep.Nibrunner.GuestMemory = guestMemory(r, now)
	}
	return rep
}

// Only acknowledge the accepted desired revision, after the instance is gone
// and NibRunner reports the volume deleted or no longer lists it.
func confirmedVolumeRemovals(ids []string, r *nibReported, host, revision string) []string {
	if r == nil || revision == "" || r.HostID != host || deref(r.AcceptedRevision) != revision || r.Volumes == nil || r.Instances == nil {
		return nil
	}
	remaining := map[string]bool{}
	for _, v := range r.Volumes {
		if v.State != "deleted" {
			remaining[v.AppID] = true
		}
	}
	for _, i := range r.Instances {
		remaining[i.AppID] = true
	}
	var done []string
	for _, id := range ids {
		if !remaining[id] {
			done = append(done, id)
		}
	}
	return done
}

// heldInstance is one instance of desired.json, read loosely.
type heldInstance struct {
	AppID        string `json:"appId"`
	DeploymentID string `json:"deploymentId"`
	DesiredState string `json:"desiredState"`
}

func heldInstances(doc []byte) map[string]heldInstance {
	var loose struct {
		Instances []heldInstance `json:"instances"`
	}
	out := map[string]heldInstance{}
	if json.Unmarshal(doc, &loose) != nil {
		return out
	}
	for _, i := range loose.Instances {
		if appspec.AppIDPattern.MatchString(i.AppID) {
			out[i.AppID] = i
		}
	}
	return out
}

// liveOf is false only when the node is sure no VM of the app runs or will
// run: desired.json asks for it stopped (or does not name it) and a fresh
// NibRunner report lists no instance of it that is not stopped.
func liveOf(desiredState string, inst nibInstance, seen, fresh bool) bool {
	if desiredState != "" && desiredState != appspec.StateStopped {
		return true
	}
	if !fresh {
		return true
	}
	return seen && inst.State != "stopped"
}

// addHoldings completes a report with what the node holds, so a restarted
// control plane can reconcile with it (docs/agent-api.md "Resume"): each
// app's heldDeploymentId and live, and a tombstone entry for every other
// app of desired.json (before the first successful pull since start, every
// app of desired.json), the ones that may still run first.
func addHoldings(body *dropapi.Report, doc []byte, r *nibReported, now time.Time) {
	if r != nil && r.HostID != body.HostID {
		r = nil
	}
	fresh := false
	byApp := map[string]nibInstance{}
	if r != nil {
		if at, err := time.Parse(time.RFC3339Nano, r.ReportedAt); err == nil && now.Sub(at) <= StaleReport {
			fresh = true
		}
		for _, inst := range r.Instances {
			byApp[inst.AppID] = inst
		}
	}
	held := heldInstances(doc)
	named := map[string]bool{}
	for i := range body.Apps {
		app := &body.Apps[i]
		named[app.AppID] = true
		h := held[app.AppID]
		if appDeploymentOK(app.AppID, h.DeploymentID) {
			app.HeldDeploymentID = h.DeploymentID
		}
		inst, seen := byApp[app.AppID]
		live := liveOf(h.DesiredState, inst, seen, fresh)
		app.Live = &live
	}
	ids := make([]string, 0, len(held))
	for id := range held {
		if !named[id] {
			ids = append(ids, id)
		}
	}
	sort.SliceStable(ids, func(i, j int) bool { return ids[i] < ids[j] })
	// Live tombstones first: when the report is full, the ones that may
	// still run matter most.
	liveOfID := map[string]bool{}
	for _, id := range ids {
		h := held[id]
		inst, seen := byApp[id]
		liveOfID[id] = liveOf(h.DesiredState, inst, seen, fresh)
	}
	sort.SliceStable(ids, func(i, j int) bool { return liveOfID[ids[i]] && !liveOfID[ids[j]] })
	for _, id := range ids {
		h := held[id]
		inst, seen := byApp[id]
		if len(body.Apps) >= dropapi.MaxReportApps {
			break
		}
		live := liveOfID[id]
		entry := dropapi.AppReport{AppID: id, Phase: "unknown", Live: &live, Tombstone: true}
		if appDeploymentOK(id, h.DeploymentID) {
			entry.HeldDeploymentID = h.DeploymentID
		}
		if fresh {
			entry.Phase = "stopped"
			if seen {
				entry.Phase = nibPhase(inst.State)
				if appDeploymentOK(id, inst.DeploymentID) {
					entry.DeploymentID = inst.DeploymentID
				}
			}
		}
		body.Apps = append(body.Apps, entry)
	}
	sort.Slice(body.Apps, func(i, j int) bool { return body.Apps[i].AppID < body.Apps[j].AppID })
}

// computeGuardReady reads the runner's own admission capability from its host report.
func computeGuardReady(rep *nibReported) bool {
	if rep == nil {
		return false
	}
	var v map[string]any
	return json.Unmarshal(rep.Versions, &v) == nil && v["computeGuard"] == true
}
