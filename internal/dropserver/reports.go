package dropserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Reports: POST /api/drop/agent/report (drop.report/v1, dropapi.Report).
//
//  1. The node's in-memory heartbeat is updated (heartbeat.go); its fields
//     are written only when they change or every five minutes.
//  2. Each app report is taken only for an app placed on this node (others
//     are listed as ignored) and written to node_reports only when its
//     phase, message, deployment, restarts, exit code or convergence time
//     changed. A phase change writes an app.phase event with actor_node,
//     except between running, sleeping and starting (an on-request app's
//     ordinary sleep and wake).
//  3. Probe results (probes.go) are written only for this node's pending
//     manifest probe jobs; the waiting request is woken after the commit.
//  4. When nothing changed, the request writes nothing: no transaction runs.
//
// The answer carries the node's current desiredSeq and state, so an agent
// that missed a realtime event pulls again.

// quietPhases are the phases an on-request app moves between all day.
var quietPhases = []string{"running", "sleeping", "starting"}

func serveReport(re *core.RequestEvent, state *agentState) error {
	node, err := agentNode(re, state)
	if err != nil {
		return writeError(re, err)
	}
	body, err := io.ReadAll(http.MaxBytesReader(re.Response, re.Request.Body, dropapi.MaxReportBytes))
	if err != nil {
		return writeError(re, &dropapi.Error{Status: http.StatusRequestEntityTooLarge, Code: dropapi.CodeInvalidRequest, Message: "A report is at most 1 MiB."})
	}
	var report dropapi.Report
	if err := decodeStrict(body, &report); err != nil {
		return writeError(re, &dropapi.Error{Status: http.StatusBadRequest, Code: dropapi.CodeInvalidRequest, Message: "The body must be a drop.report/v1 document."})
	}
	if err := checkReport(&report); err != nil {
		return writeError(re, err)
	}
	if err := checkProbeResults(report.Probes); err != nil {
		return writeError(re, err)
	}
	if report.HostID != node.GetString("host_id") {
		return writeError(re, Conflict(dropapi.CodeHostMismatch, "This report is for another host than the node's: check the agent's node and nibrunner's host id."))
	}
	now := state.clock().UTC()
	nodeFields := reportNodeFields(&report)
	fingerprint := nodeFields.fingerprint()
	writeNode := state.seen(node.Id, fingerprint, now)
	if report.BootID != "" && report.BootID != node.GetString("boot_id") {
		writeNode = true
	}

	var sampleAt int64
	if report.Nibrunner != nil {
		if observed, err := time.Parse(time.RFC3339Nano, report.Nibrunner.ReportedAt); err == nil && !observed.After(now) {
			sampleAt = observed.Unix()
		}
	}
	ingest := func(app core.App, apply bool) (reportOutcome, error) {
		return ingestApps(app, node.Id, report.Apps, now, sampleAt, apply)
	}
	// The nodes are the second source of truth (resume.go): checked first,
	// applied first in the transaction, so ingest sees adopted placements.
	resumed, err := reconcileReport(re.App, state, node, &report, now, false)
	if err != nil {
		return writeError(re, err)
	}
	outcome, err := ingest(re.App, false)
	if err != nil {
		return writeError(re, err)
	}
	// Answers to this node's pending manifest probes (probes.go).
	probeAnswers, err := pendingProbeAnswers(re.App, node.Id, report.Probes)
	if err != nil {
		return writeError(re, err)
	}
	var probesDone []string
	var bootChange *nodeBootChange
	var memory *dropapi.GuestMemory
	if h := report.Nibrunner; h != nil && h.State == "ready" && h.GuestMemory != nil {
		m := h.GuestMemory
		if m.At <= sampleAt && m.At >= now.Unix()-60 && (writeNode || state.shouldPersistMemory(node.Id, *m, now)) {
			memory = m
		}
	}
	applyReport := func(tx core.App) error {
		fresh, err := tx.FindRecordById(dropapi.NodeCollection, node.Id)
		if err != nil {
			return err
		}
		if fresh.GetString("state") == dropapi.NodeDisabled || fresh.TokenKey() != node.TokenKey() {
			return Forbidden("This node no longer has access.")
		}
		if len(report.Deleted) > 0 && int64(fresh.GetInt("desired_seq")) == report.DesiredSeq {
			for _, nib := range report.Deleted {
				if err := waitExec(tx, "DELETE FROM drop_volume_deletions WHERE node={:node} AND nib={:nib}", dbx.Params{"node": node.Id, "nib": nib}); err != nil {
					return err
				}
			}
			if _, err := syncNode(tx, fresh); err != nil {
				return err
			}
		}
		var needSync bool
		if writeNode {
			storedBootID := fresh.GetString("boot_id")
			if report.BootID != "" && storedBootID != "" && storedBootID != report.BootID {
				bootChange = &nodeBootChange{
					previousBootID: storedBootID,
					newBootID:      report.BootID,
				}
				fresh.Set("last_boot_changed_at", now)
			}
			publicCustomBefore := jsonMap(fresh, "versions")[dropapi.CustomPublicIngress] == true
			nodeSchedBefore := jsonMap(fresh, "versions")[dropapi.NodeSchedulerCapability] == true
			cpuWeightBefore := jsonMap(fresh, "versions")["cpuWeight"] == true
			appSupportBefore := jsonMap(fresh, "versions")[dropapi.AppSupportURLCapability] == true
			capacityBefore := normalizedValue(fresh.Get("capacity"))
			allocatableBefore := normalizedValue(fresh.Get("allocatable"))
			nodeFields.apply(fresh, now)
			if err := tx.Save(fresh); err != nil {
				return err
			}
			// An upgraded agent can switch existing custom apps to the public
			// route, adopt proportional CPU weights, or take over node-local cron
			// scheduling without changing placement, volume or deployment ID.
			publicCustomAfter := jsonMap(fresh, "versions")[dropapi.CustomPublicIngress] == true
			nodeSchedAfter := jsonMap(fresh, "versions")[dropapi.NodeSchedulerCapability] == true
			cpuWeightAfter := jsonMap(fresh, "versions")["cpuWeight"] == true
			appSupportAfter := jsonMap(fresh, "versions")[dropapi.AppSupportURLCapability] == true
			capacityChanged := string(capacityBefore) != string(normalizedValue(fresh.Get("capacity")))
			allocFallbackChanged := len(jsonMap(fresh, "capacity")) == 0 && string(allocatableBefore) != string(normalizedValue(fresh.Get("allocatable")))
			needSync = publicCustomBefore != publicCustomAfter || nodeSchedBefore != nodeSchedAfter || cpuWeightBefore != cpuWeightAfter || appSupportBefore != appSupportAfter || capacityChanged || allocFallbackChanged
		}
		if memory != nil {
			if err := saveGuestMemory(tx, node.Id, memory, now); err != nil {
				return err
			}
		}
		if outcome, err = ingest(tx, true); err != nil {
			return err
		}
		if len(probeAnswers) > 0 {
			if probesDone, err = ingestProbeResults(tx, node.Id, probeAnswers); err != nil {
				return err
			}
		}
		if outcome.resizeFinished || needSync {
			fresh, err = tx.FindRecordById(dropapi.NodeCollection, node.Id)
			if err != nil {
				return err
			}
			_, err = syncNode(tx, fresh)
		}
		return err
	}
	var acceptedCron []string
	var acceptedInbox []string
	var inboxNotices []inboxPushNotice
	if len(report.CronReceipts) > 0 || len(report.InboxSnapshots) > 0 || memory != nil || writeNode || outcome.changes > 0 || len(report.Deleted) > 0 || len(probeAnswers) > 0 || resumed.changed {
		resumedInit := resumed
		outcomeInit := outcome
		err = runReportTransaction(re.Request.Context(), re.App, func(tx core.App) error {
			resumed = resumedInit
			outcome = outcomeInit
			acceptedCron = nil
			acceptedInbox = nil
			inboxNotices = nil
			probesDone = nil
			bootChange = nil
			if resumed.changed {
				fresh, err := tx.FindRecordById(dropapi.NodeCollection, node.Id)
				if err != nil {
					return err
				}
				if resumed, err = reconcileReport(tx, state, fresh, &report, now, true); err != nil {
					return err
				}
			}
			if len(report.CronReceipts) > 0 {
				var cerr error
				if acceptedCron, cerr = reconcileCronReceipts(tx, node.Id, report.CronReceipts, now); cerr != nil {
					return cerr
				}
			}
			if len(report.InboxSnapshots) > 0 {
				var ierr error
				if acceptedInbox, inboxNotices, ierr = ingestInboxSnapshots(tx, node.Id, report.InboxSnapshots, now.Unix()); ierr != nil {
					return ierr
				}
			}
			if err := applyReport(tx); err != nil {
				return err
			}
			if resumed.syncAll {
				return syncDesiredSeqs(tx)
			}
			// A fence that committed or aborted a move changes the desired
			// documents of both its nodes; synced last, after any save of
			// this node's record above (moves.go).
			if len(outcome.moveNodes) > 0 {
				return syncDesiredSeqs(tx, outcome.moveNodes...)
			}
			return nil
		})
		if err != nil {
			return writeError(re, err)
		}
		if outcome.moved || resumed.moved {
			nudgeDNS(re.App) // the app's record follows the committed move now
		}
		probeHubOf(re.App).notify(probesDone)
		if writeNode {
			state.persisted(node.Id, fingerprint, now)
		}
		if memory != nil {
			state.memoryPersisted(node.Id, *memory, now)
		}
		for _, notice := range inboxNotices {
			notifyPushInbox(re.App, notice)
		}
	}
	if report.Nibrunner != nil && report.Nibrunner.Metrics != nil {
		state.setHostMetrics(node.Id, report.Nibrunner.Metrics)
	}
	current, err := re.App.FindRecordById(dropapi.NodeCollection, node.Id)
	if err != nil {
		return writeError(re, err)
	}
	processReportIncidents(re.App, current, &report, outcome.incidents, bootChange, now)
	acceptedWakeRings := dispatchReportWakeRings(re.App, node.Id, report.WakeRings)
	state.resumeReported(node.Id, resumed.live)
	state.maybeOpenResume(re.App)
	// Acknowledge any legacy closed grant receipts from un-upgraded agents so
	// they can stop resending them during rollout.
	var closed []string
	for _, r := range report.GrantReceipts {
		if r.Closed {
			closed = append(closed, r.ID)
		}
	}
	return re.JSON(http.StatusOK, dropapi.ReportResult{
		ClosedGrants:         closed,
		AcceptedCronReceipts: acceptedCron,
		AcceptedInbox:        acceptedInbox,
		AcceptedWakeRings:    acceptedWakeRings,
		DesiredSeq:           int64(current.GetInt("desired_seq")),
		State:                current.GetString("state"),
		Accepted:             outcome.accepted,
		Ignored:              outcome.ignored,
	})
}

func checkReportWakeRings(rings []dropapi.WakeRingReport) error {
	if len(rings) > dropapi.MaxReportWakeRings {
		return reportInvalid("wakeRings", "Too many wake rings in one report.")
	}
	seen := make(map[string]bool, len(rings))
	for _, wr := range rings {
		if !appspec.AppIDPattern.MatchString(wr.AppID) || seen[wr.AppID] {
			return reportInvalid("wakeRings", "Each wake ring must name a unique Drop app ID.")
		}
		seen[wr.AppID] = true
		if !appspec.DeploymentIDOK(wr.AppID, wr.DeploymentID) {
			return reportInvalid("wakeRings", "Invalid wake ring deployment ID.")
		}
		if wr.Count < 1 || wr.Count > 100000 {
			return reportInvalid("wakeRings", "Invalid wake ring count.")
		}
		if len(wr.Topic) > dropapi.MaxWakeRingTopicBytes {
			return reportInvalid("wakeRings", "Wake ring topic exceeds length limit.")
		}
		for i := 0; i < len(wr.Topic); i++ {
			c := wr.Topic[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
				return reportInvalid("wakeRings", "Invalid wake ring topic characters.")
			}
		}
	}
	return nil
}

// dispatchReportWakeRings verifies that each reported doorbell ring belongs to
// an active app placed on nodeID with a matching deployment ID, then enqueues
// owner Web Push delivery without acquiring any SQLite write lock.
func dispatchReportWakeRings(app core.App, nodeID string, rings []dropapi.WakeRingReport) []string {
	if len(rings) == 0 {
		return nil
	}
	placements, err := app.FindRecordsByFilter("placements", "node = {:node}", "", 0, 0, dbx.Params{"node": nodeID})
	if err != nil {
		return nil
	}
	placedByNib := make(map[string]*core.Record, len(placements))
	for _, p := range placements {
		if a, err := app.FindRecordById("apps", p.GetString("app")); err == nil && !a.GetBool("archived") && !a.GetBool("deleting") {
			placedByNib[a.GetString("nib_app_id")] = a
		}
	}
	accepted := make([]string, 0, len(rings))
	for _, wr := range rings {
		accepted = append(accepted, wr.AppID)
		appRec := placedByNib[wr.AppID]
		if appRec == nil {
			continue
		}
		if deploymentID(appRec) != wr.DeploymentID {
			continue
		}
		notifyPushDoorbell(app, appRec, wr.Topic, wr.Count)
	}
	return accepted
}

func reportInvalid(field, message string) *dropapi.Error {
	return Invalid(field, message)
}

var reportTxRetryBackoffs = []time.Duration{50 * time.Millisecond, 150 * time.Millisecond}

// runReportTransaction executes fn inside a fresh SQLite transaction, retrying
// bounded transient SQLITE_BUSY errors from a clean transaction boundary so
// node reports ride out brief external writer locks (e.g. Litestream).
func runReportTransaction(ctx context.Context, app core.App, fn func(tx core.App) error) error {
	return retryBusyTransaction(ctx, reportTxRetryBackoffs, func() error {
		return app.RunInTransaction(fn)
	})
}

func retryBusyTransaction(ctx context.Context, backoffs []time.Duration, run func() error) error {
	var err error
	for attempt := 0; ; attempt++ {
		err = run()
		if err == nil || !isSQLiteBusyError(err) || attempt >= len(backoffs) {
			return err
		}
		timer := time.NewTimer(backoffs[attempt])
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
	}
}

// cleanMessage cuts a message to MaxReportMessage characters and replaces
// control characters (but newlines and tabs) with spaces.
func cleanMessage(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	s = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.TrimSpace(s))
	if utf8.RuneCountInString(s) > dropapi.MaxReportMessage {
		s = string([]rune(s)[:dropapi.MaxReportMessage])
	}
	return s
}

func shortText(s string, max int) bool {
	if len(s) > max || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// checkReport validates a report and cleans its messages in place.
func checkReport(r *dropapi.Report) error {
	if r.Schema != dropapi.ReportSchema {
		return reportInvalid("schema", "schema must be "+dropapi.ReportSchema+".")
	}
	if !dropapi.HostIDPattern.MatchString(r.HostID) {
		return reportInvalid("hostId", "hostId is not a nibrunner host id.")
	}
	if !dropapi.AgentVersionPattern.MatchString(r.AgentVersion) {
		return reportInvalid("agentVersion", "agentVersion must be 1-64 letters, digits, '.', '_', '+' or '-'.")
	}
	if r.DesiredSeq < 0 || r.DesiredSeq > appspec.MaxDeploymentSeq {
		return reportInvalid("desiredSeq", "desiredSeq is out of range.")
	}
	if !shortText(r.AcceptedRevision, 128) {
		return reportInvalid("acceptedRevision", "acceptedRevision is at most 128 characters.")
	}
	if r.BootID != "" && !dropapi.BootIDPattern.MatchString(r.BootID) {
		return reportInvalid("boot_id", "boot_id must be 1-128 letters, digits, '.', '_' or '-'.")
	}
	if r.DesiredHash != "" && !appspec.SHA256Pattern.MatchString(r.DesiredHash) {
		return reportInvalid("desiredHash", "desiredHash is a desired document's contentHash (64 lower-case hex).")
	}
	if r.Tunnel != "" && !dropapi.TunnelIDPattern.MatchString(r.Tunnel) {
		return reportInvalid("tunnel", "tunnel is a lower-case Cloudflare Tunnel ID.")
	}
	if h := r.Nibrunner; h != nil {
		if !shortText(h.State, 32) || !shortText(h.ReportedAt, 40) {
			return reportInvalid("nibrunner", "nibrunner state and reportedAt are short text.")
		}
		if m := h.GuestMemory; m != nil && (m.At <= 0 || m.RunningVMs < 0 || m.RunningVMs > dropapi.MaxReportApps || m.UsedMiB < 0 || m.UsedMiB > 1<<30 || m.CommittedMiB < 0 || m.CommittedMiB > 1<<30 || (m.RunningVMs == 0 && (m.UsedMiB != 0 || m.CommittedMiB != 0))) {
			return reportInvalid("nibrunner.guestMemory", "Invalid guest memory measurement.")
		}
		if !h.Metrics.Valid() {
			return reportInvalid("nibrunner.metrics", "Invalid host capacity metrics.")
		}
		h.Message = cleanMessage(h.Message)
		for name, value := range map[string]map[string]any{"capacity": h.Capacity, "allocatable": h.Allocatable, "versions": h.Versions} {
			if raw, err := json.Marshal(value); err != nil || len(raw) > 2048 {
				return reportInvalid("nibrunner."+name, "nibrunner."+name+" is at most 2 KiB of JSON.")
			}
		}
	}
	if len(r.Deleted) > dropapi.MaxReportApps {
		return reportInvalid("deleted", "Too many volume acknowledgements.")
	}
	for _, nib := range r.Deleted {
		if !appspec.AppIDPattern.MatchString(nib) {
			return reportInvalid("deleted", "Invalid app ID.")
		}
	}
	if len(r.Apps) > dropapi.MaxReportApps {
		return reportInvalid("apps", fmt.Sprintf("A report has at most %d apps.", dropapi.MaxReportApps))
	}
	seen := map[string]bool{}
	for i := range r.Apps {
		a := &r.Apps[i]
		field := "apps[" + strconv.Itoa(i) + "]"
		if !appspec.AppIDPattern.MatchString(a.AppID) || seen[a.AppID] {
			return reportInvalid(field+".appId", "Each appId is a Drop app id, at most once.")
		}
		seen[a.AppID] = true
		if a.DeploymentID != "" && !appspec.DeploymentIDOK(a.AppID, a.DeploymentID) {
			return reportInvalid(field+".deploymentId", "deploymentId must be <appId>-dep-<n> or empty.")
		}
		if a.HeldDeploymentID != "" && !appspec.DeploymentIDOK(a.AppID, a.HeldDeploymentID) {
			return reportInvalid(field+".heldDeploymentId", "heldDeploymentId must be <appId>-dep-<n> or empty.")
		}
		if a.Tombstone && (a.Fence != nil || a.LocalResize != nil || a.Usage != nil || a.FirstRun != nil || a.LogTail != "" || a.AwakeCounter != nil || a.VolumeUsage != nil || a.HTTPMetrics != nil || a.Memory != nil || a.RuntimeMetrics != nil) {
			return reportInvalid(field+".tombstone", "A tombstone entry only states what the node holds.")
		}
		if !slices.Contains(dropapi.ReportPhases, a.Phase) {
			return reportInvalid(field+".phase", "phase must be one of "+strings.Join(dropapi.ReportPhases, ", ")+".")
		}
		if a.RestartCount < 0 || a.RestartCount > 1<<30 {
			return reportInvalid(field+".restartCount", "restartCount is out of range.")
		}
		if a.LastExitCode != nil && (*a.LastExitCode < -1<<31 || *a.LastExitCode > 1<<31-1) {
			return reportInvalid(field+".lastExitCode", "lastExitCode is out of range.")
		}
		if r := a.LocalResize; r != nil && (!r.Valid() || !appspec.DeploymentIDOK(a.AppID, r.DeploymentID) || r.SizeBytes < 0 || r.SizeBytes > int64(appspec.MaxDiskMiB)*appspec.MiB) {
			return reportInvalid(field+".localResize", "Invalid disk resize receipt.")
		}
		if a.VolumeUsage != nil && !a.VolumeUsage.Valid() {
			return reportInvalid(field+".volumeUsage", "Invalid guest filesystem measurement.")
		}
		if !a.AwakeCounter.Valid() {
			return reportInvalid(field+".awakeCounter", "Billable seconds must be between zero and measured seconds.")
		}
		if !a.LastHook.Valid() {
			return reportInvalid(field+".lastHook", "Invalid lifecycle hook result.")
		}
		if f := a.Fence; f != nil && (f.Seq < 1 || f.Seq > appspec.MaxDeploymentSeq ||
			!slices.Contains([]string{"ok", "error", "timeout", "unreachable", dropapi.FenceNoVM}, f.HookOutcome)) {
			return reportInvalid(field+".fence", "A fence names a positive handoff seq and a hook outcome (ok, error, timeout, unreachable or none).")
		}
		if !shortText(a.ConvergedAt, 40) {
			return reportInvalid(field+".convergedAt", "convergedAt is at most 40 characters.")
		}
		if err := checkHostUsage(a, field); err != nil {
			return err
		}
		if !a.FirstRun.Valid() {
			return reportInvalid(field+".firstRun", "Invalid first-run action.")
		}
		if !a.HTTPMetrics.Valid() || (a.HTTPMetrics != nil && a.HTTPMetrics.DeploymentID != "" && !appspec.DeploymentIDOK(a.AppID, a.HTTPMetrics.DeploymentID)) {
			return reportInvalid(field+".httpMetrics", "Invalid HTTP metrics counters.")
		}
		if !a.Memory.Valid() || (a.Memory != nil && a.Memory.DeploymentID != "" && !appspec.DeploymentIDOK(a.AppID, a.Memory.DeploymentID)) {
			return reportInvalid(field+".memory", "Invalid app memory telemetry.")
		}
		if !a.RuntimeMetrics.Valid() || (a.RuntimeMetrics != nil && a.RuntimeMetrics.DeploymentID != "" && !appspec.DeploymentIDOK(a.AppID, a.RuntimeMetrics.DeploymentID)) {
			return reportInvalid(field+".runtimeMetrics", "Invalid runtime metrics counters.")
		}
		if len(a.LogTail) > 1024 {
			return reportInvalid(field+".logTail", "A log tail is at most 1024 bytes.")
		}
		a.Message = cleanMessage(a.Message)
	}
	if !r.HostServices.Valid() {
		return reportInvalid("hostServices", "Invalid host services telemetry.")
	}
	if err := checkCronReceipts(r.CronReceipts); err != nil {
		return err
	}
	if err := checkReportInboxSnapshots(r.InboxSnapshots); err != nil {
		return err
	}
	if err := checkReportWakeRings(r.WakeRings); err != nil {
		return err
	}
	return nil
}

// nodeFields are the nodes fields a report sets.
type nodeFields struct {
	AgentVersion     string `json:"agent_version"`
	AcceptedRevision string `json:"accepted_revision"`
	BootID           string `json:"boot_id,omitempty"`
	TunnelID         string `json:"tunnel_id"`
	HostState        string `json:"host_state"`
	ReportedAt       string `json:"reported_at"`
	Capacity         any    `json:"capacity"`
	Allocatable      any    `json:"allocatable"`
	Versions         any    `json:"versions"`
	hasHost          bool
}

func reportNodeFields(r *dropapi.Report) nodeFields {
	f := nodeFields{AgentVersion: r.AgentVersion, AcceptedRevision: r.AcceptedRevision, BootID: r.BootID, TunnelID: r.Tunnel}
	if h := r.Nibrunner; h != nil {
		f.hasHost = true
		f.HostState, f.ReportedAt = h.State, h.ReportedAt
		f.Capacity, f.Allocatable, f.Versions = h.Capacity, h.Allocatable, h.Versions
	}
	return f
}

// fingerprint is what decides a write besides the clock. nibrunner's
// reportedAt changes with every nibrunner report, so it is left out: it is
// written with the rest.
func (f nodeFields) fingerprint() string {
	c := f
	c.ReportedAt = ""
	raw, _ := json.Marshal(c)
	return string(raw)
}

func (f nodeFields) apply(node *core.Record, now time.Time) {
	node.Set("agent_version", f.AgentVersion)
	node.Set("accepted_revision", f.AcceptedRevision)
	if f.BootID != "" {
		node.Set("boot_id", f.BootID)
	}
	node.Set("tunnel_id", f.TunnelID)
	node.Set("last_heartbeat", now)
	if !f.hasHost {
		return
	}
	node.Set("host_state", f.HostState)
	if t, err := types.ParseDateTime(f.ReportedAt); err == nil && !t.IsZero() {
		node.Set("last_report_at", t)
	}
	for field, value := range map[string]any{"capacity": f.Capacity, "allocatable": f.Allocatable, "versions": f.Versions} {
		if value == nil {
			value = map[string]any{}
		}
		node.Set(field, value)
	}
}

type reportOutcome struct {
	resizeFinished    bool
	accepted, changes int
	ignored           []string
	// moveNodes are the nodes whose desired documents a fence changed
	// (moves.go); moved is true when a move committed (DNS follows).
	moveNodes []string
	moved     bool
	incidents []appIncidentSignal
}

// ingestApps compares the app reports of node with its node_reports rows
// and, with apply, writes the changed ones (and their events).
func ingestApps(app core.App, nodeID string, reports []dropapi.AppReport, now time.Time, sampleAt int64, apply bool) (reportOutcome, error) {
	out := reportOutcome{ignored: []string{}}
	placements, err := app.FindRecordsByFilter("placements", "node = {:node}", "", 0, 0, dbx.Params{"node": nodeID})
	if err != nil {
		return out, err
	}
	placed := map[string]*core.Record{} // nib_app_id -> apps record
	byAppPlacement := map[string]*core.Record{}
	for _, p := range placements {
		if a, err := app.FindRecordById("apps", p.GetString("app")); err == nil {
			placed[a.GetString("nib_app_id")] = a
			byAppPlacement[a.Id] = p
		}
	}
	rows, err := app.FindRecordsByFilter("node_reports", "node = {:node}", "", 0, 0, dbx.Params{"node": nodeID})
	if err != nil {
		return out, err
	}
	existing := map[string]*core.Record{}
	for _, r := range rows {
		existing[r.GetString("nib_app_id")] = r
	}
	collection, err := app.FindCachedCollectionByNameOrId("node_reports")
	if err != nil {
		return out, err
	}
	type fence struct {
		app   *core.Record
		fence *dropapi.Fence
	}
	var fences []fence
	for _, r := range reports {
		if r.Tombstone {
			continue // only for the resume reconciliation (resume.go)
		}
		appRecord := placed[r.AppID]
		if appRecord == nil {
			out.ignored = append(out.ignored, r.AppID)
			continue
		}
		if changed, err := applyDiskReceipt(app, appRecord, byAppPlacement[appRecord.Id], r.LocalResize, apply); err != nil {
			return out, err
		} else if changed {
			out.changes++
			out.resizeFinished = true
		}
		if r.Fence != nil {
			fences = append(fences, fence{appRecord, r.Fence})
		}
		privateOutput := appRecord.GetBool("developer_private") && r.DeploymentID == deploymentID(appRecord)
		if !privateOutput {
			r.LogTail = ""
		}
		out.accepted++
		billed, err := meterReport(app, nodeID, appRecord, r, sampleAt, apply)
		if err != nil {
			return out, err
		}
		if billed {
			out.changes++
		}
		// Confirm the target only on a healthy report for its exact deployment.
		// A failed migration leaves the last known-good version visible.
		digest := appRecord.GetString("official_target")
		if appRecord.GetString("official_product") != "" && digest != appRecord.GetString("official_installed") &&
			r.DeploymentID == deploymentID(appRecord) && (r.Phase == "running" || r.Phase == "sleeping") {
			out.changes++
			if apply {
				fresh, err := app.FindRecordById("apps", appRecord.Id)
				if err != nil {
					return out, err
				}
				if deploymentID(fresh) == r.DeploymentID {
					var release catalogRelease
					if err := app.DB().NewQuery("SELECT * FROM drop_official_releases WHERE digest={:d}").Bind(dbx.Params{"d": digest}).One(&release); err != nil {
						return out, err
					}
					fresh.Set("official_installed", digest)
					fresh.Set("official_version", release.Version)
					fresh.Set("official_minimum", release.Minimum)
					if err := app.Save(fresh); err != nil {
						return out, err
					}
					appRecord = fresh
				}
			}
		}
		row := existing[r.AppID]
		var baseDep string
		var baseSeq int64
		var baseCounters dropapi.UsageCounters
		if row != nil {
			baseDep = row.GetString("host_usage_deployment")
			baseSeq = int64(row.GetInt("host_usage_seq"))
			baseCounters = storedUsage(row, "host_usage")
		}
		if apply && r.Usage != nil {
			liveS3Of(app).Observe(appRecord.Id, r.Usage, baseDep, baseSeq, baseCounters, now)
		}
		previousPhase := ""
		prevRestarts := 0
		var prevHook *dropapi.HookResult
		if row != nil {
			previousPhase = row.GetString("phase")
			prevRestarts = row.GetInt("restart_count")
			prevHook = storedHook(row)
		}
		if apply || r.HTTPMetrics != nil || r.Memory != nil || r.Usage != nil || r.RuntimeMetrics != nil {
			out.incidents = append(out.incidents, appIncidentSignal{
				app:            appRecord,
				phase:          r.Phase,
				message:        r.Message,
				deploymentID:   r.DeploymentID,
				restartCount:   r.RestartCount,
				prevRestarts:   prevRestarts,
				lastExitCode:   r.LastExitCode,
				lastHook:       r.LastHook,
				prevHook:       prevHook,
				httpMetrics:    r.HTTPMetrics,
				memory:         r.Memory,
				runtimeMetrics: r.RuntimeMetrics,
				usage:          r.Usage,
				usageBaseDep:   baseDep,
				usageBaseSeq:   baseSeq,
				usageBase:      baseCounters,
			})
		}
		updateVolume := newVolumeMeasurement(row, r.VolumeUsage, now, sampleAt) && r.DeploymentID == deploymentID(appRecord) && r.VolumeUsage.TotalBytes <= int64(appRecord.GetInt("disk_mib"))<<20
		if row != nil && !updateVolume && sameReport(row, r) && !hostUsageDue(row, r, now) {
			continue
		}
		out.changes++
		if !apply {
			continue
		}
		if row == nil {
			row = core.NewRecord(collection)
			row.Set("node", nodeID)
			row.Set("nib_app_id", r.AppID)
		}
		if updateVolume {
			row.Set("volume_usage", r.VolumeUsage)
		} else if row.GetString("deployment_id") != r.DeploymentID {
			row.Set("volume_usage", nil)
		}
		row.Set("app", appRecord.Id)
		row.Set("deployment_id", r.DeploymentID)
		row.Set("phase", r.Phase)
		row.Set("message", r.Message)
		row.Set("log_tail", r.LogTail)
		row.Set("restart_count", r.RestartCount)
		row.Set("has_exit_code", r.LastExitCode != nil)
		row.Set("last_exit_code", 0)
		if r.LastExitCode != nil {
			row.Set("last_exit_code", *r.LastExitCode)
		}
		row.Set("converged_at", r.ConvergedAt)
		row.Set("last_hook", r.LastHook)
		applyHostUsage(row, r, now)
		if previousPhase != r.Phase || row.GetDateTime("observed_at").IsZero() {
			row.Set("observed_at", now)
		}
		if err := app.Save(row); err != nil {
			return out, err
		}
		if updateVolume {
			scaled, err := maybeAutoScaleDisk(app, nodeID, appRecord, byAppPlacement[appRecord.Id], r.VolumeUsage, now)
			if err != nil {
				return out, err
			}
			if scaled {
				out.moveNodes = append(out.moveNodes, nodeID)
			}
		}
		if previousPhase != r.Phase && !(slices.Contains(quietPhases, previousPhase) && slices.Contains(quietPhases, r.Phase)) {
			detail := map[string]any{"phase": r.Phase, "deployment_id": r.DeploymentID}
			if previousPhase != "" {
				detail["previous_phase"] = previousPhase
			}
			if err := WriteEvent(app, EventRecord{ActorNode: nodeID, App: appRecord.Id, Action: "app.phase", Detail: detail}); err != nil {
				return out, err
			}
		}
	}
	// A fence for the placement's current move commits or aborts it
	// (moves.go), after the app's own report is stored; a commit drops this
	// node's row with the other reports.
	for _, f := range fences {
		fenced, err := applyFence(app, nodeID, f.app, byAppPlacement[f.app.Id], f.fence, now, apply)
		if err != nil {
			return out, err
		}
		if fenced.changed {
			out.changes++
			out.moveNodes = append(out.moveNodes, fenced.nodes...)
			out.moved = out.moved || fenced.committed
		}
	}
	return out, nil
}

func storedHook(row *core.Record) *dropapi.HookResult {
	var hook *dropapi.HookResult
	_ = row.UnmarshalJSONField("last_hook", &hook)
	return hook
}

// sameReport reports whether a stored row already says what r says.
func sameReport(row *core.Record, r dropapi.AppReport) bool {
	exitSame := row.GetBool("has_exit_code") == (r.LastExitCode != nil) && (r.LastExitCode == nil || row.GetInt("last_exit_code") == *r.LastExitCode)
	return reflect.DeepEqual(storedHook(row), r.LastHook) && exitSame && row.GetString("deployment_id") == r.DeploymentID && row.GetString("phase") == r.Phase &&
		row.GetString("log_tail") == r.LogTail && row.GetString("message") == r.Message && row.GetInt("restart_count") == r.RestartCount &&
		row.GetString("converged_at") == r.ConvergedAt
}
