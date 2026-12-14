package dropmigrations

import "ganigeorgiev.com/pocketbase/pocketbase/core"

func init() {
	// 1820003170_user_prefs.js
	// Stores per-user reader preferences (such as "Don't show this again" help IDs)
	// on the server so dismissed onboarding and explainers stay synchronized across devices.
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_user_prefs (
				owner TEXT PRIMARY KEY,
				hidden_help_json TEXT NOT NULL DEFAULT '[]',
				updated INTEGER NOT NULL
			)`,
		)
	}, noRollback("Restore the pre-upgrade backup to roll back drop_user_prefs."), "1820003170_user_prefs.js")
}
