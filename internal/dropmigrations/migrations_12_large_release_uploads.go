package dropmigrations

import "ganigeorgiev.com/pocketbase/pocketbase/core"

func init() {
	// 1820003510_large_release_uploads.js
	// Adds server-private staging metadata for direct S3 presigned release/build
	// uploads and 16 MiB Content-Range chunked uploads (> 90 MiB, up to 512 MiB).
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_release_upload_staging (
				token_hash TEXT PRIMARY KEY,
				kind TEXT NOT NULL CHECK(kind IN ('release','private_build')),
				upload_id TEXT NOT NULL UNIQUE,
				owner TEXT NOT NULL,
				account_key TEXT NOT NULL,
				app TEXT NOT NULL DEFAULT '',
				staging_key TEXT NOT NULL,
				expected_bytes INTEGER NOT NULL DEFAULT 0,
				expected_sha256 TEXT NOT NULL DEFAULT '',
				max_bytes INTEGER NOT NULL,
				expires_at INTEGER NOT NULL,
				multipart_id TEXT NOT NULL DEFAULT '',
				received_bytes INTEGER NOT NULL DEFAULT 0,
				next_part INTEGER NOT NULL DEFAULT 1,
				parts_json TEXT NOT NULL DEFAULT '[]',
				used_at INTEGER NOT NULL DEFAULT 0
			)`,
			"CREATE INDEX drop_release_upload_staging_owner ON drop_release_upload_staging(owner, used_at, expires_at)",
			"CREATE INDEX drop_release_upload_staging_expiry ON drop_release_upload_staging(used_at, expires_at)",
		)
	}, noRollback("Restore the pre-upgrade backup to roll back release upload staging table."), "1820003510_large_release_uploads.js")
}
