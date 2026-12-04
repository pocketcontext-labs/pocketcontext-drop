// Simplify Drop credits: allow negative balances up to a configurable overdraft
// limit (default 500 credits / €5.00), unify compute metering on the control
// plane, enable S3 and backups immediately for new accounts, and drop offline
// grant, daily export settlement and retention tables.
migrate((app) => {
  const run = sql => app.db().newQuery(sql).execute();

  run(`ALTER TABLE drop_credit_settings
    ADD COLUMN overdraft_limit INTEGER NOT NULL DEFAULT 500 CHECK(overdraft_limit BETWEEN 0 AND 1000000)`);

  // Recreate drop_credit_accounts without CHECK(balance >= 0) or trial fields.
  // Drop and recreate triggers referencing drop_credit_accounts so SQLite's
  // ALTER TABLE RENAME validation succeeds cleanly.
  run("DROP TRIGGER IF EXISTS drop_credit_apply");
  run("DROP TRIGGER IF EXISTS drop_credit_create");
  run(`CREATE TABLE drop_credit_accounts_new (
    owner TEXT PRIMARY KEY,
    balance INTEGER NOT NULL DEFAULT 0,
    paid INTEGER NOT NULL DEFAULT 0
  )`);
  run(`INSERT INTO drop_credit_accounts_new(owner, balance, paid)
    SELECT owner, balance, paid FROM drop_credit_accounts`);
  run("DROP TABLE drop_credit_accounts");
  run("ALTER TABLE drop_credit_accounts_new RENAME TO drop_credit_accounts");
  run(`CREATE TRIGGER drop_credit_apply AFTER INSERT ON drop_credit_ledger BEGIN
    UPDATE drop_credit_accounts SET balance=balance+NEW.delta,paid=MAX(paid,NEW.delta>0) WHERE owner=NEW.owner;
    SELECT CASE WHEN changes()<>1 THEN RAISE(ABORT,'missing credit account') END;
  END`);
  run(`CREATE TRIGGER drop_credit_create AFTER INSERT ON users
    WHEN NEW.role IN ('user','developer') OR NEW.email='account@drop.invalid' BEGIN
      INSERT INTO drop_credit_accounts(owner) VALUES(NEW.id);
      INSERT INTO drop_credit_ledger(owner,kind,delta,source)
        SELECT NEW.id,'adjustment',starting*1000000,'initial:'||NEW.id FROM drop_credit_settings WHERE starting>0;
    END`);

  // Baseline previously grant-metered deployments so switching back to central
  // counter metering never double-charges already-billed runtime.
  run(`UPDATE drop_credit_executions
    SET legacy = CASE WHEN offline_mode = 1 THEN 1 ELSE legacy END,
        offline_mode = 0
    WHERE offline_mode != 0`);

  // Release any billing holds for accounts now within their overdraft limit.
  run(`UPDATE apps
    SET archived = CASE WHEN EXISTS(SELECT 1 FROM drop_credit_holds h WHERE h.app = apps.id AND h.reason = 'trial') THEN 0 ELSE archived END,
        archived_at = CASE WHEN EXISTS(SELECT 1 FROM drop_credit_holds h WHERE h.app = apps.id AND h.reason = 'trial') THEN '' ELSE archived_at END,
        desired_state = (SELECT h.previous_state FROM drop_credit_holds h WHERE h.app = apps.id)
    WHERE id IN (
      SELECT h.app FROM drop_credit_holds h
      JOIN apps a ON a.id = h.app
      JOIN drop_credit_accounts c ON c.owner = a.owner
      WHERE c.balance > -(SELECT overdraft_limit * 1000000 FROM drop_credit_settings WHERE id = 1)
    )`);
  run(`DELETE FROM drop_credit_holds
    WHERE app IN (
      SELECT a.id FROM apps a
      JOIN drop_credit_accounts c ON c.owner = a.owner
      WHERE c.balance > -(SELECT overdraft_limit * 1000000 FROM drop_credit_settings WHERE id = 1)
    )`);

  // Promote previously local-only managed apps so zero-balance accounts gain S3
  // replication and backups immediately on upgrade.
  run(`UPDATE apps
    SET deployment_seq = deployment_seq + 1, billing_deferred_seq = 0
    WHERE current_release != '' AND crew_enrollment != '' AND archived = 0
      AND (id IN (SELECT app FROM drop_credit_local_deploy)
           OR owner IN (SELECT owner FROM drop_credit_accounts WHERE balance = 0))`);
  run("UPDATE apps SET billing_deferred_seq = 0 WHERE billing_deferred_seq != 0");
  run("UPDATE nodes SET desired_seq = desired_seq + 1");

  for (const table of [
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
  ]) {
    run(`DROP TABLE IF EXISTS ${table}`);
  }
}, () => { throw new Error("Restore the pre-upgrade backup to roll back simplified credits."); });
