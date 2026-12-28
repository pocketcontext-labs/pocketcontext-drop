package dropmigrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// 1820004100_backup_download_links creates drop_backup_download_links for
// short-lived, token-hashed fallback backup archive downloads when direct
// S3 presigned GET URLs are unavailable (or LocalBackupPresignOnly is set).
func init() {
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_backup_download_links (
				token_hash TEXT PRIMARY KEY,
				backup_id TEXT NOT NULL REFERENCES drop_backups(id) ON DELETE CASCADE,
				owner TEXT NOT NULL,
				account_key TEXT NOT NULL,
				expires_at INTEGER NOT NULL
			)`,
			"CREATE INDEX drop_backup_download_links_expiry ON drop_backup_download_links(expires_at)",
		)
	}, func(app core.App) error {
		return execAll(app, "DROP TABLE IF EXISTS drop_backup_download_links")
	}, "1820004100_backup_download_links.js")
}
