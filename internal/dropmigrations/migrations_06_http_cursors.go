package dropmigrations

import "ganigeorgiev.com/pocketbase/pocketbase/core"

func init() {
	// 1820003180_http_metrics_cursors.js
	// Persists per-app HTTP metrics cursors across control-plane restarts so
	// cumulative node counters are never double-counted into drop_app_http_metrics
	// or re-emitted as duplicate app_http_5xx incidents.
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_app_http_cursors (
				app TEXT PRIMARY KEY,
				deployment_id TEXT NOT NULL,
				seq INTEGER NOT NULL DEFAULT 0,
				total INTEGER NOT NULL DEFAULT 0,
				status_4xx INTEGER NOT NULL DEFAULT 0,
				status_5xx INTEGER NOT NULL DEFAULT 0,
				status_502_503_504 INTEGER NOT NULL DEFAULT 0,
				updated INTEGER NOT NULL
			)`,
		)
	}, noRollback("Restore the pre-upgrade backup to roll back drop_app_http_cursors."), "1820003180_http_metrics_cursors.js")
}
