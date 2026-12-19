package dropmigrations

import "ganigeorgiev.com/pocketbase/pocketbase/core"

func init() {
	// 1820003190_app_memory.js
	// Stores bounded per-app hourly memory telemetry and restart-safe cursors
	// for developer rightsizing and admin OOM/pressure incident detection.
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_app_memory_cursors (
				app TEXT PRIMARY KEY,
				deployment_id TEXT NOT NULL,
				tier_multiplier INTEGER NOT NULL DEFAULT 1,
				oom_kills INTEGER NOT NULL DEFAULT 0,
				thrash_kills INTEGER NOT NULL DEFAULT 0,
				major_faults INTEGER NOT NULL DEFAULT 0,
				active_sample_seconds INTEGER NOT NULL DEFAULT 0,
				last_current_mib INTEGER NOT NULL DEFAULT 0,
				last_peak_mib INTEGER NOT NULL DEFAULT 0,
				last_limit_mib INTEGER NOT NULL DEFAULT 0,
				last_measured_at INTEGER NOT NULL DEFAULT 0,
				updated INTEGER NOT NULL
			)`,
			`CREATE TABLE drop_app_memory_hourly (
				app TEXT NOT NULL,
				hour INTEGER NOT NULL,
				deployment_id TEXT NOT NULL,
				tier_multiplier INTEGER NOT NULL DEFAULT 1,
				product TEXT NOT NULL DEFAULT '',
				product_version TEXT NOT NULL DEFAULT '',
				limit_mib INTEGER NOT NULL DEFAULT 0,
				peak_mib INTEGER NOT NULL DEFAULT 0,
				sum_current_mib INTEGER NOT NULL DEFAULT 0,
				sample_count INTEGER NOT NULL DEFAULT 0,
				active_sample_seconds INTEGER NOT NULL DEFAULT 0,
				oom_kills INTEGER NOT NULL DEFAULT 0,
				thrash_kills INTEGER NOT NULL DEFAULT 0,
				major_faults INTEGER NOT NULL DEFAULT 0,
				updated INTEGER NOT NULL,
				PRIMARY KEY (app, hour)
			)`,
			"CREATE INDEX drop_app_memory_hourly_hour_idx ON drop_app_memory_hourly(hour)",
			"CREATE INDEX drop_app_memory_hourly_product_idx ON drop_app_memory_hourly(product, product_version, hour DESC)",
		)
	}, noRollback("Restore the pre-upgrade backup to roll back drop_app_memory tables."), "1820003190_app_memory.js")
}
