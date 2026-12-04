// Add daily S3 + egress billing state and persistent blocked flag on credit
// accounts. Once an account reaches -overdraft_limit it becomes blocked and
// stays blocked until its balance returns strictly above 0 (> €0.00), while
// daily S3 storage charges continue to accrue on negative balances.
migrate((app) => {
  const run = sql => app.db().newQuery(sql).execute();

  run("ALTER TABLE drop_credit_accounts ADD COLUMN blocked INTEGER NOT NULL DEFAULT 0");

  // Mark any account already at or below the overdraft floor as blocked.
  run(`UPDATE drop_credit_accounts
    SET blocked = 1
    WHERE balance <= -(SELECT overdraft_limit * 1000000 FROM drop_credit_settings WHERE id = 1)`);

  // Update drop_credit_apply so blocked latches on at <= -overdraft_limit and
  // clears only when the balance becomes strictly positive (> 0).
  run("DROP TRIGGER IF EXISTS drop_credit_apply");
  run(`CREATE TRIGGER drop_credit_apply AFTER INSERT ON drop_credit_ledger BEGIN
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
  END`);

  // Cumulative daily S3 + egress settlement tracking per (app, UTC day).
  run(`CREATE TABLE drop_s3_billing (
    app TEXT NOT NULL,
    day TEXT NOT NULL,
    billed_microcredits INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (app, day)
  )`);

  // Cutover baseline: never retroactively bill usage rows collected before the
  // UTC day this migration ran.
  run(`INSERT OR IGNORE INTO drop_usage_state (name, value)
    VALUES ('s3_billing_start_day', date('now'))`);
}, () => { throw new Error("Restore the pre-upgrade backup to roll back S3 billing."); });
