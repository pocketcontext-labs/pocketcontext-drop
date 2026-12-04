migrate((app) => {
  for (const statement of [
    `ALTER TABLE drop_backups ADD COLUMN product TEXT NOT NULL DEFAULT ''`,
    `ALTER TABLE drop_backups ADD COLUMN origin TEXT NOT NULL DEFAULT 'capture'`,
    `UPDATE drop_backups SET product = COALESCE((SELECT official_product FROM apps WHERE apps.id = drop_backups.app), '') WHERE product = ''`,
    `CREATE TABLE drop_backup_import_links (
      token_hash TEXT PRIMARY KEY,
      backup_id TEXT NOT NULL REFERENCES drop_backups(id) ON DELETE CASCADE,
      owner TEXT NOT NULL,
      account_key TEXT NOT NULL,
      max_bytes INTEGER NOT NULL,
      expires_at INTEGER NOT NULL,
      used_at INTEGER NOT NULL DEFAULT 0
    )`,
    `CREATE INDEX drop_backup_import_links_expiry ON drop_backup_import_links(expires_at)`
  ]) app.db().newQuery(statement).execute();
}, () => { throw new Error("Restore the control-plane database backup to roll back."); });
