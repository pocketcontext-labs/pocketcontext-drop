package dropserver

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-core/wakewebhook"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/usage"
)

const (
	observabilityStateKey = "dropObservabilityState"

	// Anomaly detection thresholds (calibrated to avoid noise on small apps
	// while catching Litestream compaction stalls, S3 lifecycle breakage, and
	// ListObjectsV2 egress amplification early).
	inventoryStaleMaxAge       = 48 * time.Hour
	objectGrowthMinDays        = 4 // exceed Litestream's 72h snapshot retention window
	objectGrowthMinObjects     = 250
	objectGrowthDenseMinObj    = 150
	objectGrowthDensePerMiB    = 15
	versionBloatMinVersions      = 1000
	versionBloatMinRatio         = 8
	versionBloatMinDays          = 10       // exceed S3 NoncurrentDays (7d) + async expiry grace
	versionBloatMinBytes         = 50 << 20 // 50 MiB
	versionBloatStaleMinVersions = 100      // noncurrent versions surviving past 9d prove lifecycle breakage
	versionBloatStaleMinBytes    = 10 << 20 // 10 MiB stale noncurrent bytes
	egressAnomalyMinBytesOut   = 50 << 20  // 50 MiB/24h
	egressAnomalyMaxStored     = 10 << 20  // 10 MiB stored
	egressAnomalyMinClassA     = 100
	unattributedSpikeMinCount  = 20
	reconcileDriftMinRequests  = 500
	reconcileDriftMinRatio     = 0.30
	cleanupStuckTicksThreshold = 15            // 15 * 60s = 15 minutes continuously pending
	appS3TransportMinErrors    = 3             // require >= 3 transport-only errors/hr before opening app_s3_upstream_error
	appS3AutoResolveAfter      = 2 * time.Hour // auto-resolve transport-only app_s3_upstream_error after 2 clean hours online
	nodeS3TransportMinErrors   = 5             // require >= 5 errors across >= 2 apps/hr for transport-only blips
	nodeS3AutoResolveAfter     = 2 * time.Hour // auto-resolve node_s3_upstream_error after 2 clean hours online
)

var storageAlertKinds = []string{
	"app_s3_upstream_error",
	"node_s3_upstream_error",
	"s3_accesslog_error",
	"s3_unattributed_spike",
	"s3_object_growth",
	"s3_egress_anomaly",
	"s3_version_bloat",
	"usage_inventory_stale",
	"usage_collect_failed",
	"usage_reconcile_drift",
	"app_litestream_error",
	"node_litestream_error",
	"app_sqlite_error",
}

var platformAlertKinds = []string{
	"op_internal",
	"node_offline",
	"node_unhealthy",
	"node_rebooted",
	"node_wake_no_room",
	"node_memory_pressure",
	"node_disk_pressure",
	"node_slots_low",
	"fleet_no_capacity",
	"node_host_services_unhealthy",
	"node_smtp_failed",
	"node_wake_failed",
	"replica_barrier_failed",
	"control_plane_disk_low",
	"control_plane_wal_large",
	"dns_sync_failed",
	"dns_record_conflict",
	"custom_domain_sync_failed",
	"billing_reconcile_failed",
	"cleanup_queue_stuck",
	"wake_webhook_failed",
	"mail_failed",
	"backup_failed",
}

type hostS3Cursor struct {
	deploymentID     string
	seq              int64
	up4xx            int64
	up5xx            int64
	upTransport      int64
	stsErrors        int64
	hour             int64
	hourErrors       int64
	hourNonTransport int64
}

type nodeErrorWindow struct {
	hour         int64
	apps         map[string]struct{}
	errors       int64
	nonTransport int64
	lastError    string
}

type nodeHostServicesCursor struct {
	seq            int64
	mailFailed     int64
	wakeRingFailed int64
	hour           int64
	hourMailFailed int64
}

type runtimeMetricsCursor struct {
	deploymentID     string
	seq              int64
	litestreamErrors int64
	sqliteErrors     int64
	panics           int64
	hour             int64
	hourLitestream   int64
	hourPanics       int64
}

type nodeRefusalCursor struct {
	wakeNoRoom   int64
	startNoRoom  int64
	wakeBuckets  map[int64]int64
	startBuckets map[int64]int64
}

type observabilityState struct {
	mu                 sync.Mutex
	workerFailures     map[string]int
	queuePendingTicks  map[string]int
	hostS3Cursors      map[string]*hostS3Cursor
	nodeS3Windows      map[string]*nodeErrorWindow
	nodeHSCursors      map[string]*nodeHostServicesCursor
	nodeRefusals       map[string]*nodeRefusalCursor
	runtimeCursors     map[string]*runtimeMetricsCursor
	nodeLSWindows      map[string]*nodeErrorWindow
	lastHookTimes      map[string]string
	reconcileCheckedOn string
}

func observabilityStateOf(app core.App) *observabilityState {
	return app.Store().GetOrSet(observabilityStateKey, func() any {
		return &observabilityState{
			workerFailures:    map[string]int{},
			queuePendingTicks: map[string]int{},
			hostS3Cursors:     map[string]*hostS3Cursor{},
			nodeS3Windows:     map[string]*nodeErrorWindow{},
			nodeHSCursors:     map[string]*nodeHostServicesCursor{},
			nodeRefusals:      map[string]*nodeRefusalCursor{},
			runtimeCursors:    map[string]*runtimeMetricsCursor{},
			nodeLSWindows:     map[string]*nodeErrorWindow{},
			lastHookTimes:     map[string]string{},
		}
	}).(*observabilityState)
}

const (
	nodeMemoryPressureWarnPct    = 75
	nodeMemoryPressureCritPct    = 85
	nodeMemoryPressureResolvePct = 70

	nodeDiskPressureWarnPct    = 70
	nodeDiskPressureCritPct    = 80
	nodeDiskPressureResolvePct = 65

	nodeSlotsLowWarnPct    = 80
	nodeSlotsLowCritPct    = 95
	nodeSlotsLowResolvePct = 75
)

func pruneRefusalBuckets(buckets map[int64]int64, cutoffHour int64) int64 {
	var total int64
	for h, n := range buckets {
		if h < cutoffHour {
			delete(buckets, h)
			continue
		}
		total += n
	}
	return total
}

func nodeRefusals24h(app core.App, nodeID string, now time.Time) (wake24h, start24h int64) {
	st := observabilityStateOf(app)
	cutoff := (now.UTC().Add(-24*time.Hour).Unix() / 3600) * 3600
	st.mu.Lock()
	defer st.mu.Unlock()
	cur := st.nodeRefusals[nodeID]
	if cur == nil {
		return 0, 0
	}
	return pruneRefusalBuckets(cur.wakeBuckets, cutoff), pruneRefusalBuckets(cur.startBuckets, cutoff)
}

func observeNodeCapacityAndRefusals(app core.App, node *core.Record, host *dropapi.HostReport, now time.Time) {
	if node == nil || node.GetString("state") == dropapi.NodeDisabled {
		return
	}
	nodeName := node.GetString("name")
	if host != nil && host.Metrics != nil {
		hm := host.Metrics
		hour := (now.UTC().Unix() / 3600) * 3600
		cutoff := (now.UTC().Add(-24*time.Hour).Unix() / 3600) * 3600
		st := observabilityStateOf(app)
		st.mu.Lock()
		cur := st.nodeRefusals[node.Id]
		var dWake, dStart int64
		if cur == nil {
			cur = &nodeRefusalCursor{
				wakeNoRoom:   hm.WakeRefusalsNoRoom,
				startNoRoom:  hm.StartRefusalsNoRoom,
				wakeBuckets:  map[int64]int64{},
				startBuckets: map[int64]int64{},
			}
			st.nodeRefusals[node.Id] = cur
		} else {
			if hm.WakeRefusalsNoRoom >= cur.wakeNoRoom {
				dWake = hm.WakeRefusalsNoRoom - cur.wakeNoRoom
			} else {
				// nibrunnerd restarted and reset its counter.
				dWake = hm.WakeRefusalsNoRoom
			}
			if hm.StartRefusalsNoRoom >= cur.startNoRoom {
				dStart = hm.StartRefusalsNoRoom - cur.startNoRoom
			} else {
				dStart = hm.StartRefusalsNoRoom
			}
			cur.wakeNoRoom = hm.WakeRefusalsNoRoom
			cur.startNoRoom = hm.StartRefusalsNoRoom
		}
		if dWake > 0 {
			cur.wakeBuckets[hour] += dWake
		}
		if dStart > 0 {
			cur.startBuckets[hour] += dStart
		}
		wake24h := pruneRefusalBuckets(cur.wakeBuckets, cutoff)
		start24h := pruneRefusalBuckets(cur.startBuckets, cutoff)
		st.mu.Unlock()

		if dWake > 0 || dStart > 0 {
			detail := map[string]any{
				"delta_wake_no_room":  dWake,
				"delta_start_no_room": dStart,
				"wake_refusals_24h":   wake24h,
				"start_refusals_24h":  start24h,
			}
			if hm.MemoryAvailableMiB != nil {
				detail["memory_available_mib"] = *hm.MemoryAvailableMiB
			}
			if hm.SlotsTotal > 0 {
				detail["slots_used"] = hm.SlotsUsed
				detail["slots_total"] = hm.SlotsTotal
			}
			// Sticky critical platform incident: requires explicit admin
			// acknowledgement/resolution after rebalancing or adding capacity.
			recordIncident(app, incidentInput{
				DedupKey: "node_wake_no_room:" + node.Id,
				Origin:   dropapi.IncidentOriginPlatform,
				Kind:     "node_wake_no_room",
				Severity: dropapi.IncidentSeverityCritical,
				Node:     node.Id,
				NodeName: nodeName,
				Summary:  fmt.Sprintf("Node %s refused to wake/start apps due to insufficient RAM (%d wake, %d start refusal(s) in 24h) — rebalance apps or add a node", nodeName, wake24h, start24h),
				Detail:   detail,
			})
		}
	}

	var placed int
	_ = app.DB().NewQuery(`SELECT COUNT(*) FROM placements p JOIN apps a ON a.id=p.app WHERE p.node={:node} AND a.deleting=0`).
		Bind(dbx.Params{"node": node.Id}).Row(&placed)
	p := nodePressureOf(app, node, placed, now)
	if p == nil {
		return
	}

	// 1. Node 24h peak awake RAM pressure.
	if p.MemoryCapacityMiB > 0 {
		memKey := "node_memory_pressure:" + node.Id
		if p.MemoryPeakPercent >= nodeMemoryPressureWarnPct {
			sev := dropapi.IncidentSeverityWarning
			summary := fmt.Sprintf("Node %s 24h peak awake RAM reached %d%% (%d / %d MiB) — consider rebalancing apps or adding a node",
				nodeName, p.MemoryPeakPercent, p.MemoryPeakMiB, p.MemoryCapacityMiB)
			if p.MemoryPeakPercent >= nodeMemoryPressureCritPct {
				sev = dropapi.IncidentSeverityCritical
				summary = fmt.Sprintf("Node %s 24h peak awake RAM reached %d%% (%d / %d MiB) — at placement cap; rebalance apps or add a node",
					nodeName, p.MemoryPeakPercent, p.MemoryPeakMiB, p.MemoryCapacityMiB)
			}
			detail := map[string]any{
				"memory_peak_mib":     p.MemoryPeakMiB,
				"memory_capacity_mib": p.MemoryCapacityMiB,
				"memory_peak_percent": p.MemoryPeakPercent,
				"placed_apps":         placed,
			}
			if p.MemoryAvailableMiB != nil {
				detail["memory_available_mib"] = *p.MemoryAvailableMiB
			}
			recordIncident(app, incidentInput{
				DedupKey: memKey,
				Origin:   dropapi.IncidentOriginPlatform,
				Kind:     "node_memory_pressure",
				Severity: sev,
				Node:     node.Id,
				NodeName: nodeName,
				Summary:  summary,
				Detail:   detail,
			})
		} else if p.MemoryPeakPercent < nodeMemoryPressureResolvePct {
			resolveIncidentByKey(app, memKey, "system")
		}
	}

	// 2. Node real physical disk pressure (thin-provisioned local-file volumes).
	if p.DiskCapacityMiB > 0 {
		diskKey := "node_disk_pressure:" + node.Id
		if p.DiskUsedPercent >= nodeDiskPressureWarnPct {
			sev := dropapi.IncidentSeverityWarning
			summary := fmt.Sprintf("Node %s real disk usage reached %d%% (%d / %d MiB) — consider rebalancing apps or adding a node",
				nodeName, p.DiskUsedPercent, p.DiskUsedMiB, p.DiskCapacityMiB)
			if p.DiskUsedPercent >= nodeDiskPressureCritPct {
				sev = dropapi.IncidentSeverityCritical
				summary = fmt.Sprintf("Node %s real disk usage reached %d%% (%d / %d MiB) — placement paused; rebalance apps or add a node",
					nodeName, p.DiskUsedPercent, p.DiskUsedMiB, p.DiskCapacityMiB)
			}
			recordIncident(app, incidentInput{
				DedupKey: diskKey,
				Origin:   dropapi.IncidentOriginPlatform,
				Kind:     "node_disk_pressure",
				Severity: sev,
				Node:     node.Id,
				NodeName: nodeName,
				Summary:  summary,
				Detail: map[string]any{
					"disk_used_mib":     p.DiskUsedMiB,
					"disk_capacity_mib": p.DiskCapacityMiB,
					"disk_used_percent": p.DiskUsedPercent,
					"disk_reserved_mib": p.DiskReservedMiB,
					"placed_apps":       placed,
				},
			})
		} else if p.DiskUsedPercent < nodeDiskPressureResolvePct {
			resolveIncidentByKey(app, diskKey, "system")
		}
	}

	// 3. Node NibRunner app slot saturation (max_apps).
	if p.SlotsTotal > 0 {
		slotsKey := "node_slots_low:" + node.Id
		freeSlots := max(0, p.SlotsTotal-p.SlotsUsed)
		crit := p.SlotsPercent >= nodeSlotsLowCritPct || (p.SlotsTotal >= 10 && freeSlots <= 2)
		warn := p.SlotsPercent >= nodeSlotsLowWarnPct
		if crit || warn {
			sev := dropapi.IncidentSeverityWarning
			if crit {
				sev = dropapi.IncidentSeverityCritical
			}
			recordIncident(app, incidentInput{
				DedupKey: slotsKey,
				Origin:   dropapi.IncidentOriginPlatform,
				Kind:     "node_slots_low",
				Severity: sev,
				Node:     node.Id,
				NodeName: nodeName,
				Summary:  fmt.Sprintf("Node %s NibRunner app slots at %d%% (%d / %d used, %d free) — raise max_apps or add a node", nodeName, p.SlotsPercent, p.SlotsUsed, p.SlotsTotal, freeSlots),
				Detail: map[string]any{
					"slots_used":    p.SlotsUsed,
					"slots_total":   p.SlotsTotal,
					"slots_free":    freeSlots,
					"slots_percent": p.SlotsPercent,
				},
			})
		} else if p.SlotsPercent < nodeSlotsLowResolvePct && (p.SlotsTotal < 10 || freeSlots > 2) {
			resolveIncidentByKey(app, slotsKey, "system")
		}
	}
}

// markHookObserved returns true only when h represents a new hook execution
// (distinct timestamp) that has not already been processed from a prior report.
func markHookObserved(app core.App, appID string, prev, cur *dropapi.HookResult) bool {
	if cur == nil {
		return false
	}
	key := appID + ":" + cur.Event
	st := observabilityStateOf(app)
	st.mu.Lock()
	defer st.mu.Unlock()
	if prevTime, ok := st.lastHookTimes[key]; ok {
		if prevTime == cur.Time {
			return false
		}
	} else if prev != nil && prev.Event == cur.Event && prev.Time == cur.Time && prev.Outcome == cur.Outcome {
		st.lastHookTimes[key] = cur.Time
		return false
	}
	st.lastHookTimes[key] = cur.Time
	return true
}

// reportWorkerOutcome tracks consecutive background worker failures and opens
// or auto-resolves an incident once the threshold is reached.
func reportWorkerOutcome(app core.App, dedupKey, kind, summary string, warnAt, critAt int, err error, detail map[string]any) {
	if app == nil || dedupKey == "" || kind == "" {
		return
	}
	st := observabilityStateOf(app)
	st.mu.Lock()
	if err == nil {
		had := st.workerFailures[dedupKey] > 0
		delete(st.workerFailures, dedupKey)
		st.mu.Unlock()
		if had {
			resolveIncidentByKey(app, dedupKey, "system")
		}
		return
	}
	st.workerFailures[dedupKey]++
	count := st.workerFailures[dedupKey]
	st.mu.Unlock()

	if count < max(1, warnAt) {
		return
	}
	sev := dropapi.IncidentSeverityWarning
	if critAt > 0 && count >= critAt {
		sev = dropapi.IncidentSeverityCritical
	}
	d := map[string]any{
		"consecutive_failures": count,
		"error":                cleanSingleLine(err.Error(), 300),
	}
	for k, v := range detail {
		d[k] = v
	}
	recordIncident(app, incidentInput{
		DedupKey: dedupKey,
		Kind:     kind,
		Severity: sev,
		Summary:  summary,
		Detail:   d,
	})
}

func observeHostS3Errors(app core.App, node, appRec *core.Record, u *dropapi.HostUsage, baseDep string, baseSeq int64, base dropapi.UsageCounters, now time.Time) {
	if u == nil {
		return
	}
	hour := (now.UTC().Unix() / 3600) * 3600
	st := observabilityStateOf(app)
	st.mu.Lock()
	cur := st.hostS3Cursors[appRec.Id]
	if cur == nil {
		cur = &hostS3Cursor{
			deploymentID: baseDep,
			seq:          baseSeq,
			up4xx:        base.Upstream4xx,
			up5xx:        base.Upstream5xx,
			upTransport:  base.UpstreamTransport,
			stsErrors:    base.STSErrors,
			hour:         hour,
		}
		st.hostS3Cursors[appRec.Id] = cur
	}

	var d4, d5, dTr, dSTS int64
	c := u.Counters
	if cur.deploymentID != u.DeploymentID {
		d4, d5, dTr, dSTS = c.Upstream4xx, c.Upstream5xx, c.UpstreamTransport, c.STSErrors
		cur.deploymentID = u.DeploymentID
		cur.seq = u.Seq
		cur.up4xx, cur.up5xx, cur.upTransport, cur.stsErrors = c.Upstream4xx, c.Upstream5xx, c.UpstreamTransport, c.STSErrors
	} else if u.Seq > cur.seq {
		if c.Upstream4xx >= cur.up4xx && c.Upstream5xx >= cur.up5xx && c.UpstreamTransport >= cur.upTransport && c.STSErrors >= cur.stsErrors {
			d4 = c.Upstream4xx - cur.up4xx
			d5 = c.Upstream5xx - cur.up5xx
			dTr = c.UpstreamTransport - cur.upTransport
			dSTS = c.STSErrors - cur.stsErrors
		} else {
			d4, d5, dTr, dSTS = c.Upstream4xx, c.Upstream5xx, c.UpstreamTransport, c.STSErrors
		}
		cur.seq = u.Seq
		cur.up4xx, cur.up5xx, cur.upTransport, cur.stsErrors = c.Upstream4xx, c.Upstream5xx, c.UpstreamTransport, c.STSErrors
	}
	deltaTotal := d4 + d5 + dTr + dSTS
	if deltaTotal == 0 {
		st.mu.Unlock()
		return
	}
	if cur.hour != hour {
		cur.hour = hour
		cur.hourErrors = 0
		cur.hourNonTransport = 0
	}
	cur.hourErrors += deltaTotal
	cur.hourNonTransport += d4 + d5 + dSTS
	hourErrors := cur.hourErrors
	hourNonTransport := cur.hourNonTransport

	// Track node-level cross-app blast radius in the same hour.
	nw := st.nodeS3Windows[node.Id]
	if nw == nil || nw.hour != hour {
		nw = &nodeErrorWindow{hour: hour, apps: map[string]struct{}{}}
		st.nodeS3Windows[node.Id] = nw
	}
	nw.apps[appRec.Id] = struct{}{}
	nw.errors += deltaTotal
	nw.nonTransport += d4 + d5 + dSTS
	if c.LastUpstreamError != "" {
		nw.lastError = c.LastUpstreamError
	}
	nodeAffected := len(nw.apps)
	nodeHourErrors := nw.errors
	nodeNonTransport := nw.nonTransport
	nodeLastErr := nw.lastError
	st.mu.Unlock()

	lastErr := c.LastUpstreamError
	if lastErr == "" {
		lastErr = "S3:error"
	}
	severeCode := dSTS > 0 ||
		strings.Contains(lastErr, "BadDigest") ||
		strings.Contains(lastErr, "MalformedXML") ||
		strings.Contains(lastErr, "SignatureDoesNotMatch") ||
		strings.Contains(lastErr, "InvalidAccessKeyId") ||
		strings.Contains(lastErr, "ExpiredToken")

	origin, owner := appIncidentOrigin(appRec)
	sev := dropapi.IncidentSeverityWarning
	if severeCode || hourErrors >= 10 {
		sev = dropapi.IncidentSeverityCritical
	}
	slug := appRec.GetString("slug")
	appName := appRec.GetString("name")
	appLabel := appIncidentLabel(appRec)
	// Isolated transport-only blips (e.g. a single stale keep-alive EOF) must
	// reach appS3TransportMinErrors in an hour before opening a per-app incident;
	// any STS, 4xx, or 5xx error still opens immediately. Node-level aggregation
	// above still counts every app's transport errors so cross-app issues escalate.
	if hourNonTransport > 0 || hourErrors >= appS3TransportMinErrors {
		recordIncident(app, incidentInput{
			DedupKey:       "app_s3_upstream_error:" + appRec.Id,
			Origin:         origin,
			Owner:          owner,
			Kind:           "app_s3_upstream_error",
			Severity:       sev,
			App:            appRec.Id,
			AppSlug:        slug,
			AppName:        appName,
			Product:        appRec.GetString("official_product"),
			ProductVersion: appRec.GetString("official_version"),
			Node:           node.Id,
			NodeName:       node.GetString("name"),
			Summary:        fmt.Sprintf("Host S3 proxy errors for %s (%d this hour; last %s)", appLabel, hourErrors, lastErr),
			Detail: map[string]any{
				"hour_errors":         hourErrors,
				"delta_4xx":           d4,
				"delta_5xx":           d5,
				"delta_transport":     dTr,
				"delta_sts":           dSTS,
				"transport_only":      hourNonTransport == 0,
				"last_upstream_error": lastErr,
				"deployment_id":       u.DeploymentID,
			},
		})
	}

	// Transport-only blips (e.g. stale S3 keep-alive EOFs on streaming PUTs)
	// require >= nodeS3TransportMinErrors across >= 2 apps in the hour before
	// escalating to a critical node incident; any STS/4xx/5xx error across >= 2
	// apps still escalates immediately.
	if nodeAffected >= 2 && (nodeNonTransport > 0 || nodeHourErrors >= nodeS3TransportMinErrors) {
		recordIncident(app, incidentInput{
			DedupKey: "node_s3_upstream_error:" + node.Id,
			Kind:     "node_s3_upstream_error",
			Severity: dropapi.IncidentSeverityCritical,
			Node:     node.Id,
			NodeName: node.GetString("name"),
			Summary:  fmt.Sprintf("Node %s S3 proxy failing across %d apps (%d errors this hour; last %s)", node.GetString("name"), nodeAffected, nodeHourErrors, nodeLastErr),
			Detail: map[string]any{
				"affected_apps":       nodeAffected,
				"hour_errors":         nodeHourErrors,
				"last_upstream_error": nodeLastErr,
			},
		})
	}
}

func observeNodeHostServices(app core.App, node *core.Record, hs *dropapi.HostServicesReport, now time.Time) {
	if hs == nil {
		return
	}
	if !hs.SocketOK {
		recordIncident(app, incidentInput{
			DedupKey: "node_host_services_unhealthy:" + node.Id,
			Kind:     "node_host_services_unhealthy",
			Severity: dropapi.IncidentSeverityCritical,
			Node:     node.Id,
			NodeName: node.GetString("name"),
			Summary:  fmt.Sprintf("Node %s host-services socket is unavailable", node.GetString("name")),
			Detail:   map[string]any{"socket_ok": false},
		})
	} else {
		resolveIncidentByKey(app, "node_host_services_unhealthy:"+node.Id, "system")
	}

	if hs.Seq <= 0 {
		return
	}
	hour := (now.UTC().Unix() / 3600) * 3600
	st := observabilityStateOf(app)
	st.mu.Lock()
	cur := st.nodeHSCursors[node.Id]
	var dMail, dWake int64
	if cur == nil {
		// Bootstrap cursor from first report observed after control-plane start.
		cur = &nodeHostServicesCursor{
			seq:            hs.Seq,
			mailFailed:     hs.MailFailed,
			wakeRingFailed: hs.WakeRingFailed,
			hour:           hour,
		}
		st.nodeHSCursors[node.Id] = cur
		// If errors are already non-zero on first report from a freshly started
		// node agent (seq small), don't miss them; otherwise wait for next delta.
		if hs.Seq <= 3 {
			dMail = hs.MailFailed
			dWake = hs.WakeRingFailed
		}
	} else if hs.Seq > cur.seq {
		if hs.MailFailed >= cur.mailFailed && hs.WakeRingFailed >= cur.wakeRingFailed {
			dMail = hs.MailFailed - cur.mailFailed
			dWake = hs.WakeRingFailed - cur.wakeRingFailed
		} else {
			dMail = hs.MailFailed
			dWake = hs.WakeRingFailed
		}
		cur.seq = hs.Seq
		cur.mailFailed = hs.MailFailed
		cur.wakeRingFailed = hs.WakeRingFailed
	}
	if cur.hour != hour {
		cur.hour = hour
		cur.hourMailFailed = 0
	}
	cur.hourMailFailed += dMail
	hourMail := cur.hourMailFailed
	st.mu.Unlock()

	if dMail > 0 {
		sev := dropapi.IncidentSeverityWarning
		if hourMail >= 5 {
			sev = dropapi.IncidentSeverityCritical
		}
		phase := hs.LastMailError
		if phase == "" {
			phase = "smtp"
		}
		recordIncident(app, incidentInput{
			DedupKey: "node_smtp_failed:" + node.Id,
			Kind:     "node_smtp_failed",
			Severity: sev,
			Node:     node.Id,
			NodeName: node.GetString("name"),
			Summary:  fmt.Sprintf("Node %s guest sign-in SMTP failed (%d this hour; phase %s)", node.GetString("name"), hourMail, phase),
			Detail: map[string]any{
				"delta_failed":   dMail,
				"hour_failed":    hourMail,
				"last_phase":     phase,
				"mail_accepted":  hs.MailAccepted,
				"mail_throttled": hs.MailThrottled,
			},
		})
	}
	if dWake > 0 {
		recordIncident(app, incidentInput{
			DedupKey: "node_wake_failed:" + node.Id,
			Kind:     "node_wake_failed",
			Severity: dropapi.IncidentSeverityWarning,
			Node:     node.Id,
			NodeName: node.GetString("name"),
			Summary:  fmt.Sprintf("Node %s local wake ring forwarding failed (%d new)", node.GetString("name"), dWake),
			Detail: map[string]any{
				"delta_failed": dWake,
				"total_failed": hs.WakeRingFailed,
			},
		})
	}
}

func observeRuntimeMetrics(app core.App, node, appRec *core.Record, m *dropapi.AppRuntimeMetrics, now time.Time) {
	if m == nil || m.Seq <= 0 {
		return
	}
	hour := (now.UTC().Unix() / 3600) * 3600
	st := observabilityStateOf(app)
	st.mu.Lock()
	cur := st.runtimeCursors[appRec.Id]
	var dLS, dSQL, dPanic int64
	if cur == nil || cur.deploymentID != m.DeploymentID || m.Seq < cur.seq {
		dLS, dSQL, dPanic = m.LitestreamErrors, m.SQLiteErrors, m.Panics
		cur = &runtimeMetricsCursor{
			deploymentID:     m.DeploymentID,
			seq:              m.Seq,
			litestreamErrors: m.LitestreamErrors,
			sqliteErrors:     m.SQLiteErrors,
			panics:           m.Panics,
			hour:             hour,
		}
		st.runtimeCursors[appRec.Id] = cur
	} else if m.Seq > cur.seq {
		dLS = max(int64(0), m.LitestreamErrors-cur.litestreamErrors)
		dSQL = max(int64(0), m.SQLiteErrors-cur.sqliteErrors)
		dPanic = max(int64(0), m.Panics-cur.panics)
		cur.seq = m.Seq
		cur.litestreamErrors = m.LitestreamErrors
		cur.sqliteErrors = m.SQLiteErrors
		cur.panics = m.Panics
	}
	if dLS == 0 && dSQL == 0 && dPanic == 0 {
		st.mu.Unlock()
		return
	}
	if cur.hour != hour {
		cur.hour = hour
		cur.hourLitestream = 0
		cur.hourPanics = 0
	}
	cur.hourLitestream += dLS
	cur.hourPanics += dPanic
	hourLS := cur.hourLitestream
	hourPanics := cur.hourPanics

	var nodeLSAffected int
	var nodeLSErrors int64
	if dLS > 0 {
		nw := st.nodeLSWindows[node.Id]
		if nw == nil || nw.hour != hour {
			nw = &nodeErrorWindow{hour: hour, apps: map[string]struct{}{}}
			st.nodeLSWindows[node.Id] = nw
		}
		nw.apps[appRec.Id] = struct{}{}
		nw.errors += dLS
		nodeLSAffected = len(nw.apps)
		nodeLSErrors = nw.errors
	}
	st.mu.Unlock()

	slug := appRec.GetString("slug")
	appName := appRec.GetString("name")
	appLabel := appIncidentLabel(appRec)
	product := appRec.GetString("official_product")
	version := appRec.GetString("official_version")
	origin, owner := appIncidentOrigin(appRec)

	if dLS > 0 && hourLS >= 3 {
		sev := dropapi.IncidentSeverityWarning
		if hourLS >= 15 {
			sev = dropapi.IncidentSeverityCritical
		}
		recordIncident(app, incidentInput{
			DedupKey:       "app_litestream_error:" + appRec.Id,
			Origin:         origin,
			Owner:          owner,
			Kind:           "app_litestream_error",
			Severity:       sev,
			App:            appRec.Id,
			AppSlug:        slug,
			AppName:        appName,
			Product:        product,
			ProductVersion: version,
			Node:           node.Id,
			NodeName:       node.GetString("name"),
			Summary:        fmt.Sprintf("Litestream logged %d errors for %s this hour", hourLS, appLabel),
			Detail: map[string]any{
				"hour_litestream_errors":  hourLS,
				"total_litestream_errors": m.LitestreamErrors,
				"deployment_id":           m.DeploymentID,
			},
		})
	}
	if nodeLSAffected >= 2 && nodeLSErrors >= 4 {
		recordIncident(app, incidentInput{
			DedupKey: "node_litestream_error:" + node.Id,
			Origin:   dropapi.IncidentOriginPlatform,
			Kind:     "node_litestream_error",
			Severity: dropapi.IncidentSeverityCritical,
			Node:     node.Id,
			NodeName: node.GetString("name"),
			Summary:  fmt.Sprintf("Litestream errors across %d apps on node %s (%d this hour)", nodeLSAffected, node.GetString("name"), nodeLSErrors),
			Detail: map[string]any{
				"affected_apps":          nodeLSAffected,
				"hour_litestream_errors": nodeLSErrors,
			},
		})
	}
	if dSQL > 0 {
		recordIncident(app, incidentInput{
			DedupKey:       "app_sqlite_error:" + appRec.Id,
			Origin:         origin,
			Owner:          owner,
			Kind:           "app_sqlite_error",
			Severity:       dropapi.IncidentSeverityCritical,
			App:            appRec.Id,
			AppSlug:        slug,
			AppName:        appName,
			Product:        product,
			ProductVersion: version,
			Node:           node.Id,
			NodeName:       node.GetString("name"),
			Summary:        fmt.Sprintf("SQLite critical error detected for %s (%d total)", appLabel, m.SQLiteErrors),
			Detail: map[string]any{
				"delta_sqlite_errors": dSQL,
				"total_sqlite_errors": m.SQLiteErrors,
				"deployment_id":       m.DeploymentID,
			},
		})
	}
	if dPanic > 0 {
		sev := dropapi.IncidentSeverityWarning
		if hourPanics >= 3 {
			sev = dropapi.IncidentSeverityCritical
		}
		recordIncident(app, incidentInput{
			DedupKey:       "app_panic:" + appRec.Id,
			Origin:         origin,
			Owner:          owner,
			Kind:           "app_panic",
			Severity:       sev,
			App:            appRec.Id,
			AppSlug:        slug,
			AppName:        appName,
			Product:        product,
			ProductVersion: version,
			Node:           node.Id,
			NodeName:       node.GetString("name"),
			Summary:        fmt.Sprintf("Guest process panic detected for %s (%d this hour)", appLabel, hourPanics),
			Detail: map[string]any{
				"hour_panics":   hourPanics,
				"total_panics":  m.Panics,
				"deployment_id": m.DeploymentID,
			},
		})
	}
}

func observeAccessLogBatch(app core.App, appsByNib map[string]string, errs map[usage.ErrorKey]int64, lines, unexpectedUnattributed, totalUnattributed, malformed int) {
	if len(errs) > 0 {
		type codeAgg struct {
			total  int64
			apps   map[string]struct{}
			ops    map[string]struct{}
			status int
		}
		byCode := map[string]*codeAgg{}
		keys := make([]usage.ErrorKey, 0, len(errs))
		for k := range errs {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].Code != keys[j].Code {
				return keys[i].Code < keys[j].Code
			}
			if keys[i].App != keys[j].App {
				return keys[i].App < keys[j].App
			}
			return keys[i].Operation < keys[j].Operation
		})

		for _, k := range keys {
			n := errs[k]
			if n <= 0 {
				continue
			}
			agg := byCode[k.Code]
			if agg == nil {
				agg = &codeAgg{apps: map[string]struct{}{}, ops: map[string]struct{}{}, status: k.Status}
				byCode[k.Code] = agg
			}
			agg.total += n
			if k.App != "" {
				agg.apps[k.App] = struct{}{}
			}
			agg.ops[k.Operation] = struct{}{}

			if appID, ok := appsByNib[k.App]; ok {
				appRec, err := app.FindRecordById("apps", appID)
				if err == nil {
					origin, owner := appIncidentOrigin(appRec)
					sev := dropapi.IncidentSeverityWarning
					if isSevereS3Code(k.Code, k.Status) || n >= 10 {
						sev = dropapi.IncidentSeverityCritical
					}
					slug := appRec.GetString("slug")
					appName := appRec.GetString("name")
					appLabel := appIncidentLabel(appRec)
					recordIncident(app, incidentInput{
						DedupKey:       "s3_accesslog_error:" + appID + ":" + k.Code,
						Origin:         origin,
						Owner:          owner,
						Kind:           "s3_accesslog_error",
						Severity:       sev,
						App:            appID,
						AppSlug:        slug,
						AppName:        appName,
						Product:        appRec.GetString("official_product"),
						ProductVersion: appRec.GetString("official_version"),
						Summary:        fmt.Sprintf("S3 access log recorded %d %s (%d) error(s) for %s on %s", n, k.Code, k.Status, appLabel, k.Operation),
						Detail: map[string]any{
							"error_code": k.Code,
							"status":     k.Status,
							"operation":  k.Operation,
							"count":      n,
						},
					})
				}
			}
		}

		for code, agg := range byCode {
			if len(agg.apps) >= 2 || (len(agg.apps) == 0 && agg.total >= 5) {
				ops := make([]string, 0, len(agg.ops))
				for op := range agg.ops {
					ops = append(ops, op)
				}
				sort.Strings(ops)
				sev := dropapi.IncidentSeverityWarning
				if isSevereS3Code(code, agg.status) || len(agg.apps) >= 2 {
					sev = dropapi.IncidentSeverityCritical
				}
				recordIncident(app, incidentInput{
					DedupKey: "s3_accesslog_error:bucket:" + code,
					Kind:     "s3_accesslog_error",
					Severity: sev,
					Summary:  fmt.Sprintf("Replica bucket S3 access logs recorded %d %s error(s) across %d app(s)", agg.total, code, len(agg.apps)),
					Detail: map[string]any{
						"error_code":    code,
						"status":        agg.status,
						"count":         agg.total,
						"affected_apps": len(agg.apps),
						"operations":    ops,
					},
				})
			}
		}
	}

	if unexpectedUnattributed >= unattributedSpikeMinCount && unexpectedUnattributed*20 > max(lines, 1) {
		recordIncident(app, incidentInput{
			DedupKey: "s3_unattributed_spike:unattributed",
			Kind:     "s3_unattributed_spike",
			Severity: dropapi.IncidentSeverityWarning,
			Summary:  fmt.Sprintf("S3 access logs had %d unexpected unattributed lines (of %d) in latest batch", unexpectedUnattributed, lines),
			Detail: map[string]any{
				"unexpected_unattributed": unexpectedUnattributed,
				"total_unattributed":      totalUnattributed,
				"lines":                   lines,
				"malformed":               malformed,
			},
		})
	} else if lines > 0 {
		resolveIncidentByKey(app, "s3_unattributed_spike:unattributed", "system")
	}
	if malformed >= unattributedSpikeMinCount && malformed*20 > max(lines, 1) {
		recordIncident(app, incidentInput{
			DedupKey: "s3_unattributed_spike:malformed",
			Kind:     "s3_unattributed_spike",
			Severity: dropapi.IncidentSeverityWarning,
			Summary:  fmt.Sprintf("S3 access logs had %d malformed lines (of %d) in latest batch", malformed, lines),
			Detail: map[string]any{
				"malformed":               malformed,
				"lines":                   lines,
				"unexpected_unattributed": unexpectedUnattributed,
				"total_unattributed":      totalUnattributed,
			},
		})
	} else if lines > 0 && malformed == 0 {
		resolveIncidentByKey(app, "s3_unattributed_spike:malformed", "system")
	}
}

func isSevereS3Code(code string, status int) bool {
	if status >= 500 {
		return true
	}
	switch code {
	case "BadDigest", "MalformedXML", "InvalidDigest", "XAmzContentSHA256Mismatch", "SignatureDoesNotMatch", "InvalidAccessKeyId", "ExpiredToken":
		return true
	}
	return false
}

func checkInventoryFreshness(app core.App, now time.Time) {
	manifest, err := usageState(app, "inventory_manifest")
	if err != nil || manifest == "" {
		return
	}
	day := usage.ManifestDay(manifest)
	if day == "" {
		return
	}
	dayTime, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return
	}
	age := now.UTC().Sub(dayTime)
	if age > inventoryStaleMaxAge {
		recordIncident(app, incidentInput{
			DedupKey: "usage_inventory_stale",
			Kind:     "usage_inventory_stale",
			Severity: dropapi.IncidentSeverityWarning,
			Summary:  fmt.Sprintf("S3 Daily Inventory is stale (latest manifest day %s, %.0fh old)", day, age.Hours()),
			Detail: map[string]any{
				"latest_day": day,
				"age_hours":  int(age.Hours()),
			},
		})
	} else {
		resolveIncidentByKey(app, "usage_inventory_stale", "system")
	}
}

// checkStorageAnomalies inspects app_usage_daily history and recent 24h hourly
// egress to catch silent Litestream compaction stalls, S3 lifecycle breakage,
// or ListObjectsV2 egress amplification.
func checkStorageAnomalies(app core.App, latestDay string, now time.Time) {
	if latestDay == "" {
		return
	}
	var appIDs []string
	if err := app.DB().NewQuery("SELECT DISTINCT app FROM app_usage_daily WHERE day = {:day}").
		Bind(dbx.Params{"day": latestDay}).Column(&appIDs); err != nil {
		return
	}
	since24h := usage.HourOf(now.UTC().Add(-24 * time.Hour))
	for _, appID := range appIDs {
		appRec, err := app.FindRecordById("apps", appID)
		if err != nil || appRec.GetBool("archived") || appRec.GetBool("deleting") {
			continue
		}
		slug := appRec.GetString("slug")
		appName := appRec.GetString("name")
		appLabel := appIncidentLabel(appRec)
		product := appRec.GetString("official_product")
		version := appRec.GetString("official_version")
		origin, owner := appIncidentOrigin(appRec)

		var days []struct {
			Day                     string `db:"day"`
			CurrentBytes            int64  `db:"current_bytes"`
			NoncurrentBytes         int64  `db:"noncurrent_bytes"`
			Objects                 int64  `db:"objects"`
			Versions                int64  `db:"versions"`
			AssetObjects            int64  `db:"asset_objects"`
			AssetBytes              int64  `db:"asset_bytes"`
			StaleNoncurrentVersions int64  `db:"stale_noncurrent_versions"`
			StaleNoncurrentBytes    int64  `db:"stale_noncurrent_bytes"`
		}
		if err := app.DB().NewQuery(`SELECT day, current_bytes, noncurrent_bytes, objects, versions, asset_objects, asset_bytes, stale_noncurrent_versions, stale_noncurrent_bytes
			FROM app_usage_daily WHERE app = {:app} ORDER BY day DESC LIMIT 10`).
			Bind(dbx.Params{"app": appID}).All(&days); err != nil || len(days) == 0 {
			continue
		}
		cur := days[0]

		// 1. Monotonic replica object growth / compaction stall.
		// Exclude immutable <app>/files/ assets from compaction thresholds and require
		// 4 consecutive days of monotonic growth (exceeding Litestream's 72h snapshot
		// retention window) so normal retention ramp-ups do not false-alarm.
		replicaObjects := func(i int) int64 {
			return max(int64(0), days[i].Objects-days[i].AssetObjects)
		}
		curReplicaObj := replicaObjects(0)
		curReplicaBytes := max(int64(0), cur.CurrentBytes-cur.AssetBytes)
		growing := len(days) >= objectGrowthMinDays &&
			replicaObjects(0) > replicaObjects(1) &&
			replicaObjects(1) > replicaObjects(2) &&
			replicaObjects(2) > replicaObjects(3)
		replicaMiB := max(int64(1), curReplicaBytes/(1<<20))
		dense := curReplicaObj >= objectGrowthDenseMinObj && curReplicaObj >= objectGrowthDensePerMiB*replicaMiB
		if growing && (curReplicaObj >= objectGrowthMinObjects || dense) {
			sev := dropapi.IncidentSeverityWarning
			if curReplicaObj >= 500 {
				sev = dropapi.IncidentSeverityCritical
			}
			recordIncident(app, incidentInput{
				DedupKey:       "s3_object_growth:" + appID,
				Origin:         origin,
				Owner:          owner,
				Kind:           "s3_object_growth",
				Severity:       sev,
				App:            appID,
				AppSlug:        slug,
				AppName:        appName,
				Product:        product,
				ProductVersion: version,
				Summary:        fmt.Sprintf("App %s replica S3 objects grew for 4+ days to %d (%d MiB) — check Litestream compaction", appLabel, curReplicaObj, curReplicaBytes/(1<<20)),
				Detail: map[string]any{
					"day":             cur.Day,
					"objects":         curReplicaObj,
					"prev_objects":    replicaObjects(1),
					"prev2_objects":   replicaObjects(2),
					"prev3_objects":   replicaObjects(3),
					"total_objects":   cur.Objects,
					"asset_objects":   cur.AssetObjects,
					"current_bytes":   cur.CurrentBytes,
					"replica_bytes":   curReplicaBytes,
					"versions":        cur.Versions,
				},
			})
		} else {
			resolveIncidentByKey(app, "s3_object_growth:"+appID, "system")
		}

		// 2. Noncurrent version bloat (S3 lifecycle expiration rule broken/missing or runaway churn).
		// Prefer direct stale-version detection (noncurrent versions surviving past S3's
		// 7-day NoncurrentDays + 2-day grace window) so post-compaction delete waves inside
		// the normal 7-day retention period do not false-alarm. Keep immediate byte-bloat
		// protection (>= 50 MiB and > 5x current) and a 10-day sustained ratio fallback for
		// inventories without LastModifiedDate.
		staleBloat := cur.StaleNoncurrentVersions >= versionBloatStaleMinVersions ||
			cur.StaleNoncurrentBytes >= versionBloatStaleMinBytes
		bytesRatioBloat := cur.NoncurrentBytes >= versionBloatMinBytes && cur.NoncurrentBytes > 5*max(int64(1), cur.CurrentBytes)
		sustainedRatioBloat := len(days) >= versionBloatMinDays
		if sustainedRatioBloat {
			for i := 0; i < versionBloatMinDays; i++ {
				if days[i].Versions < versionBloatMinVersions || days[i].Versions <= versionBloatMinRatio*max(int64(1), days[i].Objects) {
					sustainedRatioBloat = false
					break
				}
			}
		}
		if staleBloat || bytesRatioBloat || sustainedRatioBloat {
			summary := fmt.Sprintf("App %s has %d S3 versions (%d current objects, %d MiB noncurrent)", appLabel, cur.Versions, cur.Objects, cur.NoncurrentBytes/(1<<20))
			if staleBloat {
				summary = fmt.Sprintf("App %s has %d stale S3 noncurrent versions older than 9d (%d MiB stale, %d total versions, %d current objects) — check S3 lifecycle expiration",
					appLabel, cur.StaleNoncurrentVersions, cur.StaleNoncurrentBytes/(1<<20), cur.Versions, cur.Objects)
			}
			recordIncident(app, incidentInput{
				DedupKey:       "s3_version_bloat:" + appID,
				Origin:         origin,
				Owner:          owner,
				Kind:           "s3_version_bloat",
				Severity:       dropapi.IncidentSeverityWarning,
				App:            appID,
				AppSlug:        slug,
				AppName:        appName,
				Product:        product,
				ProductVersion: version,
				Summary:        summary,
				Detail: map[string]any{
					"day":                       cur.Day,
					"objects":                   cur.Objects,
					"versions":                  cur.Versions,
					"current_bytes":             cur.CurrentBytes,
					"noncurrent_bytes":          cur.NoncurrentBytes,
					"stale_noncurrent_versions": cur.StaleNoncurrentVersions,
					"stale_noncurrent_bytes":    cur.StaleNoncurrentBytes,
				},
			})
		} else {
			resolveIncidentByKey(app, "s3_version_bloat:"+appID, "system")
		}

		// 3. List/Egress amplification anomaly (small stored DB generating disproportionate egress).
		var h24 struct {
			ClassA   int64 `db:"class_a"`
			ClassB   int64 `db:"class_b"`
			BytesOut int64 `db:"bytes_out"`
		}
		if err := app.DB().NewQuery(`SELECT COALESCE(SUM(class_a),0) AS class_a, COALESCE(SUM(class_b),0) AS class_b, COALESCE(SUM(bytes_out),0) AS bytes_out
			FROM app_usage_hourly WHERE app = {:app} AND hour >= {:since}`).
			Bind(dbx.Params{"app": appID, "since": since24h}).One(&h24); err == nil {
			if h24.BytesOut >= egressAnomalyMinBytesOut && cur.CurrentBytes > 0 && cur.CurrentBytes < egressAnomalyMaxStored && h24.ClassA >= egressAnomalyMinClassA {
				recordIncident(app, incidentInput{
					DedupKey:       "s3_egress_anomaly:" + appID,
					Origin:         origin,
					Owner:          owner,
					Kind:           "s3_egress_anomaly",
					Severity:       dropapi.IncidentSeverityWarning,
					App:            appID,
					AppSlug:        slug,
					AppName:        appName,
					Product:        product,
					ProductVersion: version,
					Summary:        fmt.Sprintf("App %s generated %d MiB S3 egress in 24h with only %d MiB stored (%d Class A ops)", appLabel, h24.BytesOut/(1<<20), max(int64(1), cur.CurrentBytes/(1<<20)), h24.ClassA),
					Detail: map[string]any{
						"bytes_out_24h": h24.BytesOut,
						"class_a_24h":   h24.ClassA,
						"class_b_24h":   h24.ClassB,
						"current_bytes": cur.CurrentBytes,
						"objects":       cur.Objects,
					},
				})
			} else {
				resolveIncidentByKey(app, "s3_egress_anomaly:"+appID, "system")
			}
		}
	}
}

// checkUsageReconcileDrift cross-checks yesterday's node proxy request totals
// (liveS3Tracker) against parsed S3 server access logs (app_usage_hourly).
func checkUsageReconcileDrift(app core.App, now time.Time) {
	now = now.UTC()
	yesterday := now.AddDate(0, 0, -1).Format(time.DateOnly)
	dayStart, err := time.Parse(time.DateOnly, yesterday)
	if err != nil {
		return
	}
	dayEnd := dayStart.AddDate(0, 0, 1)
	if now.Before(dayEnd.Add(s3BillingGrace)) {
		return
	}
	st := observabilityStateOf(app)
	st.mu.Lock()
	if st.reconcileCheckedOn == yesterday {
		st.mu.Unlock()
		return
	}
	st.reconcileCheckedOn = yesterday
	st.mu.Unlock()

	tracker := liveS3Of(app)
	if !tracker.CoversFullDay(dayStart) {
		return
	}
	proxyDays := tracker.CompletedDaySnapshots(yesterday)
	if len(proxyDays) == 0 {
		return
	}
	var logRows []struct {
		App    string `db:"app"`
		ClassA int64  `db:"class_a"`
		ClassB int64  `db:"class_b"`
	}
	if err := app.DB().NewQuery(`SELECT app, COALESCE(SUM(class_a),0) AS class_a, COALESCE(SUM(class_b),0) AS class_b
		FROM app_usage_hourly WHERE hour >= {:start} AND hour < {:end} GROUP BY app`).
		Bind(dbx.Params{"start": dayStart.Format(time.RFC3339), "end": dayEnd.Format(time.RFC3339)}).
		All(&logRows); err != nil {
		return
	}
	logsByApp := map[string]int64{}
	for _, r := range logRows {
		logsByApp[r.App] = r.ClassA + r.ClassB
	}
	for appID, snap := range proxyDays {
		proxyReqs := snap.ClassA + snap.ClassB
		logReqs := logsByApp[appID]
		peak := max(proxyReqs, logReqs)
		if peak == 0 {
			continue
		}
		diff := math.Abs(float64(proxyReqs-logReqs)) / float64(peak)
		if peak < reconcileDriftMinRequests {
			if proxyReqs > 0 && diff <= reconcileDriftMinRatio {
				resolveIncidentByKey(app, "usage_reconcile_drift:"+appID, "system")
			}
			continue
		}
		if diff > reconcileDriftMinRatio {
			appRec, err := app.FindRecordById("apps", appID)
			if err != nil {
				continue
			}
			origin, owner := appIncidentOrigin(appRec)
			slug := appRec.GetString("slug")
			appName := appRec.GetString("name")
			appLabel := appIncidentLabel(appRec)
			recordIncident(app, incidentInput{
				DedupKey:       "usage_reconcile_drift:" + appID,
				Origin:         origin,
				Owner:          owner,
				Kind:           "usage_reconcile_drift",
				Severity:       dropapi.IncidentSeverityWarning,
				App:            appID,
				AppSlug:        slug,
				AppName:        appName,
				Product:        appRec.GetString("official_product"),
				ProductVersion: appRec.GetString("official_version"),
				Summary:        fmt.Sprintf("S3 metering drift for %s on %s: proxy saw %d reqs vs %d in access logs", appLabel, yesterday, proxyReqs, logReqs),
				Detail: map[string]any{
					"day":            yesterday,
					"proxy_requests": proxyReqs,
					"log_requests":   logReqs,
					"drift_percent":  int(math.Round(diff * 100)),
				},
			})
		} else {
			resolveIncidentByKey(app, "usage_reconcile_drift:"+appID, "system")
		}
	}
}

// scanExtendedPlatformIncidents runs inside scanPlatformIncidents (every 60s)
// to detect stuck cleanup queues, failing outbound wake webhooks, and
// repeatedly failing cron schedules.
func scanExtendedPlatformIncidents(app core.App, now time.Time) {
	nowUnix := now.UTC().Unix()
	st := observabilityStateOf(app)

	checkQueue := func(name, label string, pending int) {
		key := "cleanup_queue_stuck:" + name
		st.mu.Lock()
		if pending <= 0 {
			had := st.queuePendingTicks[name] > 0
			delete(st.queuePendingTicks, name)
			st.mu.Unlock()
			if had {
				resolveIncidentByKey(app, key, "system")
			}
			return
		}
		st.queuePendingTicks[name]++
		ticks := st.queuePendingTicks[name]
		st.mu.Unlock()
		if ticks >= cleanupStuckTicksThreshold {
			recordIncident(app, incidentInput{
				DedupKey: key,
				Kind:     "cleanup_queue_stuck",
				Severity: dropapi.IncidentSeverityWarning,
				Summary:  fmt.Sprintf("%s queue has %d item(s) stuck for %d+ minutes", label, pending, ticks),
				Detail: map[string]any{
					"queue":          name,
					"pending_count":  pending,
					"stuck_minutes":  ticks,
				},
			})
		}
	}

	var pendingSecrets int
	if err := app.DB().NewQuery("SELECT COUNT(*) FROM drop_secret_deletions").Row(&pendingSecrets); err == nil {
		checkQueue("secrets", "SSM secret cleanup", pendingSecrets)
	}
	var pendingApps int
	if err := app.DB().NewQuery("SELECT COUNT(*) FROM drop_app_deletions WHERE completed=0").Row(&pendingApps); err == nil {
		checkQueue("app_deletions", "App deletion cleanup", pendingApps)
	}
	var deletingDomains int
	if err := app.DB().NewQuery("SELECT COUNT(*) FROM drop_custom_domains WHERE state='deleting' AND updated < {:cut}").
		Bind(dbx.Params{"cut": nowUnix - 3600}).Row(&deletingDomains); err == nil {
		key := "cleanup_queue_stuck:custom_domains"
		if deletingDomains > 0 {
			recordIncident(app, incidentInput{
				DedupKey: key,
				Kind:     "cleanup_queue_stuck",
				Severity: dropapi.IncidentSeverityWarning,
				Summary:  fmt.Sprintf("%d custom domain deletion(s) stuck on Cloudflare edge for >1 hour", deletingDomains),
				Detail:   map[string]any{"queue": "custom_domains", "pending_count": deletingDomains},
			})
		} else {
			resolveIncidentByKey(app, key, "system")
		}
	}

	// Outbound admin wake webhook health.
	if disp := wakewebhook.FromApp(app); disp != nil {
		ws := disp.Status()
		if ws.Enabled && strings.TrimSpace(ws.LastError) != "" {
			recordIncident(app, incidentInput{
				DedupKey: "wake_webhook_failed",
				Kind:     "wake_webhook_failed",
				Severity: dropapi.IncidentSeverityWarning,
				Summary:  fmt.Sprintf("Outbound wake webhook delivery failed (%s)", cleanSingleLine(ws.LastError, 160)),
				Detail: map[string]any{
					"receiver_host":    ws.ReceiverHost,
					"last_status":      ws.LastStatus,
					"last_error":       cleanSingleLine(ws.LastError, 300),
					"last_delivery_at": ws.LastDeliveryAt,
				},
			})
		} else {
			resolveIncidentByKey(app, "wake_webhook_failed", "system")
		}
	}

	// Repeatedly failing cron schedules (3 consecutive failed runs on enabled
	// schedules of non-archived, non-deleting apps).
	var failingScheds []struct {
		ID        string `db:"id"`
		App       string `db:"app"`
		Name      string `db:"name"`
		JobName   string `db:"job_name"`
		LastError string `db:"last_error"`
	}
	if err := app.DB().NewQuery(`SELECT s.id, s.app, s.name, s.job_name, s.last_error
		FROM drop_schedules s
		JOIN apps a ON a.id = s.app
		WHERE s.kind='cron' AND s.enabled=1 AND s.last_status='failed'
		AND NOT a.archived AND NOT a.deleting`).All(&failingScheds); err == nil {
		for _, sc := range failingScheds {
			var states []string
			if err := app.DB().NewQuery(`SELECT state FROM drop_cron_jobs
				WHERE schedule_id={:sid} AND state IN ('complete','failed')
				ORDER BY finished_at DESC, created DESC LIMIT 3`).
				Bind(dbx.Params{"sid": sc.ID}).Column(&states); err == nil && len(states) == 3 &&
				states[0] == "failed" && states[1] == "failed" && states[2] == "failed" {
				appRec, aerr := app.FindRecordById("apps", sc.App)
				slug := sc.App
				appName := ""
				appLabel := sc.App
				product, version := "", ""
				origin, owner := "", ""
				if aerr == nil {
					slug = appRec.GetString("slug")
					appName = appRec.GetString("name")
					appLabel = appIncidentLabel(appRec)
					product = appRec.GetString("official_product")
					version = appRec.GetString("official_version")
					origin, owner = appIncidentOrigin(appRec)
				}
				recordIncident(app, incidentInput{
					DedupKey:       "app_cron_failed:" + sc.ID,
					Origin:         origin,
					Owner:          owner,
					Kind:           "app_cron_failed",
					Severity:       dropapi.IncidentSeverityWarning,
					App:            sc.App,
					AppSlug:        slug,
					AppName:        appName,
					Product:        product,
					ProductVersion: version,
					Summary:        fmt.Sprintf("Schedule %q (%s) failed 3+ consecutive runs for %s", sc.Name, sc.JobName, appLabel),
					Detail: map[string]any{
						"schedule_id": sc.ID,
						"schedule":    sc.Name,
						"job_name":    sc.JobName,
						"last_error":  cleanSingleLine(sc.LastError, 240),
					},
				})
			}
		}
	}
	// Auto-resolve cron incidents whose schedules recovered or were disabled/removed.
	var openCronKeys []string
	if err := app.DB().NewQuery("SELECT dedup_key FROM drop_incidents WHERE kind='app_cron_failed' AND status != 'resolved'").Column(&openCronKeys); err == nil {
		for _, key := range openCronKeys {
			sid := strings.TrimPrefix(key, "app_cron_failed:")
			var stillFailing bool
			_ = app.DB().NewQuery(`SELECT EXISTS(
				SELECT 1 FROM drop_schedules s JOIN apps a ON a.id=s.app
				WHERE s.id={:sid} AND s.enabled=1 AND s.last_status='failed' AND NOT a.archived AND NOT a.deleting
			)`).Bind(dbx.Params{"sid": sid}).Row(&stillFailing)
			if !stillFailing {
				resolveIncidentByKey(app, key, "system")
			}
		}
	}

	// Auto-resolve node_s3_upstream_error once the node has stayed online for
	// 2+ clean hours without new S3 proxy upstream errors.
	var openNodeS3 []struct {
		DedupKey string `db:"dedup_key"`
		Node     string `db:"node"`
		LastSeen int64  `db:"last_seen"`
	}
	if err := app.DB().NewQuery("SELECT dedup_key, node, last_seen FROM drop_incidents WHERE kind='node_s3_upstream_error' AND status != 'resolved'").All(&openNodeS3); err == nil {
		state := agentStateOf(app)
		for _, inc := range openNodeS3 {
			if inc.LastSeen <= 0 || now.UTC().Unix()-inc.LastSeen < int64(nodeS3AutoResolveAfter.Seconds()) {
				continue
			}
			n, nerr := app.FindRecordById(dropapi.NodeCollection, inc.Node)
			if nerr != nil || n.GetString("state") == dropapi.NodeDisabled || online(state, n, now) {
				resolveIncidentByKey(app, inc.DedupKey, "system")
			}
		}
	}

	// Auto-resolve warning-level, transport-only app_s3_upstream_error incidents
	// once the app's node has stayed online for 2+ clean hours without new errors.
	// Non-transport errors (4xx/5xx/STS) and critical incidents stay sticky.
	var openAppS3 []struct {
		DedupKey   string `db:"dedup_key"`
		Node       string `db:"node"`
		DetailJSON string `db:"detail_json"`
		LastSeen   int64  `db:"last_seen"`
	}
	if err := app.DB().NewQuery("SELECT dedup_key, node, detail_json, last_seen FROM drop_incidents WHERE kind='app_s3_upstream_error' AND severity='warning' AND status != 'resolved'").All(&openAppS3); err == nil {
		state := agentStateOf(app)
		for _, inc := range openAppS3 {
			if inc.LastSeen <= 0 || now.UTC().Unix()-inc.LastSeen < int64(appS3AutoResolveAfter.Seconds()) {
				continue
			}
			if !isTransportOnlyAppS3Detail(inc.DetailJSON) {
				continue
			}
			if inc.Node == "" {
				resolveIncidentByKey(app, inc.DedupKey, "system")
				continue
			}
			n, nerr := app.FindRecordById(dropapi.NodeCollection, inc.Node)
			if nerr != nil || n.GetString("state") == dropapi.NodeDisabled || online(state, n, now) {
				resolveIncidentByKey(app, inc.DedupKey, "system")
			}
		}
	}

	scanControlPlaneIncidents(app)
}

func isTransportOnlyAppS3Detail(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	var d struct {
		Delta4xx       int64 `json:"delta_4xx"`
		Delta5xx       int64 `json:"delta_5xx"`
		DeltaSTS       int64 `json:"delta_sts"`
		DeltaTransport int64 `json:"delta_transport"`
		TransportOnly  *bool `json:"transport_only"`
	}
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		return false
	}
	if d.TransportOnly != nil {
		return *d.TransportOnly
	}
	return d.Delta4xx == 0 && d.Delta5xx == 0 && d.DeltaSTS == 0 && d.DeltaTransport > 0
}

func isStorageAlertKind(kind string) bool {
	return slices.Contains(storageAlertKinds, kind)
}

func isPlatformAlertKind(kind string) bool {
	return slices.Contains(platformAlertKinds, kind)
}
