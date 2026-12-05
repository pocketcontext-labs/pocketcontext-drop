// German B2C compliance (§ 195, § 199 Abs. 1, § 307, § 355, § 356a BGB):
// - Purchased credit packs expire at the end of the 3rd calendar year after
//   the year of purchase (Jan 1 00:00:00 UTC of purchase_year + 4).
// - Tracks statutory withdrawal requests (drop_billing_withdrawals) with email
//   confirmation timestamps and duplicate-submission guards.
migrate((app) => {
  const run = sql => app.db().newQuery(sql).execute();

  run(`CREATE TABLE drop_billing_withdrawals (
    id INTEGER PRIMARY KEY,
    order_id TEXT NOT NULL UNIQUE,
    owner TEXT NOT NULL,
    refund_id TEXT NOT NULL DEFAULT '',
    refunded_cents INTEGER NOT NULL,
    polar_net_cents INTEGER NOT NULL,
    status TEXT NOT NULL DEFAULT 'requested',
    confirmation_sent_at INTEGER NOT NULL DEFAULT 0,
    created INTEGER NOT NULL DEFAULT(unixepoch())
  )`);
  run("CREATE INDEX drop_billing_withdrawals_owner_idx ON drop_billing_withdrawals(owner, created)");

  // Upgrade existing purchased credit expiration timestamps to the German
  // statutory 3-year end-of-calendar-year rule (§ 195, § 199 Abs. 1 BGB).
  // Temporarily replace the append-only update trigger on credit_transactions
  // only for this schema migration backfill, then immediately restore it.
  run("DROP TRIGGER IF EXISTS credit_transactions_no_update");
  run(`UPDATE credit_transactions
    SET expires_at = CAST(strftime('%s', printf('%04d-01-01 00:00:00', CAST(strftime('%Y', created, 'unixepoch') AS INTEGER) + 4)) AS INTEGER)
    WHERE event_type = 'order.paid' AND expires_at > 0`);
  run("CREATE TRIGGER credit_transactions_no_update BEFORE UPDATE ON credit_transactions BEGIN SELECT RAISE(ABORT,'append-only ledger'); END");

  run(`UPDATE drop_credit_lots
    SET expires_at = CAST(strftime('%s', printf('%04d-01-01 00:00:00', CAST(strftime('%Y', created, 'unixepoch') AS INTEGER) + 4)) AS INTEGER)
    WHERE expired_at = 0`);
}, () => { throw new Error("Restore the pre-upgrade backup to roll back German B2C billing tables."); });
