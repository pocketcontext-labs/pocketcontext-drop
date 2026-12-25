package dropserver

import (
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/usage"
)

const (
	// liveS3RefreshInterval caps how frequently the published in-RAM live S3
	// estimate for an app updates, keeping UI numbers calm and CPU tiny.
	liveS3RefreshInterval = 15 * time.Minute
	liveS3StoreKey        = "dropLiveS3"
	liveS3MaxIdleAge      = 48 * time.Hour
)

type liveS3Entry struct {
	day        string
	deployment string
	seq        int64
	last       dropapi.UsageCounters

	// Today's accumulated proxy deltas.
	classA   int64
	classB   int64
	bytesIn  int64
	bytesOut int64

	// Yesterday's completed proxy snapshot for reconciliation drift checks.
	prevDay      string
	prevClassA   int64
	prevClassB   int64
	prevBytesIn  int64
	prevBytesOut int64

	// Throttled published snapshot shown to UI/API readers.
	pubClassA   int64
	pubClassB   int64
	pubBytesIn  int64
	pubBytesOut int64
	publishedAt time.Time
	lastSeenAt  time.Time
}

// liveS3Tracker keeps a small fixed-size in-RAM estimate per active app
// (~120 bytes/app; ~6 MB at 50,000 apps) with zero SQLite writes. Official
// daily charges always come from S3 access logs + S3 Inventory in s3_billing.go.
type liveS3Tracker struct {
	mu        sync.RWMutex
	startedAt time.Time
	entries   map[string]*liveS3Entry
}

type liveS3Snapshot struct {
	Day       string
	Counts    usage.Counts
	UpdatedAt time.Time
}

func liveS3Of(app core.App) *liveS3Tracker {
	if existing, ok := app.Store().Get(liveS3StoreKey).(*liveS3Tracker); ok && existing != nil {
		return existing
	}
	// Resolve the clock before GetOrSet so we never re-enter app.Store()'s
	// mutex via agentStateOf(app).
	startedAt := agentStateOf(app).clock().UTC()
	return app.Store().GetOrSet(liveS3StoreKey, func() any {
		return &liveS3Tracker{
			startedAt: startedAt,
			entries:   make(map[string]*liveS3Entry),
		}
	}).(*liveS3Tracker)
}

// CoversFullDay reports whether this tracker has been active since at or before
// the start of the UTC day beginning at dayStart. When the control plane
// restarts mid-day, in-RAM proxy totals are incomplete for that UTC day.
func (t *liveS3Tracker) CoversFullDay(dayStart time.Time) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.startedAt.IsZero() {
		return false
	}
	return !t.startedAt.After(dayStart.UTC())
}

// Observe ingests a node report's host S3 proxy counters into RAM. baselineDep,
// baselineSeq, and baseline are the last persisted node_reports values (when
// present) so a control-plane restart never attributes historical deployment
// totals to today.
func (t *liveS3Tracker) Observe(appID string, u *dropapi.HostUsage, baselineDep string, baselineSeq int64, baseline dropapi.UsageCounters, now time.Time) {
	if u == nil || appID == "" {
		return
	}
	now = now.UTC()
	today := now.Format(time.DateOnly)

	t.mu.Lock()
	defer t.mu.Unlock()

	e := t.entries[appID]
	if e == nil {
		e = &liveS3Entry{
			day:        today,
			deployment: baselineDep,
			seq:        baselineSeq,
			last:       baseline,
			lastSeenAt: now,
		}
		t.entries[appID] = e
	}
	e.lastSeenAt = now

	if e.day != today {
		e.prevDay = e.day
		e.prevClassA = e.classA
		e.prevClassB = e.classB
		e.prevBytesIn = e.bytesIn
		e.prevBytesOut = e.bytesOut
		e.day = today
		e.classA = 0
		e.classB = 0
		e.bytesIn = 0
		e.bytesOut = 0
		e.pubClassA = 0
		e.pubClassB = 0
		e.pubBytesIn = 0
		e.pubBytesOut = 0
		e.publishedAt = time.Time{}
	}

	var delta dropapi.UsageCounters
	if e.deployment == u.DeploymentID {
		if u.Seq <= e.seq {
			return
		}
		if d, ok := u.Counters.Minus(e.last); ok {
			delta = d
		}
	} else {
		delta = u.Counters
	}
	e.deployment = u.DeploymentID
	e.seq = u.Seq
	e.last = u.Counters

	e.classA += delta.WriteRequests + delta.ListRequests
	e.classB += delta.ReadRequests
	e.bytesIn += delta.BytesIn
	e.bytesOut += delta.BytesOut

	if e.publishedAt.IsZero() || now.Sub(e.publishedAt) >= liveS3RefreshInterval {
		e.pubClassA = e.classA
		e.pubClassB = e.classB
		e.pubBytesIn = e.bytesIn
		e.pubBytesOut = e.bytesOut
		e.publishedAt = now
	}
}

// Snapshot returns the throttled in-RAM proxy estimate for appID on day.
func (t *liveS3Tracker) Snapshot(appID, day string) (liveS3Snapshot, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	e := t.entries[appID]
	if e == nil || e.day != day || e.publishedAt.IsZero() {
		return liveS3Snapshot{}, false
	}
	return liveS3Snapshot{
		Day: day,
		Counts: usage.Counts{
			ClassA:   e.pubClassA,
			ClassB:   e.pubClassB,
			BytesIn:  e.pubBytesIn,
			BytesOut: e.pubBytesOut,
		},
		UpdatedAt: e.publishedAt,
	}, true
}

// CompletedDaySnapshots returns the proxy totals for a recently completed UTC
// day (e.g. yesterday) so the collector can detect metering reconciliation drift.
func (t *liveS3Tracker) CompletedDaySnapshots(day string) map[string]usage.Counts {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := map[string]usage.Counts{}
	for id, e := range t.entries {
		if e.day == day {
			out[id] = usage.Counts{ClassA: e.classA, ClassB: e.classB, BytesIn: e.bytesIn, BytesOut: e.bytesOut}
		} else if e.prevDay == day {
			out[id] = usage.Counts{ClassA: e.prevClassA, ClassB: e.prevClassB, BytesIn: e.prevBytesIn, BytesOut: e.prevBytesOut}
		}
	}
	return out
}

// Prune drops stale entries for apps that have not reported recently.
func (t *liveS3Tracker) Prune(now time.Time) {
	now = now.UTC()
	today := now.Format(time.DateOnly)
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, e := range t.entries {
		if e.day < today && now.Sub(e.lastSeenAt) > liveS3MaxIdleAge {
			delete(t.entries, id)
		}
	}
}

func latestStoredByApps(app core.App, appIDs []string) (map[string]usage.Stored, error) {
	out := make(map[string]usage.Stored, len(appIDs))
	if len(appIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		App             string `db:"app"`
		CurrentBytes    int64  `db:"current_bytes"`
		NoncurrentBytes int64  `db:"noncurrent_bytes"`
	}
	err := app.DB().NewQuery(`SELECT d.app, d.current_bytes, d.noncurrent_bytes
		FROM app_usage_daily d
		JOIN (SELECT app, MAX(day) AS max_day FROM app_usage_daily GROUP BY app) latest
		  ON latest.app = d.app AND latest.max_day = d.day
		WHERE d.app IN (SELECT id FROM apps WHERE id IN (` + placeholders(len(appIDs)) + `))`).
		Bind(idParams(appIDs)).All(&rows)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.App] = usage.Stored{CurrentBytes: r.CurrentBytes, NoncurrentBytes: r.NoncurrentBytes}
	}
	return out, nil
}

func placeholders(n int) string {
	b := make([]byte, 0, n*6)
	for i := range n {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, "{:p"...)
		b = append(b, strconvItoa(i)...)
		b = append(b, '}')
	}
	return string(b)
}

func idParams(ids []string) dbx.Params {
	p := make(dbx.Params, len(ids))
	for i, id := range ids {
		p["p"+strconvItoa(i)] = id
	}
	return p
}

func strconvItoa(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for i > 0 {
		pos--
		buf[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(buf[pos:])
}

func liveS3EstimateForApp(app core.App, appID string, stored usage.Stored, now time.Time, settings dropapi.CreditSettings) *dropapi.UsageLiveEstimate {
	now = now.UTC()
	today := now.Format(time.DateOnly)
	snap, hasSnap := liveS3Of(app).Snapshot(appID, today)
	storedBytes := stored.CurrentBytes + stored.NoncurrentBytes
	if !hasSnap && storedBytes <= 0 {
		return nil
	}
	est := floorMicrocredits(dropapi.StorageCost(snap.Counts, stored, daysInUTCMonth(now), settings))
	var updated int64
	if !snap.UpdatedAt.IsZero() {
		updated = snap.UpdatedAt.Unix()
	}
	return &dropapi.UsageLiveEstimate{
		Day:             today,
		ClassA:          snap.Counts.ClassA,
		ClassB:          snap.Counts.ClassB,
		BytesOut:        snap.Counts.BytesOut,
		StoredBytes:     storedBytes,
		EstimatedMicros: est,
		UpdatedAt:       updated,
	}
}
