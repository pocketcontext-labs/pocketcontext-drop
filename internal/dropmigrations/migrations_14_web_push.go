package dropmigrations

import "ganigeorgiev.com/pocketbase/pocketbase/core"

func init() {
	// 1820003700_web_push.js
	// Adds the private drop_push_subscriptions SQLite table for first-party
	// VAPID Web Push subscriptions (never exposed via PocketBase record API,
	// SQL reader, or realtime).
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_push_subscriptions (
				id TEXT PRIMARY KEY,
				user TEXT NOT NULL,
				endpoint TEXT NOT NULL,
				endpoint_host TEXT NOT NULL DEFAULT '',
				p256dh TEXT NOT NULL,
				auth TEXT NOT NULL,
				label TEXT NOT NULL DEFAULT '',
				topics_json TEXT NOT NULL DEFAULT '[]',
				created INTEGER NOT NULL,
				updated INTEGER NOT NULL,
				last_ok_at INTEGER NOT NULL DEFAULT 0,
				last_error TEXT NOT NULL DEFAULT '',
				fail_count INTEGER NOT NULL DEFAULT 0
			)`,
			"CREATE UNIQUE INDEX drop_push_subscriptions_user_endpoint ON drop_push_subscriptions(user, endpoint)",
			"CREATE INDEX drop_push_subscriptions_user_idx ON drop_push_subscriptions(user, updated DESC, id DESC)",
		)
	}, noRollback("Restore the pre-upgrade backup to roll back Web Push subscriptions."), "1820003700_web_push.js")
}
