package dropserver

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const (
	appMemoryStateKey      = "dropAppMemoryState"
	appMemoryFlushInterval = 5 * time.Minute
	appMemoryWindowDays    = 7
	appMemoryRetentionDays = 14
	appMemoryPeakJumpMiB   = 16

	upsizeSustainedPeakPct    = 85
	upsizeSustainedP95Pct     = 80
	upsizeSustainedMinSec     = 600 // 10 active minutes
	upsizeFaultsPerSec        = 250
	upsizeCriticalPeakPct     = 92
	upsizeCriticalMinSec      = 300 // 5 active minutes
	upsizeTargetHeadroomPct   = 65
	downsizeMaxPeakPct        = 40
	downsizeTargetHeadroomPct = 60
	downsizeDiskMaxPct        = 70
	downsizeMinActiveSec      = 7200  // 2 active hours
	downsizeMinHours          = 6     // 6 distinct UTC hours
	downsizeMinSpanSec        = 86400 // 24h wall-clock span at current tier
	rightSizedMinActiveSec    = 1800  // 30 active minutes
	rightSizedMinHours        = 2     // 2 distinct UTC hours
	maxResourceTier           = 8
)

type appMemoryCursor struct {
	deploymentID        string
	tier                int
	oomKills            int64
	thrashKills         int64
	majorFaults         int64
	activeSampleSeconds int64
	lastCurrentMiB      int
	lastPeakMiB         int
	lastLimitMiB        int
	lastMeasuredAt      int64
	flushedAt           time.Time
	flushedPeakMiB      int
	flushedHour         int64

	// Pending deltas buffered in memory since the last SQLite flush.
	pendingHour         int64
	pendingPeakMiB      int
	pendingSumCurrent   int64
	pendingSampleCount  int64
	pendingActiveSec    int64
	pendingOOM          int64
	pendingThrash       int64
	pendingFaults       int64
	pendingLimitMiB     int
}

type appMemoryState struct {
	mu      sync.Mutex
	cursors map[string]*appMemoryCursor
}

func appMemoryStateOf(app core.App) *appMemoryState {
	return app.Store().GetOrSet(appMemoryStateKey, func() any {
		return &appMemoryState{cursors: map[string]*appMemoryCursor{}}
	}).(*appMemoryState)
}

func appTierMultiplier(app *core.Record) int {
	mem := app.GetInt("memory_mib")
	if mem <= 0 {
		return 1
	}
	tier := (mem + 128) / 256
	if tier < 1 {
		return 1
	}
	if tier > maxResourceTier {
		return maxResourceTier
	}
	return tier
}

func estimatedCeilingMiB(tier int, measuredLimitMiB, currentTier int) int {
	if tier < 1 {
		tier = 1
	}
	if measuredLimitMiB > 0 && currentTier >= 1 {
		projected := measuredLimitMiB + (tier-currentTier)*256
		if projected >= 64 {
			return projected
		}
	}
	if tier == 1 {
		return 213
	}
	return tier*256 - 43
}

func observeAppMemory(app core.App, node, appRec *core.Record, m *dropapi.AppMemoryTelemetry, now time.Time) {
	if m == nil || !m.Valid() {
		return
	}
	dep := deploymentID(appRec)
	if m.DeploymentID == "" || m.DeploymentID != dep {
		return
	}
	measuredTime, err := time.Parse(time.RFC3339Nano, m.MeasuredAt)
	if err != nil {
		return
	}
	measuredUnix := measuredTime.UTC().Unix()
	nowUnix := now.UTC().Unix()
	if measuredUnix > nowUnix+60 || nowUnix-measuredUnix > 3600 {
		return
	}
	tier := appTierMultiplier(appRec)
	hour := (nowUnix / 3600) * 3600
	limitMiB := m.LimitMiB
	if limitMiB <= 0 {
		limitMiB = estimatedCeilingMiB(tier, 0, tier)
	}
	peakMiB := max(m.PeakMiB, m.CurrentMiB)

	st := appMemoryStateOf(app)
	st.mu.Lock()
	cur := st.cursors[appRec.Id]
	if cur == nil {
		var row struct {
			DeploymentID        string `db:"deployment_id"`
			Tier                int    `db:"tier_multiplier"`
			OOMKills            int64  `db:"oom_kills"`
			ThrashKills         int64  `db:"thrash_kills"`
			MajorFaults         int64  `db:"major_faults"`
			ActiveSampleSeconds int64  `db:"active_sample_seconds"`
			LastCurrentMiB      int    `db:"last_current_mib"`
			LastPeakMiB         int    `db:"last_peak_mib"`
			LastLimitMiB        int    `db:"last_limit_mib"`
			LastMeasuredAt      int64  `db:"last_measured_at"`
			Updated             int64  `db:"updated"`
		}
		if qerr := app.DB().NewQuery(`SELECT deployment_id, tier_multiplier, oom_kills, thrash_kills, major_faults,
			active_sample_seconds, last_current_mib, last_peak_mib, last_limit_mib, last_measured_at, updated
			FROM drop_app_memory_cursors WHERE app={:app}`).Bind(dbx.Params{"app": appRec.Id}).One(&row); qerr == nil {
			cur = &appMemoryCursor{
				deploymentID:        row.DeploymentID,
				tier:                row.Tier,
				oomKills:            row.OOMKills,
				thrashKills:         row.ThrashKills,
				majorFaults:         row.MajorFaults,
				activeSampleSeconds: row.ActiveSampleSeconds,
				lastCurrentMiB:      row.LastCurrentMiB,
				lastPeakMiB:         row.LastPeakMiB,
				lastLimitMiB:        row.LastLimitMiB,
				lastMeasuredAt:      row.LastMeasuredAt,
				flushedAt:           time.Unix(row.Updated, 0).UTC(),
				flushedPeakMiB:      row.LastPeakMiB,
				flushedHour:         (row.Updated / 3600) * 3600,
			}
			st.cursors[appRec.Id] = cur
		}
	}

	var dOOM, dThrash, dFaults, dActive int64
	if cur == nil || cur.deploymentID != dep || cur.tier != tier {
		dOOM = m.OOMKills
		dThrash = m.ThrashKills
		dFaults = m.MajorFaults
		dActive = m.ActiveSampleSeconds
		cur = &appMemoryCursor{
			deploymentID: dep,
			tier:         tier,
			pendingHour:  hour,
		}
		st.cursors[appRec.Id] = cur
	} else {
		// Skip duplicate reports of the exact same guest measurement when no kill counter advanced.
		if measuredUnix <= cur.lastMeasuredAt && m.OOMKills <= cur.oomKills && m.ThrashKills <= cur.thrashKills {
			st.mu.Unlock()
			return
		}
		if m.OOMKills >= cur.oomKills {
			dOOM = m.OOMKills - cur.oomKills
		} else {
			dOOM = m.OOMKills
		}
		if m.ThrashKills >= cur.thrashKills {
			dThrash = m.ThrashKills - cur.thrashKills
		} else {
			dThrash = m.ThrashKills
		}
		if m.MajorFaults >= cur.majorFaults {
			dFaults = m.MajorFaults - cur.majorFaults
		} else {
			dFaults = m.MajorFaults
		}
		if m.ActiveSampleSeconds >= cur.activeSampleSeconds {
			dActive = m.ActiveSampleSeconds - cur.activeSampleSeconds
		} else {
			dActive = m.ActiveSampleSeconds
		}
	}

	// If the UTC hour rolled over while deltas were buffered, flush the previous hour immediately.
	var prevFlush *memoryFlushBatch
	if cur.pendingSampleCount > 0 && cur.pendingHour != 0 && cur.pendingHour != hour {
		prevFlush = takePendingFlush(cur)
	}

	cur.oomKills = m.OOMKills
	cur.thrashKills = m.ThrashKills
	cur.majorFaults = m.MajorFaults
	cur.activeSampleSeconds = m.ActiveSampleSeconds
	cur.lastCurrentMiB = m.CurrentMiB
	cur.lastPeakMiB = peakMiB
	cur.lastLimitMiB = limitMiB
	cur.lastMeasuredAt = measuredUnix

	cur.pendingHour = hour
	cur.pendingPeakMiB = max(cur.pendingPeakMiB, peakMiB)
	cur.pendingSumCurrent += int64(m.CurrentMiB)
	cur.pendingSampleCount++
	cur.pendingActiveSec += dActive
	cur.pendingOOM += dOOM
	cur.pendingThrash += dThrash
	cur.pendingFaults += dFaults
	cur.pendingLimitMiB = limitMiB

	peakJumped := cur.flushedHour != hour || cur.pendingPeakMiB >= cur.flushedPeakMiB+appMemoryPeakJumpMiB
	shouldFlush := prevFlush != nil || dOOM > 0 || dThrash > 0 || peakJumped ||
		cur.flushedAt.IsZero() || now.Sub(cur.flushedAt) >= appMemoryFlushInterval

	var currentFlush *memoryFlushBatch
	if shouldFlush {
		currentFlush = takePendingFlush(cur)
		cur.flushedAt = now
		cur.flushedHour = hour
		if currentFlush != nil {
			cur.flushedPeakMiB = max(cur.flushedPeakMiB, currentFlush.peakMiB)
			if prevFlush != nil {
				cur.flushedPeakMiB = currentFlush.peakMiB
			}
		}
	}
	cursorSnap := *cur
	st.mu.Unlock()

	if prevFlush != nil {
		persistMemoryBatch(app, appRec, prevFlush, nowUnix)
	}
	if currentFlush != nil {
		persistMemoryBatch(app, appRec, currentFlush, nowUnix)
		persistMemoryCursor(app, appRec.Id, cursorSnap, nowUnix)
	}

	maybeRecordMemoryIncidents(app, node, appRec, dOOM, dThrash, now)
}

type memoryFlushBatch struct {
	hour         int64
	deploymentID string
	tier         int
	limitMiB     int
	peakMiB      int
	sumCurrent   int64
	sampleCount  int64
	activeSec    int64
	oomKills     int64
	thrashKills  int64
	majorFaults  int64
}

func takePendingFlush(cur *appMemoryCursor) *memoryFlushBatch {
	if cur.pendingSampleCount == 0 && cur.pendingOOM == 0 && cur.pendingThrash == 0 && cur.pendingActiveSec == 0 {
		return nil
	}
	b := &memoryFlushBatch{
		hour:         cur.pendingHour,
		deploymentID: cur.deploymentID,
		tier:         cur.tier,
		limitMiB:     cur.pendingLimitMiB,
		peakMiB:      cur.pendingPeakMiB,
		sumCurrent:   cur.pendingSumCurrent,
		sampleCount:  cur.pendingSampleCount,
		activeSec:    cur.pendingActiveSec,
		oomKills:     cur.pendingOOM,
		thrashKills:  cur.pendingThrash,
		majorFaults:  cur.pendingFaults,
	}
	cur.pendingPeakMiB = 0
	cur.pendingSumCurrent = 0
	cur.pendingSampleCount = 0
	cur.pendingActiveSec = 0
	cur.pendingOOM = 0
	cur.pendingThrash = 0
	cur.pendingFaults = 0
	return b
}

func persistMemoryCursor(app core.App, appID string, cur appMemoryCursor, nowUnix int64) {
	_ = waitExec(app, `INSERT INTO drop_app_memory_cursors(
		app, deployment_id, tier_multiplier, oom_kills, thrash_kills, major_faults,
		active_sample_seconds, last_current_mib, last_peak_mib, last_limit_mib, last_measured_at, updated
	) VALUES (
		{:app}, {:dep}, {:tier}, {:oom}, {:thrash}, {:faults},
		{:active}, {:cur}, {:peak}, {:limit}, {:measured}, {:now}
	) ON CONFLICT(app) DO UPDATE SET
		deployment_id=excluded.deployment_id,
		tier_multiplier=excluded.tier_multiplier,
		oom_kills=excluded.oom_kills,
		thrash_kills=excluded.thrash_kills,
		major_faults=excluded.major_faults,
		active_sample_seconds=excluded.active_sample_seconds,
		last_current_mib=excluded.last_current_mib,
		last_peak_mib=excluded.last_peak_mib,
		last_limit_mib=excluded.last_limit_mib,
		last_measured_at=excluded.last_measured_at,
		updated=excluded.updated`, dbx.Params{
		"app":      appID,
		"dep":      cur.deploymentID,
		"tier":     cur.tier,
		"oom":      cur.oomKills,
		"thrash":   cur.thrashKills,
		"faults":   cur.majorFaults,
		"active":   cur.activeSampleSeconds,
		"cur":      cur.lastCurrentMiB,
		"peak":     cur.lastPeakMiB,
		"limit":    cur.lastLimitMiB,
		"measured": cur.lastMeasuredAt,
		"now":      nowUnix,
	})
}

func persistMemoryBatch(app core.App, appRec *core.Record, b *memoryFlushBatch, nowUnix int64) {
	product := appRec.GetString("official_product")
	version := appRec.GetString("official_version")
	// If the app resized tier within the same UTC hour, replace the bucket with the new tier's data
	// so pre-resize peaks never pollute post-resize evaluations.
	_ = waitExec(app, `INSERT INTO drop_app_memory_hourly(
		app, hour, deployment_id, tier_multiplier, product, product_version,
		limit_mib, peak_mib, sum_current_mib, sample_count,
		active_sample_seconds, oom_kills, thrash_kills, major_faults, updated
	) VALUES (
		{:app}, {:hour}, {:dep}, {:tier}, {:product}, {:ver},
		{:limit}, {:peak}, {:sum}, {:cnt},
		{:active}, {:oom}, {:thrash}, {:faults}, {:now}
	) ON CONFLICT(app, hour) DO UPDATE SET
		deployment_id=excluded.deployment_id,
		product=excluded.product,
		product_version=excluded.product_version,
		limit_mib=CASE WHEN tier_multiplier != excluded.tier_multiplier THEN excluded.limit_mib
		               WHEN excluded.limit_mib > 0 THEN excluded.limit_mib ELSE limit_mib END,
		peak_mib=CASE WHEN tier_multiplier != excluded.tier_multiplier THEN excluded.peak_mib
		              ELSE MAX(peak_mib, excluded.peak_mib) END,
		sum_current_mib=CASE WHEN tier_multiplier != excluded.tier_multiplier THEN excluded.sum_current_mib
		                     ELSE sum_current_mib + excluded.sum_current_mib END,
		sample_count=CASE WHEN tier_multiplier != excluded.tier_multiplier THEN excluded.sample_count
		                  ELSE sample_count + excluded.sample_count END,
		active_sample_seconds=CASE WHEN tier_multiplier != excluded.tier_multiplier THEN excluded.active_sample_seconds
		                           ELSE active_sample_seconds + excluded.active_sample_seconds END,
		oom_kills=CASE WHEN tier_multiplier != excluded.tier_multiplier THEN excluded.oom_kills
		               ELSE oom_kills + excluded.oom_kills END,
		thrash_kills=CASE WHEN tier_multiplier != excluded.tier_multiplier THEN excluded.thrash_kills
		                  ELSE thrash_kills + excluded.thrash_kills END,
		major_faults=CASE WHEN tier_multiplier != excluded.tier_multiplier THEN excluded.major_faults
		                  ELSE major_faults + excluded.major_faults END,
		tier_multiplier=excluded.tier_multiplier,
		updated=excluded.updated`, dbx.Params{
		"app":     appRec.Id,
		"hour":    b.hour,
		"dep":     b.deploymentID,
		"tier":    b.tier,
		"product": product,
		"ver":     version,
		"limit":   b.limitMiB,
		"peak":    b.peakMiB,
		"sum":     b.sumCurrent,
		"cnt":     b.sampleCount,
		"active":  b.activeSec,
		"oom":     b.oomKills,
		"thrash":  b.thrashKills,
		"faults":  b.majorFaults,
		"now":     nowUnix,
	})
}

func maybeRecordMemoryIncidents(app core.App, node, appRec *core.Record, dOOM, dThrash int64, now time.Time) {
	slug := appRec.GetString("slug")
	appName := appRec.GetString("name")
	appLabel := appIncidentLabel(appRec)
	product := appRec.GetString("official_product")
	version := appRec.GetString("official_version")
	origin, owner := appIncidentOrigin(appRec)
	tier := appTierMultiplier(appRec)

	summary := appMemorySummaryForApp(app, appRec, now, false)
	rec := summary.Recommendation

	if dOOM > 0 || dThrash > 0 {
		sev := dropapi.IncidentSeverityWarning
		if summary.OOMKills+summary.ThrashKills >= 2 || summary.ThrashKills > 0 {
			sev = dropapi.IncidentSeverityCritical
		}
		recordIncident(app, incidentInput{
			DedupKey:       "app_memory_oom:" + appRec.Id,
			Origin:         origin,
			Owner:          owner,
			Kind:           "app_memory_oom",
			Severity:       sev,
			App:            appRec.Id,
			AppSlug:        slug,
			AppName:        appName,
			Product:        product,
			ProductVersion: version,
			Node:           node.Id,
			NodeName:       node.GetString("name"),
			Summary: fmt.Sprintf(
				"App %s hit memory limit on %d× (%d OOM, %d thrash kills; recommended %d×)",
				appLabel, tier, summary.OOMKills, summary.ThrashKills, max(tier, rec.RecommendedTier),
			),
			Detail: map[string]any{
				"current_tier":     tier,
				"recommended_tier": rec.RecommendedTier,
				"peak_mib":         summary.PeakMiB,
				"limit_mib":        summary.LimitMiB,
				"peak_percent":     summary.PeakPercent,
				"oom_kills":        summary.OOMKills,
				"thrash_kills":     summary.ThrashKills,
				"reason":           rec.Reason,
			},
		})
		if !appRec.GetBool("developer_private") && product != "" && version != "" {
			since24h := now.Add(-24 * time.Hour).UTC().Unix()
			var affectedApps int
			var totalKills int64
			_ = app.DB().NewQuery(`SELECT COUNT(DISTINCT app), COALESCE(SUM(oom_kills + thrash_kills), 0)
				FROM drop_app_memory_hourly
				WHERE product={:p} AND product_version={:v} AND hour >= {:since} AND (oom_kills > 0 OR thrash_kills > 0)`).
				Bind(dbx.Params{"p": product, "v": version, "since": since24h}).Row(&affectedApps, &totalKills)
			if affectedApps >= 2 {
				recordIncident(app, incidentInput{
					DedupKey:       "product_memory_oom:" + product + ":" + version,
					Origin:         dropapi.IncidentOriginCatalog,
					Kind:           "product_memory_oom",
					Severity:       dropapi.IncidentSeverityCritical,
					Product:        product,
					ProductVersion: version,
					Summary: fmt.Sprintf(
						"Catalog memory undersizing: %d instances of %s %s had %d OOM/thrash kills in 24h",
						affectedApps, product, version, totalKills,
					),
					Detail: map[string]any{
						"affected_apps":    affectedApps,
						"kills_24h":        totalKills,
						"current_tier":     tier,
						"recommended_tier": rec.RecommendedTier,
					},
				})
			}
		}
		return
	}

	if summary.OOMKills == 0 && summary.ThrashKills == 0 && rec.Status == dropapi.MemoryStatusUpsize {
		recordIncident(app, incidentInput{
			DedupKey:       "app_memory_pressure:" + appRec.Id,
			Origin:         origin,
			Owner:          owner,
			Kind:           "app_memory_pressure",
			Severity:       dropapi.IncidentSeverityWarning,
			App:            appRec.Id,
			AppSlug:        slug,
			AppName:        appName,
			Product:        product,
			ProductVersion: version,
			Node:           node.Id,
			NodeName:       node.GetString("name"),
			Summary: fmt.Sprintf(
				"App %s under sustained memory pressure on %d× (peak %d%% of %d MiB; recommended %d×)",
				appLabel, tier, summary.PeakPercent, summary.LimitMiB, rec.RecommendedTier,
			),
			Detail: map[string]any{
				"current_tier":     tier,
				"recommended_tier": rec.RecommendedTier,
				"peak_mib":         summary.PeakMiB,
				"limit_mib":        summary.LimitMiB,
				"peak_percent":     summary.PeakPercent,
				"reason":           rec.Reason,
			},
		})
	}
}

// resolveMemoryIncidents clears active memory incidents after an app changes tier.
func resolveMemoryIncidents(app core.App, appID string) {
	resolveIncidentByKey(app, "app_memory_oom:"+appID, "system")
	resolveIncidentByKey(app, "app_memory_pressure:"+appID, "system")
}

// deleteAppMemoryData removes private memory telemetry rows when an app is permanently deleted.
func deleteAppMemoryData(app core.App, appID string) {
	st := appMemoryStateOf(app)
	st.mu.Lock()
	delete(st.cursors, appID)
	st.mu.Unlock()
	_ = waitExec(app, "DELETE FROM drop_app_memory_hourly WHERE app={:app}", dbx.Params{"app": appID})
	_ = waitExec(app, "DELETE FROM drop_app_memory_cursors WHERE app={:app}", dbx.Params{"app": appID})
}

// pruneAppMemoryData enforces bounded 14-day retention on per-app memory tables.
func pruneAppMemoryData(app core.App, now time.Time) {
	cutoff := now.Add(-appMemoryRetentionDays * 24 * time.Hour).UTC().Unix()
	_ = waitExec(app, "DELETE FROM drop_app_memory_hourly WHERE hour < {:cutoff}", dbx.Params{"cutoff": cutoff})
	_ = waitExec(app, "DELETE FROM drop_app_memory_cursors WHERE updated < {:cutoff}", dbx.Params{"cutoff": cutoff})
}

type memoryHourRow struct {
	Hour                int64 `db:"hour"`
	Tier                int   `db:"tier_multiplier"`
	LimitMiB            int   `db:"limit_mib"`
	PeakMiB             int   `db:"peak_mib"`
	SumCurrentMiB       int64 `db:"sum_current_mib"`
	SampleCount         int64 `db:"sample_count"`
	ActiveSampleSeconds int64 `db:"active_sample_seconds"`
	OOMKills            int64 `db:"oom_kills"`
	ThrashKills         int64 `db:"thrash_kills"`
	MajorFaults         int64 `db:"major_faults"`
	Updated             int64 `db:"updated"`
}

type memoryRightsizingInput struct {
	CurrentTier        int
	MinTier            int
	DeveloperPrivate   bool
	DiskUsedBytes      int64
	HasDiskUsed        bool
	LatestCurrentMiB   int
	LatestLimitMiB     int
	LatestMeasuredUnix int64
	NowUnix            int64
	Hours              []memoryHourRow
	IncludeHourly      bool
}

// evaluateMemoryRightsizing computes the deterministic, explainable memory
// summary and tier recommendation from bounded hourly samples at CurrentTier.
func evaluateMemoryRightsizing(in memoryRightsizingInput) dropapi.AppMemorySummary {
	tier := max(1, min(maxResourceTier, in.CurrentTier))
	minTier := max(1, min(maxResourceTier, in.MinTier))

	var (
		peakMiB         int
		limitMiB        = in.LatestLimitMiB
		oomKills        int64
		thrashKills     int64
		majorFaults     int64
		activeSeconds   int64
		firstHour       int64
		lastHour        int64
		observedHours   int
		hourlyPeaks     []int
		maxHighFaultPS  float64
		hourlyOut       []dropapi.AppMemoryHour
	)

	for _, h := range in.Hours {
		if h.Tier != tier {
			continue
		}
		if h.LimitMiB > 0 && limitMiB == 0 {
			limitMiB = h.LimitMiB
		}
		if h.PeakMiB > peakMiB {
			peakMiB = h.PeakMiB
		}
		oomKills += h.OOMKills
		thrashKills += h.ThrashKills
		majorFaults += h.MajorFaults
		activeSeconds += h.ActiveSampleSeconds
		if h.SampleCount > 0 || h.ActiveSampleSeconds > 0 || h.OOMKills > 0 || h.ThrashKills > 0 {
			observedHours++
			if firstHour == 0 || h.Hour < firstHour {
				firstHour = h.Hour
			}
			if h.Hour > lastHour {
				lastHour = h.Hour
			}
			hourlyPeaks = append(hourlyPeaks, h.PeakMiB)
			hLimit := h.LimitMiB
			if hLimit <= 0 {
				hLimit = estimatedCeilingMiB(tier, limitMiB, tier)
			}
			if hLimit > 0 && h.PeakMiB*100 >= hLimit*upsizeSustainedPeakPct && h.ActiveSampleSeconds > 0 {
				fps := float64(h.MajorFaults) / float64(h.ActiveSampleSeconds)
				if fps > maxHighFaultPS {
					maxHighFaultPS = fps
				}
			}
		}
		if in.IncludeHourly {
			avgMiB := h.PeakMiB
			if h.SampleCount > 0 {
				avgMiB = int((h.SumCurrentMiB + h.SampleCount/2) / h.SampleCount)
			}
			hLimit := h.LimitMiB
			if hLimit <= 0 {
				hLimit = estimatedCeilingMiB(tier, limitMiB, tier)
			}
			hourlyOut = append(hourlyOut, dropapi.AppMemoryHour{
				Hour:                time.Unix(h.Hour, 0).UTC().Format(time.RFC3339),
				TierMultiplier:      h.Tier,
				LimitMiB:            hLimit,
				PeakMiB:             h.PeakMiB,
				AvgMiB:              avgMiB,
				ActiveSampleSeconds: h.ActiveSampleSeconds,
				OOMKills:            h.OOMKills,
				ThrashKills:         h.ThrashKills,
				MajorFaults:         h.MajorFaults,
			})
		}
	}

	if limitMiB <= 0 {
		limitMiB = estimatedCeilingMiB(tier, 0, tier)
	}
	if in.LatestCurrentMiB > peakMiB {
		peakMiB = in.LatestCurrentMiB
	}
	peakPct := 0
	if limitMiB > 0 && peakMiB > 0 {
		peakPct = min(100, (peakMiB*100+limitMiB/2)/limitMiB)
	}

	// Compute p95 hourly peak percent (with >=2 hours, tolerates a single startup blip).
	p95PeakPct := peakPct
	if len(hourlyPeaks) >= 2 && limitMiB > 0 {
		sorted := slices.Clone(hourlyPeaks)
		slices.Sort(sorted)
		idx := (len(sorted)*95 + 99)/100 - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(sorted) {
			idx = len(sorted) - 1
		}
		p95PeakPct = min(100, (sorted[idx]*100+limitMiB/2)/limitMiB)
	}

	spanSeconds := int64(0)
	if firstHour > 0 && lastHour >= firstHour {
		spanSeconds = (lastHour - firstHour) + 3600
	}

	rec := dropapi.AppMemoryRecommendation{
		Status:      dropapi.MemoryStatusInsufficientData,
		CurrentTier: tier,
	}

	// 1. UPSIZE (fast reaction: stability first)
	hasKills := oomKills > 0 || thrashKills > 0
	sustainedHigh := activeSeconds >= upsizeSustainedMinSec && peakPct >= upsizeSustainedPeakPct &&
		(p95PeakPct >= upsizeSustainedP95Pct || maxHighFaultPS >= upsizeFaultsPerSec)
	criticalSpike := activeSeconds >= upsizeCriticalMinSec && peakPct >= upsizeCriticalPeakPct

	if tier < maxResourceTier && (hasKills || sustainedHigh || criticalSpike) {
		target := tier + 1
		for candidate := tier + 1; candidate <= maxResourceTier; candidate++ {
			candLimit := estimatedCeilingMiB(candidate, limitMiB, tier)
			if candLimit > 0 && peakMiB*100 <= candLimit*upsizeTargetHeadroomPct {
				target = candidate
				break
			}
			target = candidate
		}
		rec.Status = dropapi.MemoryStatusUpsize
		rec.RecommendedTier = target
		ceilingPhrase := fmt.Sprintf("(%d MiB ceiling)", limitMiB)
		if peakMiB > 0 {
			ceilingPhrase = fmt.Sprintf("(peak %d MiB / %d MiB ceiling)", peakMiB, limitMiB)
		}
		switch {
		case oomKills > 0 && thrashKills > 0:
			rec.Reason = fmt.Sprintf(
				"Observed %d out-of-memory and %d thrashing kills on %d× %s. Increase to %d× (%d MiB RAM) for headroom.",
				oomKills, thrashKills, tier, ceilingPhrase, target, target*256,
			)
		case oomKills > 0:
			rec.Reason = fmt.Sprintf(
				"Observed %d out-of-memory kill%s on %d× %s. Increase to %d× (%d MiB RAM) for headroom.",
				oomKills, pluralS(oomKills), tier, ceilingPhrase, target, target*256,
			)
		case thrashKills > 0:
			rec.Reason = fmt.Sprintf(
				"Observed %d memory-thrashing kill%s on %d× %s. Increase to %d× (%d MiB RAM) for headroom.",
				thrashKills, pluralS(thrashKills), tier, ceilingPhrase, target, target*256,
			)
		default:
			rec.Reason = fmt.Sprintf(
				"Peak working-set memory reached %d MiB (%d%% of %d MiB ceiling) on %d×. Increase to %d× (%d MiB RAM) to avoid OOM restarts.",
				peakMiB, peakPct, limitMiB, tier, target, target*256,
			)
		}
	} else if !hasKills && tier > minTier &&
		activeSeconds >= downsizeMinActiveSec &&
		observedHours >= downsizeMinHours &&
		spanSeconds >= downsizeMinSpanSec &&
		peakPct <= downsizeMaxPeakPct {
		// 2. DOWNSIZE (conservative: hysteresis + disk safety guard + catalog floor)
		target := tier
		for candidate := minTier; candidate < tier; candidate++ {
			candLimit := estimatedCeilingMiB(candidate, limitMiB, tier)
			if candLimit <= 0 || peakMiB*100 > candLimit*downsizeTargetHeadroomPct {
				continue
			}
			if in.HasDiskUsed {
				candDiskBytes := int64(candidate) * 2048 * (1 << 20)
				if in.DiskUsedBytes*100 > candDiskBytes*downsizeDiskMaxPct {
					continue
				}
			}
			target = candidate
			break
		}
		if target < tier {
			savings := tier - target
			rec.Status = dropapi.MemoryStatusDownsize
			rec.RecommendedTier = target
			rec.SavingsCreditsPerHour = savings
			rec.Reason = fmt.Sprintf(
				"Peak working-set memory stayed at %d MiB (%d%% of %d MiB ceiling) across %.1f active hours over %d UTC hours with zero OOM kills. Switching from %d× to %d× (%d MiB RAM) saves %d credit%s per awake hour.",
				peakMiB, peakPct, limitMiB, float64(activeSeconds)/3600.0, observedHours,
				tier, target, target*256, savings, pluralS(int64(savings)),
			)
		} else {
			rec.Status = dropapi.MemoryStatusRightSized
			rec.RecommendedTier = tier
			rec.Reason = fmt.Sprintf(
				"Memory peak stayed low (%d MiB / %d%%) on %d×, but local disk usage or minimum tier constraints keep %d× as the right size.",
				peakMiB, peakPct, tier, tier,
			)
		}
	} else if !hasKills && activeSeconds >= rightSizedMinActiveSec && observedHours >= rightSizedMinHours {
		// 3. RIGHT-SIZED
		rec.Status = dropapi.MemoryStatusRightSized
		rec.RecommendedTier = tier
		rec.Reason = fmt.Sprintf(
			"Peak working-set memory reached %d MiB (%d%% of %d MiB ceiling) across %.1f active hours with zero OOM kills. %d× is well sized.",
			peakMiB, peakPct, limitMiB, float64(activeSeconds)/3600.0, tier,
		)
	} else if hasKills && tier == maxResourceTier {
		rec.Status = dropapi.MemoryStatusUpsize
		rec.RecommendedTier = maxResourceTier
		rec.Reason = fmt.Sprintf(
			"Observed %d OOM/thrash kill%s at the maximum %d× tier (%d MiB ceiling). Reduce the app's peak memory footprint.",
			oomKills+thrashKills, pluralS(oomKills+thrashKills), maxResourceTier, limitMiB,
		)
	} else {
		// 4. INSUFFICIENT DATA
		rec.Status = dropapi.MemoryStatusInsufficientData
		if activeSeconds > 0 {
			rec.Reason = fmt.Sprintf(
				"Not enough usage data yet (%d min active across %d hour%s on %d×). Recommendations appear after sustained active usage or any memory kill.",
				max(1, int(activeSeconds/60)), observedHours, pluralS(int64(observedHours)), tier,
			)
		} else {
			rec.Reason = "Not enough usage data yet. Recommendations appear once the app has active runtime samples."
		}
	}

	if in.DeveloperPrivate && rec.Status != dropapi.MemoryStatusInsufficientData {
		hint := rec.RecommendedTier
		if hint < 1 {
			hint = tier
		}
		rec.ManifestTierHint = hint
		rec.ManifestNote = fmt.Sprintf(
			"Observed evidence supports %d× (%d MiB RAM) as minimum_multiplier for catalog submission.",
			hint, hint*256,
		)
	}

	measuredAt := ""
	if in.LatestMeasuredUnix > 0 {
		measuredAt = time.Unix(in.LatestMeasuredUnix, 0).UTC().Format(time.RFC3339)
	}
	return dropapi.AppMemorySummary{
		WindowDays:          appMemoryWindowDays,
		CurrentMiB:          in.LatestCurrentMiB,
		PeakMiB:             peakMiB,
		LimitMiB:            limitMiB,
		PeakPercent:         peakPct,
		OOMKills:            oomKills,
		ThrashKills:         thrashKills,
		MajorFaults:         majorFaults,
		ActiveSampleSeconds: activeSeconds,
		ObservedHours:       observedHours,
		MeasuredAt:          measuredAt,
		Recommendation:      rec,
		Hourly:              hourlyOut,
	}
}

func pluralS(n int64) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func appMemorySummaryForApp(app core.App, appRec *core.Record, now time.Time, includeHourly bool) *dropapi.AppMemorySummary {
	tier := appTierMultiplier(appRec)
	minTier := max(1, appRec.GetInt("official_minimum"))
	since := now.Add(-appMemoryWindowDays * 24 * time.Hour).UTC().Unix()

	var rows []memoryHourRow
	_ = app.DB().NewQuery(`SELECT hour, tier_multiplier, limit_mib, peak_mib, sum_current_mib, sample_count,
		active_sample_seconds, oom_kills, thrash_kills, major_faults, updated
		FROM drop_app_memory_hourly
		WHERE app={:app} AND hour >= {:since} AND tier_multiplier={:tier}
		ORDER BY hour ASC`).
		Bind(dbx.Params{"app": appRec.Id, "since": since, "tier": tier}).All(&rows)

	var latestCurrentMiB, latestLimitMiB int
	var latestMeasured int64

	// Merge any buffered in-memory samples not yet flushed to SQLite so live reads are immediate.
	st := appMemoryStateOf(app)
	st.mu.Lock()
	if cur := st.cursors[appRec.Id]; cur != nil && cur.tier == tier && cur.deploymentID == deploymentID(appRec) {
		latestCurrentMiB = cur.lastCurrentMiB
		latestLimitMiB = cur.lastLimitMiB
		latestMeasured = cur.lastMeasuredAt
		if cur.pendingSampleCount > 0 || cur.pendingOOM > 0 || cur.pendingThrash > 0 || cur.pendingActiveSec > 0 {
			merged := false
			for i := range rows {
				if rows[i].Hour == cur.pendingHour {
					rows[i].PeakMiB = max(rows[i].PeakMiB, cur.pendingPeakMiB)
					rows[i].SumCurrentMiB += cur.pendingSumCurrent
					rows[i].SampleCount += cur.pendingSampleCount
					rows[i].ActiveSampleSeconds += cur.pendingActiveSec
					rows[i].OOMKills += cur.pendingOOM
					rows[i].ThrashKills += cur.pendingThrash
					rows[i].MajorFaults += cur.pendingFaults
					if cur.pendingLimitMiB > 0 {
						rows[i].LimitMiB = cur.pendingLimitMiB
					}
					merged = true
					break
				}
			}
			if !merged && cur.pendingHour >= since {
				rows = append(rows, memoryHourRow{
					Hour:                cur.pendingHour,
					Tier:                cur.tier,
					LimitMiB:            cur.pendingLimitMiB,
					PeakMiB:             cur.pendingPeakMiB,
					SumCurrentMiB:       cur.pendingSumCurrent,
					SampleCount:         cur.pendingSampleCount,
					ActiveSampleSeconds: cur.pendingActiveSec,
					OOMKills:            cur.pendingOOM,
					ThrashKills:         cur.pendingThrash,
					MajorFaults:         cur.pendingFaults,
					Updated:             now.UTC().Unix(),
				})
			}
		}
	}
	st.mu.Unlock()

	if latestMeasured == 0 {
		var curRow struct {
			Tier       int   `db:"tier_multiplier"`
			CurrentMiB int   `db:"last_current_mib"`
			LimitMiB   int   `db:"last_limit_mib"`
			MeasuredAt int64 `db:"last_measured_at"`
		}
		err := app.DB().NewQuery(`SELECT tier_multiplier, last_current_mib, last_limit_mib, last_measured_at
			FROM drop_app_memory_cursors WHERE app={:app}`).Bind(dbx.Params{"app": appRec.Id}).One(&curRow)
		if err == nil && curRow.Tier == tier {
			latestCurrentMiB = curRow.CurrentMiB
			latestLimitMiB = curRow.LimitMiB
			latestMeasured = curRow.MeasuredAt
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			app.Logger().Warn("Failed to read memory cursor", "app", appRec.Id, "error", err.Error())
		}
	}

	var diskUsed int64
	var hasDiskUsed bool
	if reports, err := app.FindRecordsByFilter("node_reports", "app = {:app}", "", 1, 0, dbx.Params{"app": appRec.Id}); err == nil && len(reports) > 0 {
		if reports[0].GetString("deployment_id") == deploymentID(appRec) {
			if vu := storedVolumeUsage(reports[0]); vu != nil && vu.Valid() && vu.UsedBytes != nil {
				diskUsed = *vu.UsedBytes
				hasDiskUsed = true
			}
		}
	}

	summary := evaluateMemoryRightsizing(memoryRightsizingInput{
		CurrentTier:        tier,
		MinTier:            minTier,
		DeveloperPrivate:   appRec.GetBool("developer_private"),
		DiskUsedBytes:      diskUsed,
		HasDiskUsed:        hasDiskUsed,
		LatestCurrentMiB:   latestCurrentMiB,
		LatestLimitMiB:     latestLimitMiB,
		LatestMeasuredUnix: latestMeasured,
		NowUnix:            now.UTC().Unix(),
		Hours:              rows,
		IncludeHourly:      includeHourly,
	})
	return &summary
}

func canViewMemoryTelemetry(c *Ctx) bool {
	if c == nil || c.Auth == nil {
		return false
	}
	role := c.Auth.GetString("role")
	return role == string(dropapi.RoleAdmin) || role == string(dropapi.RoleBuilder)
}
