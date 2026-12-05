// Polar billing journal (integer euro cents, append-only), checkout tracking,
// and 1-year (365-day) FIFO credit lot expiration tables.
// Every Polar payment or refund commits atomically alongside drop_credit_ledger
// in one SQLite transaction, guarded by UNIQUE(external_event_id).
migrate((app) => {
  const run = sql => app.db().newQuery(sql).execute();

  run(`CREATE TABLE credit_transactions (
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
  )`);
  run("CREATE TRIGGER credit_transactions_no_update BEFORE UPDATE ON credit_transactions BEGIN SELECT RAISE(ABORT,'append-only ledger'); END");
  run("CREATE TRIGGER credit_transactions_no_delete BEFORE DELETE ON credit_transactions BEGIN SELECT RAISE(ABORT,'append-only ledger'); END");
  run("CREATE INDEX credit_transactions_owner_idx ON credit_transactions(owner, id)");
  run("CREATE INDEX credit_transactions_order_idx ON credit_transactions(order_id, id)");

  run(`CREATE TABLE drop_polar_checkouts (
    checkout_id TEXT PRIMARY KEY,
    owner TEXT NOT NULL,
    product_id TEXT NOT NULL,
    pack TEXT NOT NULL,
    amount_cents INTEGER NOT NULL,
    environment TEXT NOT NULL,
    created INTEGER NOT NULL DEFAULT(unixepoch())
  )`);
  run("CREATE INDEX drop_polar_checkouts_owner_idx ON drop_polar_checkouts(owner, created)");

  // Purchased credit lots expire 365 days after purchase and are consumed FIFO.
  run(`CREATE TABLE drop_credit_lots (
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
  )`);
  run("CREATE INDEX drop_credit_lots_expiry_idx ON drop_credit_lots(expires_at, owner) WHERE remaining_microcredits > 0 AND expired_at = 0");
  run("CREATE INDEX drop_credit_lots_owner_idx ON drop_credit_lots(owner, expires_at, id)");

  // Per-owner cursor tracking the highest drop_credit_ledger.id reconciled into
  // drop_credit_lots and the signed non-expiring balance (positive permanent
  // grants or negative overdraft debt). Invariant:
  //   drop_credit_accounts.balance == SUM(open lot remaining) + non_expiring
  run(`CREATE TABLE drop_credit_lot_cursor (
    owner TEXT PRIMARY KEY,
    last_ledger_id INTEGER NOT NULL DEFAULT 0,
    non_expiring INTEGER NOT NULL DEFAULT 0
  )`);
}, () => { throw new Error("Restore the pre-upgrade backup to roll back Polar billing tables."); });
