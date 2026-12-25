package dropserver

import (
	"context"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/usage"
)

func ExportObserveAccessLogBatch(app core.App, appsByNib map[string]string, errs map[usage.ErrorKey]int64, lines, unexpectedUnattributed, totalUnattributed, malformed int) {
	observeAccessLogBatch(app, appsByNib, errs, lines, unexpectedUnattributed, totalUnattributed, malformed)
}

func ExportCheckStorageAnomalies(app core.App, latestDay string, now time.Time) {
	checkStorageAnomalies(app, latestDay, now)
}

func ExportCheckInventoryFreshness(app core.App, now time.Time) {
	checkInventoryFreshness(app, now)
}

func ExportReportWorkerOutcome(app core.App, dedupKey, kind, summary string, warnAt, critAt int, err error, detail map[string]any) {
	reportWorkerOutcome(app, dedupKey, kind, summary, warnAt, critAt, err, detail)
}

func ExportSetDaily(app core.App, appID, day string, s usage.Stored) error {
	return setDaily(app, appID, day, s)
}

func ExportAddHourly(app core.App, appID, hour string, c usage.Counts) error {
	return addHourly(app, appID, hour, c)
}

func ExportScanPlatformIncidents(app core.App) {
	scanPlatformIncidents(app)
}

func ExportInternalErrorKind(err error) string {
	return internalErrorKind(err)
}

func ExportRetryBusyTransaction(ctx context.Context, backoffs []time.Duration, run func() error) error {
	return retryBusyTransaction(ctx, backoffs, run)
}

func ExportCheckUsageReconcileDrift(app core.App, now time.Time) {
	checkUsageReconcileDrift(app, now)
}

func ExportObserveLiveS3(app core.App, appID string, u *dropapi.HostUsage, baselineDep string, baselineSeq int64, baseline dropapi.UsageCounters, now time.Time) {
	liveS3Of(app).Observe(appID, u, baselineDep, baselineSeq, baseline, now)
}

func ExportLiveS3CoversFullDay(app core.App, dayStart time.Time) bool {
	return liveS3Of(app).CoversFullDay(dayStart)
}
