migrate((app) => {
  for (const statement of [
    `ALTER TABLE drop_backup_import_links ADD COLUMN upload_id TEXT NOT NULL DEFAULT ''`,
    `ALTER TABLE drop_backup_import_links ADD COLUMN received_bytes INTEGER NOT NULL DEFAULT 0`,
    `ALTER TABLE drop_backup_import_links ADD COLUMN next_part INTEGER NOT NULL DEFAULT 1`,
    `ALTER TABLE drop_backup_import_links ADD COLUMN parts_json TEXT NOT NULL DEFAULT '[]'`,
    `ALTER TABLE drop_backup_import_links ADD COLUMN sha256_state TEXT NOT NULL DEFAULT ''`,
  ]) app.db().newQuery(statement).execute();
}, () => { throw new Error("Restore the control-plane database backup to roll back."); });
