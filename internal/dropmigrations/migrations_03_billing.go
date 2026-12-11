package dropmigrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

func init() {
	// 51. 1820002850_node_tunnel_pool.js
	core.AppMigrations.Register(func(app core.App) error {
		nodes, err := app.FindCollectionByNameOrId("nodes")
		if err != nil {
			return err
		}
		nodes.Fields.Add(
			&core.TextField{Name: "tunnel_id", Max: 36, Pattern: "^$|^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"},
			&core.SelectField{Name: "pool", Values: []string{"beta", "owner"}, MaxSelect: 1},
		)
		return app.Save(nodes)
	}, noRollback("Restore the pre-upgrade backup."), "1820002850_node_tunnel_pool.js")

	// 52. 1820002860_fenced_moves.js
	core.AppMigrations.Register(func(app core.App) error {
		placements, err := app.FindCollectionByNameOrId("placements")
		if err != nil {
			return err
		}
		nodes, err := app.FindCollectionByNameOrId("nodes")
		if err != nil {
			return err
		}
		placements.Fields.Add(
			&core.RelationField{Name: "moving_to", CollectionId: nodes.Id, MaxSelect: 1, CascadeDelete: false, Hidden: true},
			&core.NumberField{Name: "move_seq", Min: f64(0), OnlyInt: true, Hidden: true},
			&core.DateField{Name: "move_deadline", Hidden: true},
		)
		placements.Indexes = append(placements.Indexes, "CREATE INDEX idx_placements_moving_to ON placements (moving_to)")
		return app.Save(placements)
	}, noRollback("Restore the pre-upgrade backup."), "1820002860_fenced_moves.js")

	// 53. 1820002870_node_probe_jobs.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_probe_jobs (
    id TEXT PRIMARY KEY, node TEXT NOT NULL, digest TEXT NOT NULL,
    size INTEGER NOT NULL, s3_key TEXT NOT NULL, release_key TEXT NOT NULL,
    created_at INTEGER NOT NULL, state TEXT NOT NULL DEFAULT 'pending',
    manifest TEXT NOT NULL DEFAULT '', message TEXT NOT NULL DEFAULT '')`,
			"CREATE INDEX idx_drop_probe_jobs_node ON drop_probe_jobs (node)",
		)
	}, noRollback("Restore a database snapshot to roll back."), "1820002870_node_probe_jobs.js")

	// 54. 1820002880_resume.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"CREATE TABLE drop_node_holdings (node TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, nib TEXT NOT NULL, deployment TEXT NOT NULL DEFAULT '', PRIMARY KEY(node, nib))",
			"CREATE INDEX idx_drop_node_holdings_nib ON drop_node_holdings (nib)",
			"CREATE TABLE drop_deployment_floors (app TEXT PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE, seq INTEGER NOT NULL CHECK (seq > 0))",
		)
	}, noRollback("Restore the pre-upgrade backup."), "1820002880_resume.js")

	// 55. 1820002900_platform_credentials.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app, `CREATE TABLE drop_platform_credentials (
    name TEXT PRIMARY KEY NOT NULL CHECK (name GLOB '[a-z]*' AND length(name) <= 32),
    ciphertext BLOB NOT NULL CHECK (length(ciphertext) BETWEEN 29 AND 40000),
    wrapped_key BLOB NOT NULL CHECK (length(wrapped_key) BETWEEN 1 AND 4096),
    key_arn TEXT NOT NULL CHECK (length(key_arn) BETWEEN 1 AND 2048),
    encryption_context TEXT NOT NULL CHECK (json_valid(encryption_context)),
    version INTEGER NOT NULL CHECK (version >= 1),
    length INTEGER NOT NULL CHECK (length >= 1),
    set_by TEXT NOT NULL DEFAULT '',
    updated TEXT NOT NULL
  )`)
	}, noRollback("Rollback requires restoring the database backup."), "1820002900_platform_credentials.js")

	// 56. 1820002910_offline_grants.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_offline_grants (
    id TEXT PRIMARY KEY NOT NULL, owner TEXT NOT NULL, app TEXT NOT NULL,
    node TEXT NOT NULL, deployment TEXT NOT NULL, epoch TEXT NOT NULL,
    starts INTEGER NOT NULL, ends INTEGER NOT NULL CHECK(ends=starts+86400),
    compute_cap INTEGER NOT NULL CHECK(compute_cap>=0), s3_cap INTEGER NOT NULL CHECK(s3_cap>=0),
    compute_spent INTEGER NOT NULL DEFAULT 0 CHECK(compute_spent BETWEEN 0 AND compute_cap),
    s3_spent INTEGER NOT NULL DEFAULT 0 CHECK(s3_spent BETWEEN 0 AND s3_cap),
    closed INTEGER NOT NULL DEFAULT 0 CHECK(closed IN (0,1)),
    settled INTEGER NOT NULL DEFAULT 0 CHECK(settled IN (0,1) AND settled<=closed),
    body TEXT NOT NULL CHECK(json_valid(body)),
    UNIQUE(app,node,deployment,epoch,starts)
  )`,
			"CREATE INDEX drop_grants_owner ON drop_offline_grants(owner,settled)",
			"CREATE UNIQUE INDEX drop_grants_app_open ON drop_offline_grants(app) WHERE closed=0",
		)
	}, noRollback("Rollback requires restoring the database backup."), "1820002910_offline_grants.js")

	// 57. 1820002911_grant_generations.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"ALTER TABLE drop_credit_executions ADD COLUMN offline_mode INTEGER NOT NULL DEFAULT -1 CHECK(offline_mode IN (-1,0,1))",
			"UPDATE drop_credit_executions SET offline_mode=0",
		)
	}, noRollback("Restore the database backup."), "1820002911_grant_generations.js")

	// 58. 1820002920_daily_exports.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_daily_exports (
    bucket TEXT NOT NULL, day TEXT NOT NULL, lens_revision INTEGER NOT NULL,
    cur_revision INTEGER NOT NULL, lens_digest TEXT NOT NULL, cur_digest TEXT NOT NULL,
    unattributed_egress_nanousd INTEGER NOT NULL,
    PRIMARY KEY(bucket, day)
  )`,
			`CREATE TABLE drop_daily_prefix_costs (
    bucket TEXT NOT NULL, day TEXT NOT NULL, prefix TEXT NOT NULL,
    uploaded INTEGER NOT NULL, downloaded INTEGER NOT NULL, storage_nanousd INTEGER NOT NULL,
    tier1_nanousd INTEGER NOT NULL, tier2_nanousd INTEGER NOT NULL, egress_nanousd INTEGER NOT NULL,
    has_lens INTEGER NOT NULL, has_cur INTEGER NOT NULL, PRIMARY KEY(bucket,day,prefix)
  )`,
		)
	}, noRollback("Restore a backup to roll back daily export accounting."), "1820002920_daily_exports.js")

	// 59. 1820002930_daily_settlements.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`ALTER TABLE drop_offline_grants ADD COLUMN s3_charged INTEGER NOT NULL DEFAULT 0 CHECK(s3_charged BETWEEN 0 AND s3_cap)`,
			`CREATE TABLE drop_daily_grant_charges (
    grant_id TEXT NOT NULL, day TEXT NOT NULL, amount INTEGER NOT NULL CHECK(amount>=0), PRIMARY KEY(grant_id,day)
  )`,
			`CREATE TABLE drop_export_enrollment (
    app TEXT PRIMARY KEY, owner TEXT NOT NULL, first_day TEXT NOT NULL
  )`,
			`CREATE TABLE drop_export_legacy_days (
    app TEXT NOT NULL, day TEXT NOT NULL, PRIMARY KEY(app,day)
  )`,
			`CREATE TRIGGER drop_mark_legacy_reserve AFTER INSERT ON drop_storage_reservations BEGIN
    INSERT OR IGNORE INTO drop_export_legacy_days VALUES(NEW.app,date(NEW.created,'unixepoch'));
  END`,
			`CREATE TABLE drop_legacy_reservation_intervals (
    token TEXT PRIMARY KEY, app TEXT NOT NULL, first_day TEXT NOT NULL, last_day TEXT NOT NULL
  )`,
			"CREATE INDEX drop_legacy_reservation_days ON drop_legacy_reservation_intervals(app,first_day,last_day)",
			`CREATE TRIGGER drop_mark_legacy_finish AFTER UPDATE OF state ON drop_storage_reservations BEGIN
    INSERT INTO drop_legacy_reservation_intervals VALUES(NEW.token,NEW.app,date(NEW.created,'unixepoch'),date('now'))
      ON CONFLICT(token) DO UPDATE SET last_day=excluded.last_day;
  END`,
			`CREATE TABLE drop_daily_settlements (
    bucket TEXT NOT NULL, day TEXT NOT NULL, app TEXT NOT NULL, owner TEXT NOT NULL,
    lens_revision INTEGER NOT NULL, cur_revision INTEGER NOT NULL,charged INTEGER NOT NULL,
    euro_micros_per_credit INTEGER NOT NULL,markup_ppm INTEGER NOT NULL,eur_per_usd_ppm INTEGER NOT NULL,
    PRIMARY KEY(bucket,day,app)
  )`,
		)
	}, noRollback("Restore a backup to roll back daily settlements."), "1820002930_daily_settlements.js")

	// 60. 1820002931_export_exceptions.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app, `CREATE TABLE drop_export_exceptions (
    bucket TEXT NOT NULL,day TEXT NOT NULL,app TEXT NOT NULL,reason TEXT NOT NULL,
    lens_revision INTEGER NOT NULL,cur_revision INTEGER NOT NULL,shortfall_microcredits INTEGER,
    PRIMARY KEY(bucket,day,app,reason)
  )`)
	}, noRollback("Restore a backup to roll back export review state."), "1820002931_export_exceptions.js")

	// 61. 1820002940_retention_policy.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_retention (
    app TEXT PRIMARY KEY, owner TEXT NOT NULL, bucket TEXT NOT NULL, due INTEGER NOT NULL,
    state TEXT NOT NULL DEFAULT 'funded' CHECK(state IN ('funded','notice','grace','deleting','deleted')),
    deadline INTEGER NOT NULL DEFAULT 0, completed INTEGER NOT NULL DEFAULT 0
  )`,
			"CREATE TABLE drop_retention_fences(app TEXT NOT NULL,grant_id TEXT NOT NULL,PRIMARY KEY(app,grant_id))",
			"CREATE TABLE drop_retention_inventory(bucket TEXT NOT NULL,app TEXT NOT NULL,day TEXT NOT NULL,current_bytes INTEGER NOT NULL,noncurrent_bytes INTEGER NOT NULL,PRIMARY KEY(bucket,app))",
		)
	}, noRollback("Restore a backup to roll back retention decisions."), "1820002940_retention_policy.js")

	// 62. 1820002950_retire_request_accounting.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`INSERT INTO drop_usage_state(name,value)
       SELECT 'retired-s3-hold:' || owner, CAST(sum(held) AS TEXT)
       FROM drop_storage_reservations WHERE held>0 GROUP BY owner`,
			`WITH RECURSIVE spans(app,first_day,last_day) AS (
         SELECT app,first_day,last_day FROM drop_legacy_reservation_intervals
         UNION
         SELECT app,date(created,'unixepoch'),CASE WHEN state IN ('pending','observed')
           THEN date('now') ELSE date(created,'unixepoch') END FROM drop_storage_reservations
       ), days(app,day,last_day) AS (
         SELECT app,first_day,max(last_day) FROM spans GROUP BY app,first_day
         UNION SELECT app,date(day,'+1 day'),last_day FROM days WHERE day<last_day
       )
       INSERT OR IGNORE INTO drop_export_legacy_days(app,day) SELECT app,day FROM days`,
			"DROP TABLE drop_storage_reservations",
			"DROP TABLE drop_legacy_reservation_intervals",
			"DROP TABLE drop_credit_s3_receipts",
			"DROP TABLE drop_credit_s3_carry",
		)
	}, noRollback("Restore the pre-upgrade backup to roll back grant-only storage."), "1820002950_retire_request_accounting.js")

	// 63. 1820002960_platform_funding.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"ALTER TABLE drop_offline_grants ADD COLUMN platform_funded INTEGER NOT NULL DEFAULT 0 CHECK(platform_funded IN (0,1))",
			"CREATE INDEX drop_platform_grants_due ON drop_offline_grants(ends,owner) WHERE platform_funded=1 AND closed=1 AND settled=0",
		)
	}, noRollback("Restore the pre-upgrade database backup."), "1820002960_platform_funding.js")

	// 64. 1820002970_catalog_cleanup.js
	core.AppMigrations.Register(func(app core.App) error {
		nodes, err := app.FindCollectionByNameOrId("nodes")
		if err != nil {
			return err
		}
		nodes.Fields.GetByName("pool").(*core.SelectField).Values = []string{"shared", "owner"}
		if err := app.Save(nodes); err != nil {
			return err
		}
		return execAll(app,
			"UPDATE nodes SET pool='shared' WHERE pool='beta'",
			"DROP TABLE IF EXISTS drop_official_config",
			"DROP TABLE IF EXISTS drop_manifest_uploads",
			"DROP TABLE IF EXISTS drop_official_rehearsals",
			"DROP TABLE IF EXISTS drop_legacy_catalog_releases",
		)
	}, noRollback("Restore the database backup to roll back."), "1820002970_catalog_cleanup.js")

	// 65. 1820002980_catalog_forward_only.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`UPDATE drop_official_releases
    SET archived = 1
    WHERE published > 0 AND archived = 0
      AND EXISTS (
        SELECT 1 FROM drop_official_releases n
        WHERE n.product = drop_official_releases.product
          AND n.archived = 0
          AND n.published > drop_official_releases.published
      )`,
			"DROP TABLE IF EXISTS drop_upgrade_sources",
			"CREATE UNIQUE INDEX IF NOT EXISTS idx_drop_official_releases_one_current ON drop_official_releases(product) WHERE published > 0 AND archived = 0",
			"CREATE INDEX IF NOT EXISTS idx_drop_official_releases_product_pub ON drop_official_releases(product, archived, published DESC)",
			"CREATE INDEX IF NOT EXISTS idx_drop_official_releases_published ON drop_official_releases(published DESC)",
			"CREATE INDEX IF NOT EXISTS idx_drop_official_releases_commit ON drop_official_releases(commit_url)",
			"CREATE INDEX IF NOT EXISTS idx_apps_official_product_target ON apps(official_product, official_target) WHERE deleting = 0",
		)
	}, noRollback("Restore the database backup to roll back forward-only catalog migrations."), "1820002980_catalog_forward_only.js")

	// 66. 1820002990_schedules_and_jobs.js
	core.AppMigrations.Register(func(app core.App) error {
		nodes, err := app.FindCollectionByNameOrId("nodes")
		if err != nil {
			return err
		}
		nodes.Fields.Add(&core.NumberField{Name: "job_seq", Min: f64(0), Max: f64(999999999), OnlyInt: true})
		if err := app.Save(nodes); err != nil {
			return err
		}
		return execAll(app,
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
			"CREATE UNIQUE INDEX drop_schedules_app_backup ON drop_schedules(app) WHERE kind='backup'",
			"CREATE UNIQUE INDEX drop_schedules_app_name ON drop_schedules(app, name) WHERE kind='cron'",
			"CREATE INDEX drop_schedules_due ON drop_schedules(enabled, next_at)",
			"CREATE INDEX drop_schedules_owner ON drop_schedules(owner, created DESC)",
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
			"CREATE UNIQUE INDEX drop_cron_jobs_active ON drop_cron_jobs(schedule_id) WHERE state='pending'",
			"CREATE INDEX drop_cron_jobs_node ON drop_cron_jobs(node, state)",
			"CREATE INDEX drop_cron_jobs_app ON drop_cron_jobs(app, created DESC)",
			`INSERT OR IGNORE INTO drop_schedules(id, owner, app, name, kind, cron_expr, timezone, enabled, next_at, created, updated)
      SELECT p.app, a.owner, p.app, 'backup', 'backup',
        CAST(strftime('%M', p.next_at, 'unixepoch') AS INTEGER) || ' ' || CAST(strftime('%H', p.next_at, 'unixepoch') AS INTEGER) || ' * * *',
        'UTC', 1, p.next_at, unixepoch(), unixepoch()
      FROM drop_backup_policies p JOIN apps a ON a.id = p.app`,
		)
	}, noRollback("Restore the control-plane database backup to roll back."), "1820002990_schedules_and_jobs.js")

	// 67. 1820003000_backup_imports.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"ALTER TABLE drop_backups ADD COLUMN product TEXT NOT NULL DEFAULT ''",
			"ALTER TABLE drop_backups ADD COLUMN origin TEXT NOT NULL DEFAULT 'capture'",
			"UPDATE drop_backups SET product = COALESCE((SELECT official_product FROM apps WHERE apps.id = drop_backups.app), '') WHERE product = ''",
			`CREATE TABLE drop_backup_import_links (
      token_hash TEXT PRIMARY KEY,
      backup_id TEXT NOT NULL REFERENCES drop_backups(id) ON DELETE CASCADE,
      owner TEXT NOT NULL,
      account_key TEXT NOT NULL,
      max_bytes INTEGER NOT NULL,
      expires_at INTEGER NOT NULL,
      used_at INTEGER NOT NULL DEFAULT 0
    )`,
			"CREATE INDEX drop_backup_import_links_expiry ON drop_backup_import_links(expires_at)",
		)
	}, noRollback("Restore the control-plane database backup to roll back."), "1820003000_backup_imports.js")

	// 68. 1820003010_backup_import_multipart.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"ALTER TABLE drop_backup_import_links ADD COLUMN upload_id TEXT NOT NULL DEFAULT ''",
			"ALTER TABLE drop_backup_import_links ADD COLUMN received_bytes INTEGER NOT NULL DEFAULT 0",
			"ALTER TABLE drop_backup_import_links ADD COLUMN next_part INTEGER NOT NULL DEFAULT 1",
			"ALTER TABLE drop_backup_import_links ADD COLUMN parts_json TEXT NOT NULL DEFAULT '[]'",
			"ALTER TABLE drop_backup_import_links ADD COLUMN sha256_state TEXT NOT NULL DEFAULT ''",
		)
	}, noRollback("Restore the control-plane database backup to roll back."), "1820003010_backup_import_multipart.js")

	// 69. 1820003020_simple_credits.js
	core.AppMigrations.Register(func(app core.App) error {
		stmts := []string{
			`ALTER TABLE drop_credit_settings
    ADD COLUMN overdraft_limit INTEGER NOT NULL DEFAULT 500 CHECK(overdraft_limit BETWEEN 0 AND 1000000)`,
			"DROP TRIGGER IF EXISTS drop_credit_apply",
			"DROP TRIGGER IF EXISTS drop_credit_create",
			`CREATE TABLE drop_credit_accounts_new (
    owner TEXT PRIMARY KEY,
    balance INTEGER NOT NULL DEFAULT 0,
    paid INTEGER NOT NULL DEFAULT 0
  )`,
			`INSERT INTO drop_credit_accounts_new(owner, balance, paid)
    SELECT owner, balance, paid FROM drop_credit_accounts`,
			"DROP TABLE drop_credit_accounts",
			"ALTER TABLE drop_credit_accounts_new RENAME TO drop_credit_accounts",
			`CREATE TRIGGER drop_credit_apply AFTER INSERT ON drop_credit_ledger BEGIN
    UPDATE drop_credit_accounts SET balance=balance+NEW.delta,paid=MAX(paid,NEW.delta>0) WHERE owner=NEW.owner;
    SELECT CASE WHEN changes()<>1 THEN RAISE(ABORT,'missing credit account') END;
  END`,
			`CREATE TRIGGER drop_credit_create AFTER INSERT ON users
    WHEN NEW.role IN ('user','developer') OR NEW.email='account@drop.invalid' BEGIN
      INSERT INTO drop_credit_accounts(owner) VALUES(NEW.id);
      INSERT INTO drop_credit_ledger(owner,kind,delta,source)
        SELECT NEW.id,'adjustment',starting*1000000,'initial:'||NEW.id FROM drop_credit_settings WHERE starting>0;
    END`,
			`UPDATE drop_credit_executions
    SET legacy = CASE WHEN offline_mode = 1 THEN 1 ELSE legacy END,
        offline_mode = 0
    WHERE offline_mode != 0`,
			`UPDATE apps
    SET archived = CASE WHEN EXISTS(SELECT 1 FROM drop_credit_holds h WHERE h.app = apps.id AND h.reason = 'trial') THEN 0 ELSE archived END,
        archived_at = CASE WHEN EXISTS(SELECT 1 FROM drop_credit_holds h WHERE h.app = apps.id AND h.reason = 'trial') THEN '' ELSE archived_at END,
        desired_state = (SELECT h.previous_state FROM drop_credit_holds h WHERE h.app = apps.id)
    WHERE id IN (
      SELECT h.app FROM drop_credit_holds h
      JOIN apps a ON a.id = h.app
      JOIN drop_credit_accounts c ON c.owner = a.owner
      WHERE c.balance > -(SELECT overdraft_limit * 1000000 FROM drop_credit_settings WHERE id = 1)
    )`,
			`DELETE FROM drop_credit_holds
    WHERE app IN (
      SELECT a.id FROM apps a
      JOIN drop_credit_accounts c ON c.owner = a.owner
      WHERE c.balance > -(SELECT overdraft_limit * 1000000 FROM drop_credit_settings WHERE id = 1)
    )`,
			`UPDATE apps
    SET deployment_seq = deployment_seq + 1, billing_deferred_seq = 0
    WHERE current_release != '' AND crew_enrollment != '' AND archived = 0
      AND (id IN (SELECT app FROM drop_credit_local_deploy)
           OR owner IN (SELECT owner FROM drop_credit_accounts WHERE balance = 0))`,
			"UPDATE apps SET billing_deferred_seq = 0 WHERE billing_deferred_seq != 0",
			"UPDATE nodes SET desired_seq = desired_seq + 1",
		}
		for _, table := range []string{
			"drop_offline_grants",
			"drop_credit_pending_compute",
			"drop_credit_resets",
			"drop_credit_local_deploy",
			"drop_credit_comparison",
			"drop_daily_exports",
			"drop_daily_prefix_costs",
			"drop_daily_settlements",
			"drop_daily_grant_charges",
			"drop_export_enrollment",
			"drop_export_legacy_days",
			"drop_export_exceptions",
			"drop_retention",
			"drop_retention_fences",
			"drop_retention_inventory",
		} {
			stmts = append(stmts, "DROP TABLE IF EXISTS "+table)
		}
		return execAll(app, stmts...)
	}, noRollback("Restore the pre-upgrade backup to roll back simplified credits."), "1820003020_simple_credits.js")

	// 70. 1820003030_s3_billing.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"ALTER TABLE drop_credit_accounts ADD COLUMN blocked INTEGER NOT NULL DEFAULT 0",
			`UPDATE drop_credit_accounts
    SET blocked = 1
    WHERE balance <= -(SELECT overdraft_limit * 1000000 FROM drop_credit_settings WHERE id = 1)`,
			"DROP TRIGGER IF EXISTS drop_credit_apply",
			`CREATE TRIGGER drop_credit_apply AFTER INSERT ON drop_credit_ledger BEGIN
    UPDATE drop_credit_accounts
    SET balance = balance + NEW.delta,
        paid = MAX(paid, NEW.delta > 0),
        blocked = CASE
          WHEN balance + NEW.delta <= -(SELECT overdraft_limit * 1000000 FROM drop_credit_settings WHERE id = 1) THEN 1
          WHEN balance + NEW.delta > 0 THEN 0
          ELSE blocked
        END
    WHERE owner = NEW.owner;
    SELECT CASE WHEN changes()<>1 THEN RAISE(ABORT,'missing credit account') END;
  END`,
			`CREATE TABLE drop_s3_billing (
    app TEXT NOT NULL,
    day TEXT NOT NULL,
    billed_microcredits INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (app, day)
  )`,
			`INSERT OR IGNORE INTO drop_usage_state (name, value)
    VALUES ('s3_billing_start_day', date('now'))`,
		)
	}, noRollback("Restore the pre-upgrade backup to roll back S3 billing."), "1820003030_s3_billing.js")

	// 71. 1820003040_polar_billing.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE credit_transactions (
    id INTEGER PRIMARY KEY,
    external_event_id TEXT NOT NULL UNIQUE,
    webhook_id TEXT NOT NULL DEFAULT '',
    provider TEXT NOT NULL DEFAULT 'polar',
    environment TEXT NOT NULL,
    event_type TEXT NOT NULL,
    order_id TEXT NOT NULL,
    checkout_id TEXT NOT NULL DEFAULT '',
    product_id TEXT NOT NULL DEFAULT '',
    owner TEXT NOT NULL,
    currency TEXT NOT NULL DEFAULT 'eur',
    amount_cents INTEGER NOT NULL,
    net_amount_cents INTEGER NOT NULL DEFAULT 0,
    tax_amount_cents INTEGER NOT NULL DEFAULT 0,
    total_amount_cents INTEGER NOT NULL DEFAULT 0,
    microcredits_delta INTEGER NOT NULL,
    ledger_source TEXT NOT NULL UNIQUE,
    disputed INTEGER NOT NULL DEFAULT 0,
    expires_at INTEGER NOT NULL DEFAULT 0,
    created INTEGER NOT NULL DEFAULT(unixepoch())
  )`,
			"CREATE TRIGGER credit_transactions_no_update BEFORE UPDATE ON credit_transactions BEGIN SELECT RAISE(ABORT,'append-only ledger'); END",
			"CREATE TRIGGER credit_transactions_no_delete BEFORE DELETE ON credit_transactions BEGIN SELECT RAISE(ABORT,'append-only ledger'); END",
			"CREATE INDEX credit_transactions_owner_idx ON credit_transactions(owner, id)",
			"CREATE INDEX credit_transactions_order_idx ON credit_transactions(order_id, id)",
			`CREATE TABLE drop_polar_checkouts (
    checkout_id TEXT PRIMARY KEY,
    owner TEXT NOT NULL,
    product_id TEXT NOT NULL,
    pack TEXT NOT NULL,
    amount_cents INTEGER NOT NULL,
    environment TEXT NOT NULL,
    created INTEGER NOT NULL DEFAULT(unixepoch())
  )`,
			"CREATE INDEX drop_polar_checkouts_owner_idx ON drop_polar_checkouts(owner, created)",
			`CREATE TABLE drop_credit_lots (
    id INTEGER PRIMARY KEY,
    owner TEXT NOT NULL,
    ledger_id INTEGER NOT NULL DEFAULT 0,
    source TEXT NOT NULL UNIQUE,
    order_id TEXT NOT NULL DEFAULT '',
    original_microcredits INTEGER NOT NULL CHECK(original_microcredits > 0),
    remaining_microcredits INTEGER NOT NULL CHECK(remaining_microcredits >= 0),
    expires_at INTEGER NOT NULL,
    expired_at INTEGER NOT NULL DEFAULT 0,
    created INTEGER NOT NULL
  )`,
			"CREATE INDEX drop_credit_lots_expiry_idx ON drop_credit_lots(expires_at, owner) WHERE remaining_microcredits > 0 AND expired_at = 0",
			"CREATE INDEX drop_credit_lots_owner_idx ON drop_credit_lots(owner, expires_at, id)",
			`CREATE TABLE drop_credit_lot_cursor (
    owner TEXT PRIMARY KEY,
    last_ledger_id INTEGER NOT NULL DEFAULT 0,
    non_expiring INTEGER NOT NULL DEFAULT 0
  )`,
		)
	}, noRollback("Restore the pre-upgrade backup to roll back Polar billing tables."), "1820003040_polar_billing.js")

	// 72. 1820003050_german_b2c_billing.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_billing_withdrawals (
    id INTEGER PRIMARY KEY,
    order_id TEXT NOT NULL UNIQUE,
    owner TEXT NOT NULL,
    refund_id TEXT NOT NULL DEFAULT '',
    refunded_cents INTEGER NOT NULL,
    polar_net_cents INTEGER NOT NULL,
    status TEXT NOT NULL DEFAULT 'requested',
    confirmation_sent_at INTEGER NOT NULL DEFAULT 0,
    created INTEGER NOT NULL DEFAULT(unixepoch())
  )`,
			"CREATE INDEX drop_billing_withdrawals_owner_idx ON drop_billing_withdrawals(owner, created)",
			"DROP TRIGGER IF EXISTS credit_transactions_no_update",
			`UPDATE credit_transactions
    SET expires_at = CAST(strftime('%s', printf('%04d-01-01 00:00:00', CAST(strftime('%Y', created, 'unixepoch') AS INTEGER) + 4)) AS INTEGER)
    WHERE event_type = 'order.paid' AND expires_at > 0`,
			"CREATE TRIGGER credit_transactions_no_update BEFORE UPDATE ON credit_transactions BEGIN SELECT RAISE(ABORT,'append-only ledger'); END",
			`UPDATE drop_credit_lots
    SET expires_at = CAST(strftime('%s', printf('%04d-01-01 00:00:00', CAST(strftime('%Y', created, 'unixepoch') AS INTEGER) + 4)) AS INTEGER)
    WHERE expired_at = 0`,
		)
	}, noRollback("Restore the pre-upgrade backup to roll back German B2C billing tables."), "1820003050_german_b2c_billing.js")

	// 73. 1820003060_credits_scale_indexes.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"CREATE INDEX IF NOT EXISTS drop_credit_accounts_blocked_balance_idx ON drop_credit_accounts(blocked, balance)",
			"CREATE INDEX IF NOT EXISTS drop_credit_ledger_owner_kind_created_idx ON drop_credit_ledger(owner, kind, created)",
			"CREATE INDEX IF NOT EXISTS credit_transactions_owner_disputed_idx ON credit_transactions(owner, disputed)",
			"CREATE INDEX IF NOT EXISTS credit_transactions_owner_event_created_idx ON credit_transactions(owner, event_type, created DESC, id DESC)",
		)
	}, noRollback("Restore the pre-upgrade backup to roll back credit scale indexes."), "1820003060_credits_scale_indexes.js")

	// 74. 1820003070_cpu_weight_and_billing.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"ALTER TABLE drop_node_memory ADD COLUMN committed_mib INTEGER NOT NULL DEFAULT 0",
			"DROP TRIGGER IF EXISTS drop_credit_execution_create",
			"DROP TRIGGER IF EXISTS drop_credit_execution_update",
			`CREATE TRIGGER drop_credit_execution_create AFTER INSERT ON apps WHEN NEW.current_release<>'' BEGIN
      INSERT OR IGNORE INTO drop_credit_executions(app,deployment,units)
      VALUES(NEW.id,NEW.nib_app_id||'-dep-'||CAST(NEW.deployment_seq AS INTEGER),
        CASE WHEN NEW.beta_digest<>'' OR NEW.private_tiered=1 THEN max(1,CAST(NEW.memory_mib/256 AS INTEGER)) ELSE NEW.vcpu END);
      END`,
			`CREATE TRIGGER drop_credit_execution_update AFTER UPDATE OF deployment_seq,current_release ON apps WHEN NEW.current_release<>'' BEGIN
      INSERT OR IGNORE INTO drop_credit_executions(app,deployment,units)
      VALUES(NEW.id,NEW.nib_app_id||'-dep-'||CAST(NEW.deployment_seq AS INTEGER),
        CASE WHEN NEW.beta_digest<>'' OR NEW.private_tiered=1 THEN max(1,CAST(NEW.memory_mib/256 AS INTEGER)) ELSE NEW.vcpu END);
      END`,
		)
	}, func(app core.App) error {
		return execAll(app,
			"DROP TRIGGER IF EXISTS drop_credit_execution_create",
			"DROP TRIGGER IF EXISTS drop_credit_execution_update",
			`CREATE TRIGGER drop_credit_execution_create AFTER INSERT ON apps WHEN NEW.current_release<>'' BEGIN
      INSERT OR IGNORE INTO drop_credit_executions(app,deployment,units)
      VALUES(NEW.id,NEW.nib_app_id||'-dep-'||CAST(NEW.deployment_seq AS INTEGER),
        CASE WHEN NEW.beta_digest<>'' THEN max(1,CAST(NEW.memory_mib/256 AS INTEGER)) ELSE NEW.vcpu END);
      END`,
			`CREATE TRIGGER drop_credit_execution_update AFTER UPDATE OF deployment_seq,current_release ON apps WHEN NEW.current_release<>'' BEGIN
      INSERT OR IGNORE INTO drop_credit_executions(app,deployment,units)
      VALUES(NEW.id,NEW.nib_app_id||'-dep-'||CAST(NEW.deployment_seq AS INTEGER),
        CASE WHEN NEW.beta_digest<>'' THEN max(1,CAST(NEW.memory_mib/256 AS INTEGER)) ELSE NEW.vcpu END);
      END`,
			"ALTER TABLE drop_node_memory DROP COLUMN committed_mib",
		)
	}, "1820003070_cpu_weight_and_billing.js")

	// 75. 1820003080_hardening_and_indexes.js
	core.AppMigrations.Register(func(app core.App) error {
		if err := execAll(app,
			// Bill externally imported backups ('uploading' -> 'ready') just like captured backups.
			"DROP TRIGGER IF EXISTS drop_backup_begin_billing",
			`CREATE TRIGGER drop_backup_begin_billing AFTER UPDATE OF state ON drop_backups
    WHEN NEW.state='ready' AND OLD.state IN ('pending','uploading') BEGIN
    INSERT OR IGNORE INTO drop_backup_meter SELECT NEW.id,unixepoch(),unixepoch(),markup_ppm,eur_per_usd_ppm,euro_micros_per_credit FROM drop_credit_settings WHERE id=1;
    END`,
			`INSERT OR IGNORE INTO drop_backup_meter SELECT b.id,unixepoch(),unixepoch(),s.markup_ppm,s.eur_per_usd_ppm,s.euro_micros_per_credit
    FROM drop_backups b CROSS JOIN drop_credit_settings s WHERE b.state='ready' AND s.id=1`,
			// Scale indexes for frequently filtered/joined control-plane queries.
			"CREATE INDEX IF NOT EXISTS drop_credit_ledger_owner_app_idx ON drop_credit_ledger(owner, app)",
			"CREATE INDEX IF NOT EXISTS drop_backup_jobs_backup_state_idx ON drop_backup_jobs(backup_id, state)",
			"CREATE INDEX IF NOT EXISTS app_usage_daily_day_idx ON app_usage_daily(day)",
			"CREATE INDEX IF NOT EXISTS drop_s3_billing_day_idx ON drop_s3_billing(day)",
			"CREATE INDEX IF NOT EXISTS drop_waitlist_mail_entry_kind_gen_idx ON drop_waitlist_mail(entry, kind, generation DESC)",
			"CREATE INDEX IF NOT EXISTS drop_waitlist_verified_idx ON drop_waitlist(verified_at, id)",
			"CREATE INDEX IF NOT EXISTS drop_waitlist_invite_idx ON drop_waitlist(invite_id)",
			"CREATE INDEX IF NOT EXISTS drop_backups_state_created_idx ON drop_backups(state, created)",
			"CREATE INDEX IF NOT EXISTS idx_upload_links_created_by ON upload_links(created_by)",
			"CREATE INDEX IF NOT EXISTS drop_credit_lots_owner_order_idx ON drop_credit_lots(owner, order_id)",
			"CREATE INDEX IF NOT EXISTS drop_node_memory_at_idx ON drop_node_memory(at)",
		); err != nil {
			return err
		}
		admin := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && @request.auth.role = 'admin'"
		if nodes, err := app.FindCollectionByNameOrId("nodes"); err == nil {
			self := "@request.auth.id != '' && @request.auth.collectionName = 'nodes' && @request.auth.state != 'disabled' && id = @request.auth.id"
			nodes.ViewRule = types.Pointer("(" + admin + ") || (" + self + ")")
			if err := app.Save(nodes); err != nil {
				return err
			}
		}
		if placements, err := app.FindCollectionByNameOrId("placements"); err == nil {
			self := "@request.auth.id != '' && @request.auth.collectionName = 'nodes' && @request.auth.state != 'disabled' && node = @request.auth.id"
			rule := "(" + admin + ") || (" + self + ")"
			placements.ListRule = types.Pointer(rule)
			placements.ViewRule = types.Pointer(rule)
			if err := app.Save(placements); err != nil {
				return err
			}
		}
		return nil
	}, noRollback("Restore the pre-upgrade backup to roll back hardening and scale indexes."), "1820003080_hardening_and_indexes.js")

	// Migration 76: Restore private-app visibility guard on placements rules
	// (preventing admin /api/realtime subscriptions from observing developer_private
	// placements) and drop the retired drop_catalog_submissions table.
	core.AppMigrations.Register(func(app core.App) error {
		if placements, err := app.FindCollectionByNameOrId("placements"); err == nil {
			admin := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && @request.auth.role = 'admin' && (app.developer_private = false || app.owner = @request.auth.id)"
			self := "@request.auth.id != '' && @request.auth.collectionName = 'nodes' && @request.auth.state != 'disabled' && node = @request.auth.id"
			rule := "(" + admin + ") || (" + self + ")"
			placements.ListRule = types.Pointer(rule)
			placements.ViewRule = types.Pointer(rule)
			if err := app.Save(placements); err != nil {
				return err
			}
		}
		_, err := app.DB().NewQuery("DROP TABLE IF EXISTS drop_catalog_submissions").Execute()
		return err
	}, noRollback("Restore the pre-upgrade backup to roll back placements visibility hardening."), "1820003090_placements_private_visibility.js")

	// Migration 77: Lower the default negative credit allowance (overdraft_limit)
	// from 500 credits (€5.00) to 50 credits (€0.50) for all accounts.
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"UPDATE drop_credit_settings SET overdraft_limit=50 WHERE id=1",
			"UPDATE drop_credit_accounts SET blocked=1 WHERE balance<=-(SELECT overdraft_limit*1000000 FROM drop_credit_settings WHERE id=1)",
		)
	}, noRollback("Use billing.configure to restore the previous overdraft_limit."), "1820003100_default_overdraft_50.js")

	// Migration 78: Add singleton waitlist settings table so admins can toggle
	// between invite-only waitlist mode (default enabled) and open email sign-in.
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_waitlist_settings (
				id INTEGER PRIMARY KEY CHECK(id=1),
				enabled INTEGER NOT NULL DEFAULT 1 CHECK(enabled IN (0,1))
			)`,
			"INSERT INTO drop_waitlist_settings(id, enabled) VALUES(1, 1)",
		)
	}, noRollback("Use waitlist.configure to restore the previous waitlist setting."), "1820003110_waitlist_settings.js")

	// Migration 79: Add AWS-style soft per-account app-creation limits
	// (global defaults in drop_credit_settings, seeded per user into
	// drop_credit_accounts on account creation and individually editable).
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`ALTER TABLE drop_credit_settings
				ADD COLUMN default_unfunded_app_limit INTEGER NOT NULL DEFAULT 2 CHECK(default_unfunded_app_limit BETWEEN 0 AND 10000)`,
			`ALTER TABLE drop_credit_settings
				ADD COLUMN default_funded_app_limit INTEGER NOT NULL DEFAULT 10 CHECK(default_funded_app_limit BETWEEN 1 AND 10000)`,
			`ALTER TABLE drop_credit_accounts
				ADD COLUMN unfunded_app_limit INTEGER NOT NULL DEFAULT 2 CHECK(unfunded_app_limit BETWEEN 0 AND 10000)`,
			`ALTER TABLE drop_credit_accounts
				ADD COLUMN funded_app_limit INTEGER NOT NULL DEFAULT 10 CHECK(funded_app_limit BETWEEN 1 AND 10000)`,
			"DROP TRIGGER IF EXISTS drop_credit_create",
			`CREATE TRIGGER drop_credit_create AFTER INSERT ON users
				WHEN NEW.role IN ('user','developer') OR NEW.email='account@drop.invalid' BEGIN
					INSERT INTO drop_credit_accounts(owner, unfunded_app_limit, funded_app_limit)
						SELECT NEW.id, default_unfunded_app_limit, default_funded_app_limit
						FROM drop_credit_settings WHERE id=1;
					INSERT INTO drop_credit_ledger(owner,kind,delta,source)
						SELECT NEW.id,'adjustment',starting*1000000,'initial:'||NEW.id FROM drop_credit_settings WHERE starting>0;
				END`,
		)
	}, noRollback("Restore the pre-upgrade backup to roll back app limits."), "1820003120_app_limits.js")

	// Migration 80: Custom domains (Cloudflare for SaaS) with pro-rata daily
	// billing (€1/month customer price, €0.10/month provider cost reference)
	// and 7-day out-of-funds grace period.
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`ALTER TABLE drop_credit_settings
				ADD COLUMN custom_domain_monthly_euro_cents INTEGER NOT NULL DEFAULT 100 CHECK(custom_domain_monthly_euro_cents BETWEEN 0 AND 1000000)`,
			`ALTER TABLE drop_credit_settings
				ADD COLUMN custom_domain_provider_cost_euro_cents INTEGER NOT NULL DEFAULT 10 CHECK(custom_domain_provider_cost_euro_cents BETWEEN 0 AND 1000000)`,
			`CREATE TABLE drop_custom_domains (
				id TEXT PRIMARY KEY,
				app TEXT NOT NULL UNIQUE REFERENCES apps(id) ON DELETE CASCADE,
				owner TEXT NOT NULL,
				hostname TEXT NOT NULL UNIQUE,
				state TEXT NOT NULL CHECK(state IN ('pending','active','failed','deleting')),
				dcv_method TEXT NOT NULL CHECK(dcv_method IN ('txt','http')),
				dcv_target TEXT NOT NULL DEFAULT '',
				cname_target TEXT NOT NULL DEFAULT '',
				cloudflare_id TEXT NOT NULL DEFAULT '',
				cf_status TEXT NOT NULL DEFAULT '',
				ssl_status TEXT NOT NULL DEFAULT '',
				edge_errors TEXT NOT NULL DEFAULT '[]',
				created INTEGER NOT NULL DEFAULT(unixepoch()),
				activated_at INTEGER NOT NULL DEFAULT 0,
				billed_through INTEGER NOT NULL DEFAULT 0,
				grace_until INTEGER NOT NULL DEFAULT 0,
				price_euro_cents INTEGER NOT NULL DEFAULT 100,
				provider_cost_euro_cents INTEGER NOT NULL DEFAULT 10,
				updated INTEGER NOT NULL DEFAULT(unixepoch())
			)`,
			`CREATE INDEX drop_custom_domains_owner_idx ON drop_custom_domains(owner)`,
			`CREATE INDEX drop_custom_domains_state_idx ON drop_custom_domains(state, updated)`,
			`CREATE TABLE drop_custom_domain_carry (
				owner TEXT PRIMARY KEY,
				fraction TEXT NOT NULL DEFAULT '0'
			)`,
		)
	}, noRollback("Restore the pre-upgrade backup to roll back custom domains."), "1820003130_custom_domains.js")

	// Migration 81: Allow state='paused' on drop_custom_domains so custom domains
	// pause immediately (deleting from Cloudflare to stop provider costs) whenever
	// real credit balance drops to <= 0 and resume automatically on top-up.
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_custom_domains_new (
				id TEXT PRIMARY KEY,
				app TEXT NOT NULL UNIQUE REFERENCES apps(id) ON DELETE CASCADE,
				owner TEXT NOT NULL,
				hostname TEXT NOT NULL UNIQUE,
				state TEXT NOT NULL CHECK(state IN ('pending','active','paused','failed','deleting')),
				dcv_method TEXT NOT NULL CHECK(dcv_method IN ('txt','http')),
				dcv_target TEXT NOT NULL DEFAULT '',
				cname_target TEXT NOT NULL DEFAULT '',
				cloudflare_id TEXT NOT NULL DEFAULT '',
				cf_status TEXT NOT NULL DEFAULT '',
				ssl_status TEXT NOT NULL DEFAULT '',
				edge_errors TEXT NOT NULL DEFAULT '[]',
				created INTEGER NOT NULL DEFAULT(unixepoch()),
				activated_at INTEGER NOT NULL DEFAULT 0,
				billed_through INTEGER NOT NULL DEFAULT 0,
				grace_until INTEGER NOT NULL DEFAULT 0,
				price_euro_cents INTEGER NOT NULL DEFAULT 100,
				provider_cost_euro_cents INTEGER NOT NULL DEFAULT 10,
				updated INTEGER NOT NULL DEFAULT(unixepoch())
			)`,
			`INSERT INTO drop_custom_domains_new SELECT * FROM drop_custom_domains`,
			`DROP TABLE drop_custom_domains`,
			`ALTER TABLE drop_custom_domains_new RENAME TO drop_custom_domains`,
			`CREATE INDEX drop_custom_domains_owner_idx ON drop_custom_domains(owner)`,
			`CREATE INDEX drop_custom_domains_state_idx ON drop_custom_domains(state, updated)`,
		)
	}, noRollback("Restore the pre-upgrade backup to roll back custom domain pause state."), "1820003140_custom_domain_paused.js")

	// Migration 82: Move all metered resource pricing (compute, S3, backup
	// storage, and prepaid daily custom domains) to native microcredit tariffs
	// completely independent of fiat currencies or USD/EUR exchange rates.
	// Remove legacy fiat/FX metering columns and the obsolete monthly carry table.
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			// Drop triggers that reference drop_credit_settings before rebuilding it.
			`DROP TRIGGER IF EXISTS drop_credit_apply`,
			`DROP TRIGGER IF EXISTS drop_credit_create`,
			`DROP TRIGGER IF EXISTS drop_backup_begin_billing`,

			// 1. Rebuild drop_credit_settings with native microcredit tariffs.
			`CREATE TABLE drop_credit_settings_new (
				id INTEGER PRIMARY KEY CHECK(id=1),
				euro_micros_per_credit INTEGER NOT NULL CHECK(euro_micros_per_credit BETWEEN 1 AND 1000000),
				pack INTEGER NOT NULL CHECK(pack BETWEEN 1 AND cap),
				cap INTEGER NOT NULL CHECK(cap BETWEEN 1 AND 1000000),
				starting INTEGER NOT NULL CHECK(starting BETWEEN 0 AND cap),
				overdraft_limit INTEGER NOT NULL DEFAULT 50 CHECK(overdraft_limit BETWEEN 0 AND 1000000),
				default_unfunded_app_limit INTEGER NOT NULL DEFAULT 2 CHECK(default_unfunded_app_limit BETWEEN 0 AND 10000),
				default_funded_app_limit INTEGER NOT NULL DEFAULT 10 CHECK(default_funded_app_limit BETWEEN 1 AND 10000),
				compute_microcredits_per_unit_hour INTEGER NOT NULL DEFAULT 1000000 CHECK(compute_microcredits_per_unit_hour BETWEEN 0 AND 1000000000),
				s3_class_a_microcredits_per_1k INTEGER NOT NULL DEFAULT 625000 CHECK(s3_class_a_microcredits_per_1k BETWEEN 0 AND 1000000000),
				s3_class_b_microcredits_per_1k INTEGER NOT NULL DEFAULT 50000 CHECK(s3_class_b_microcredits_per_1k BETWEEN 0 AND 1000000000),
				s3_egress_microcredits_per_gib INTEGER NOT NULL DEFAULT 11250000 CHECK(s3_egress_microcredits_per_gib BETWEEN 0 AND 10000000000),
				s3_storage_microcredits_per_gib_month INTEGER NOT NULL DEFAULT 2875000 CHECK(s3_storage_microcredits_per_gib_month BETWEEN 0 AND 10000000000),
				backup_microcredits_per_gib_month INTEGER NOT NULL DEFAULT 2875000 CHECK(backup_microcredits_per_gib_month BETWEEN 0 AND 10000000000),
				custom_domain_daily_microcredits INTEGER NOT NULL DEFAULT 4000000 CHECK(custom_domain_daily_microcredits BETWEEN 0 AND 10000000000)
			)`,
			`INSERT INTO drop_credit_settings_new (
				id, euro_micros_per_credit, pack, cap, starting, overdraft_limit,
				default_unfunded_app_limit, default_funded_app_limit,
				compute_microcredits_per_unit_hour,
				s3_class_a_microcredits_per_1k,
				s3_class_b_microcredits_per_1k,
				s3_egress_microcredits_per_gib,
				s3_storage_microcredits_per_gib_month,
				backup_microcredits_per_gib_month,
				custom_domain_daily_microcredits
			)
			SELECT
				id, euro_micros_per_credit, pack, cap, starting, overdraft_limit,
				default_unfunded_app_limit, default_funded_app_limit,
				1000000,
				CAST(ROUND(5000.0 * markup_ppm * eur_per_usd_ppm / (euro_micros_per_credit * 1000000.0)) AS INTEGER),
				CAST(ROUND(400.0 * markup_ppm * eur_per_usd_ppm / (euro_micros_per_credit * 1000000.0)) AS INTEGER),
				CAST(ROUND(90000.0 * markup_ppm * eur_per_usd_ppm / (euro_micros_per_credit * 1000000.0)) AS INTEGER),
				CAST(ROUND(23000.0 * markup_ppm * eur_per_usd_ppm / (euro_micros_per_credit * 1000000.0)) AS INTEGER),
				CAST(ROUND(23000.0 * markup_ppm * eur_per_usd_ppm / (euro_micros_per_credit * 1000000.0)) AS INTEGER),
				CASE
					WHEN custom_domain_monthly_euro_cents = 0 THEN 0
					WHEN custom_domain_monthly_euro_cents = 100 THEN 4000000
					ELSE CAST(ROUND(custom_domain_monthly_euro_cents * 10000.0 * 1000000.0 / (euro_micros_per_credit * 30.0)) AS INTEGER)
				END
			FROM drop_credit_settings`,
			`DROP TABLE drop_credit_settings`,
			`ALTER TABLE drop_credit_settings_new RENAME TO drop_credit_settings`,
			`CREATE TRIGGER drop_credit_apply AFTER INSERT ON drop_credit_ledger BEGIN
				UPDATE drop_credit_accounts
				SET balance = balance + NEW.delta,
					paid = MAX(paid, NEW.delta > 0),
					blocked = CASE
						WHEN balance + NEW.delta <= -(SELECT overdraft_limit * 1000000 FROM drop_credit_settings WHERE id = 1) THEN 1
						WHEN balance + NEW.delta > 0 THEN 0
						ELSE blocked
					END
				WHERE owner = NEW.owner;
				SELECT CASE WHEN changes()<>1 THEN RAISE(ABORT,'missing credit account') END;
			END`,
			`CREATE TRIGGER drop_credit_create AFTER INSERT ON users
				WHEN NEW.role IN ('user','developer') OR NEW.email='account@drop.invalid' BEGIN
					INSERT INTO drop_credit_accounts(owner, unfunded_app_limit, funded_app_limit)
						SELECT NEW.id, default_unfunded_app_limit, default_funded_app_limit
						FROM drop_credit_settings WHERE id=1;
					INSERT INTO drop_credit_ledger(owner,kind,delta,source)
						SELECT NEW.id,'adjustment',starting*1000000,'initial:'||NEW.id FROM drop_credit_settings WHERE starting>0;
				END`,

			// 2. Rebuild drop_custom_domains with native daily_microcredits and drop carry table.
			`CREATE TABLE drop_custom_domains_new (
				id TEXT PRIMARY KEY,
				app TEXT NOT NULL UNIQUE REFERENCES apps(id) ON DELETE CASCADE,
				owner TEXT NOT NULL,
				hostname TEXT NOT NULL UNIQUE,
				state TEXT NOT NULL CHECK(state IN ('pending','active','paused','failed','deleting')),
				dcv_method TEXT NOT NULL CHECK(dcv_method IN ('txt','http')),
				dcv_target TEXT NOT NULL DEFAULT '',
				cname_target TEXT NOT NULL DEFAULT '',
				cloudflare_id TEXT NOT NULL DEFAULT '',
				cf_status TEXT NOT NULL DEFAULT '',
				ssl_status TEXT NOT NULL DEFAULT '',
				edge_errors TEXT NOT NULL DEFAULT '[]',
				created INTEGER NOT NULL DEFAULT(unixepoch()),
				activated_at INTEGER NOT NULL DEFAULT 0,
				billed_through INTEGER NOT NULL DEFAULT 0,
				grace_until INTEGER NOT NULL DEFAULT 0,
				daily_microcredits INTEGER NOT NULL DEFAULT 4000000 CHECK(daily_microcredits BETWEEN 0 AND 10000000000),
				updated INTEGER NOT NULL DEFAULT(unixepoch())
			)`,
			`INSERT INTO drop_custom_domains_new (
				id, app, owner, hostname, state, dcv_method, dcv_target, cname_target,
				cloudflare_id, cf_status, ssl_status, edge_errors, created, activated_at,
				billed_through, grace_until, daily_microcredits, updated
			)
			SELECT
				id, app, owner, hostname, state, dcv_method, dcv_target, cname_target,
				cloudflare_id, cf_status, ssl_status, edge_errors, created, activated_at,
				billed_through, grace_until,
				CASE
					WHEN price_euro_cents = 0 THEN 0
					WHEN price_euro_cents = 100 THEN 4000000
					ELSE CAST(ROUND(price_euro_cents * 10000.0 * 1000000.0 / ((SELECT euro_micros_per_credit FROM drop_credit_settings WHERE id=1) * 30.0)) AS INTEGER)
				END,
				updated
			FROM drop_custom_domains`,
			`DROP TABLE drop_custom_domains`,
			`ALTER TABLE drop_custom_domains_new RENAME TO drop_custom_domains`,
			`CREATE INDEX drop_custom_domains_owner_idx ON drop_custom_domains(owner)`,
			`CREATE INDEX drop_custom_domains_state_idx ON drop_custom_domains(state, updated)`,
			`DROP TABLE IF EXISTS drop_custom_domain_carry`,

			// 3. Rebuild drop_backup_meter with native microcredits_per_gib_month.
			`DROP TRIGGER IF EXISTS drop_backup_begin_billing`,
			`CREATE TABLE drop_backup_meter_new (
				backup TEXT PRIMARY KEY REFERENCES drop_backups(id) ON DELETE CASCADE,
				ready_at INTEGER NOT NULL,
				through INTEGER NOT NULL,
				microcredits_per_gib_month INTEGER NOT NULL DEFAULT 2875000 CHECK(microcredits_per_gib_month BETWEEN 0 AND 10000000000)
			)`,
			`INSERT INTO drop_backup_meter_new (backup, ready_at, through, microcredits_per_gib_month)
			SELECT
				backup, ready_at, through,
				CASE
					WHEN price > 0 THEN CAST(ROUND(23000.0 * markup * exchange / (price * 1000000.0)) AS INTEGER)
					ELSE (SELECT backup_microcredits_per_gib_month FROM drop_credit_settings WHERE id=1)
				END
			FROM drop_backup_meter`,
			`DROP TABLE drop_backup_meter`,
			`ALTER TABLE drop_backup_meter_new RENAME TO drop_backup_meter`,
			`CREATE INDEX drop_backup_meter_due ON drop_backup_meter(through)`,
			`CREATE TRIGGER drop_backup_begin_billing AFTER UPDATE OF state ON drop_backups
			WHEN NEW.state='ready' AND OLD.state IN ('pending','uploading') BEGIN
				INSERT OR IGNORE INTO drop_backup_meter(backup, ready_at, through, microcredits_per_gib_month)
				SELECT NEW.id, unixepoch(), unixepoch(), backup_microcredits_per_gib_month
				FROM drop_credit_settings WHERE id=1;
			END`,

			// 4. Freeze compute microcredits_per_unit_hour per deployment execution.
			`ALTER TABLE drop_credit_executions
				ADD COLUMN microcredits_per_unit_hour INTEGER NOT NULL DEFAULT 1000000 CHECK(microcredits_per_unit_hour BETWEEN 0 AND 1000000000)`,
			`DROP TRIGGER IF EXISTS drop_credit_execution_create`,
			`DROP TRIGGER IF EXISTS drop_credit_execution_update`,
			`CREATE TRIGGER drop_credit_execution_create AFTER INSERT ON apps WHEN NEW.current_release<>'' BEGIN
				INSERT OR IGNORE INTO drop_credit_executions(app, deployment, units, microcredits_per_unit_hour)
				SELECT NEW.id, NEW.nib_app_id||'-dep-'||CAST(NEW.deployment_seq AS INTEGER),
					CASE WHEN NEW.beta_digest<>'' OR NEW.private_tiered=1 THEN max(1, CAST(NEW.memory_mib/256 AS INTEGER)) ELSE NEW.vcpu END,
					compute_microcredits_per_unit_hour
				FROM drop_credit_settings WHERE id=1;
			END`,
			`CREATE TRIGGER drop_credit_execution_update AFTER UPDATE OF deployment_seq,current_release ON apps WHEN NEW.current_release<>'' BEGIN
				INSERT OR IGNORE INTO drop_credit_executions(app, deployment, units, microcredits_per_unit_hour)
				SELECT NEW.id, NEW.nib_app_id||'-dep-'||CAST(NEW.deployment_seq AS INTEGER),
					CASE WHEN NEW.beta_digest<>'' OR NEW.private_tiered=1 THEN max(1, CAST(NEW.memory_mib/256 AS INTEGER)) ELSE NEW.vcpu END,
					compute_microcredits_per_unit_hour
				FROM drop_credit_settings WHERE id=1;
			END`,
		)
	}, noRollback("Restore the pre-upgrade backup to roll back credit-native pricing."), "1820003150_credit_native_pricing.js")
}
