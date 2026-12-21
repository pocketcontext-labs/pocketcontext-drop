package dropmigrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// 1820003300_app_directory_indexes adds covering indexes on apps so the
// high-cardinality admin app.directory query scales cleanly to thousands of
// users and apps.
func init() {
	core.AppMigrations.Register(func(app core.App) error {
		stmts := []string{
			`CREATE INDEX IF NOT EXISTS idx_apps_directory_active
				ON apps(deleting, archived, developer_private, admin_suspended, created DESC, id DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_apps_directory_owner
				ON apps(deleting, owner, archived, created DESC)`,
		}
		for _, stmt := range stmts {
			if _, err := app.DB().NewQuery(stmt).Execute(); err != nil {
				return err
			}
		}
		return nil
	}, func(app core.App) error {
		for _, idx := range []string{"idx_apps_directory_active", "idx_apps_directory_owner"} {
			if _, err := app.DB().NewQuery("DROP INDEX IF EXISTS " + idx).Execute(); err != nil {
				return err
			}
		}
		return nil
	}, "1820003300_app_directory_indexes.js")
}
