// Unified control-plane schedules (cron webhooks and scheduled backups),
// cron job runs, and a per-node job_seq counter for instant SSE job wakeups.
migrate((app) => {
  const nodes = app.findCollectionByNameOrId("nodes");
  nodes.fields.add(new NumberField({ name: "job_seq", min: 0, max: 999999999, onlyInt: true }));
  app.save(nodes);

  for (const statement of [
    `CREATE TABLE drop_schedules (
      id TEXT PRIMARY KEY,
      owner TEXT NOT NULL,
      app TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
      name TEXT NOT NULL,
      kind TEXT NOT NULL,
      cron_expr TEXT NOT NULL,
      timezone TEXT NOT NULL DEFAULT 'UTC',
      job_name TEXT NOT NULL DEFAULT '',
      params_json TEXT NOT NULL DEFAULT '{}',
      timeout_sec INTEGER NOT NULL DEFAULT 60,
      enabled INTEGER NOT NULL DEFAULT 1,
      next_at INTEGER NOT NULL,
      last_run_at INTEGER NOT NULL DEFAULT 0,
      last_status TEXT NOT NULL DEFAULT '',
      last_error TEXT NOT NULL DEFAULT '',
      created INTEGER NOT NULL,
      updated INTEGER NOT NULL
    )`,
    `CREATE UNIQUE INDEX drop_schedules_app_backup ON drop_schedules(app) WHERE kind='backup'`,
    `CREATE UNIQUE INDEX drop_schedules_app_name ON drop_schedules(app, name) WHERE kind='cron'`,
    `CREATE INDEX drop_schedules_due ON drop_schedules(enabled, next_at)`,
    `CREATE INDEX drop_schedules_owner ON drop_schedules(owner, created DESC)`,
    `CREATE TABLE drop_cron_jobs (
      id TEXT PRIMARY KEY,
      schedule_id TEXT NOT NULL REFERENCES drop_schedules(id) ON DELETE CASCADE,
      owner TEXT NOT NULL,
      app TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
      node TEXT NOT NULL,
      instance_id TEXT NOT NULL,
      trigger_kind TEXT NOT NULL,
      job_name TEXT NOT NULL,
      params_json TEXT NOT NULL DEFAULT '{}',
      timeout_sec INTEGER NOT NULL DEFAULT 60,
      scheduled_at INTEGER NOT NULL,
      state TEXT NOT NULL,
      status_code INTEGER NOT NULL DEFAULT 0,
      duration_ms INTEGER NOT NULL DEFAULT 0,
      error TEXT NOT NULL DEFAULT '',
      created INTEGER NOT NULL,
      finished_at INTEGER NOT NULL DEFAULT 0
    )`,
    `CREATE UNIQUE INDEX drop_cron_jobs_active ON drop_cron_jobs(schedule_id) WHERE state='pending'`,
    `CREATE INDEX drop_cron_jobs_node ON drop_cron_jobs(node, state)`,
    `CREATE INDEX drop_cron_jobs_app ON drop_cron_jobs(app, created DESC)`,
    // Backfill existing daily backup policies into drop_schedules.
    `INSERT OR IGNORE INTO drop_schedules(id, owner, app, name, kind, cron_expr, timezone, enabled, next_at, created, updated)
      SELECT p.app, a.owner, p.app, 'backup', 'backup',
        CAST(strftime('%M', p.next_at, 'unixepoch') AS INTEGER) || ' ' || CAST(strftime('%H', p.next_at, 'unixepoch') AS INTEGER) || ' * * *',
        'UTC', 1, p.next_at, unixepoch(), unixepoch()
      FROM drop_backup_policies p JOIN apps a ON a.id = p.app`,
  ]) {
    app.db().newQuery(statement).execute();
  }
}, () => { throw new Error("Restore the control-plane database backup to roll back."); });
