// Add composite indexes so admin credit account listing, filtering,
// fleet summaries, and per-customer order pagination stay fast at thousands of
// customer accounts.
migrate((app) => {
  const run = sql => app.db().newQuery(sql).execute();

  run("CREATE INDEX IF NOT EXISTS drop_credit_accounts_blocked_balance_idx ON drop_credit_accounts(blocked, balance)");
  run("CREATE INDEX IF NOT EXISTS drop_credit_ledger_owner_kind_created_idx ON drop_credit_ledger(owner, kind, created)");
  run("CREATE INDEX IF NOT EXISTS credit_transactions_owner_disputed_idx ON credit_transactions(owner, disputed)");
  run("CREATE INDEX IF NOT EXISTS credit_transactions_owner_event_created_idx ON credit_transactions(owner, event_type, created DESC, id DESC)");
}, () => { throw new Error("Restore the pre-upgrade backup to roll back credit scale indexes."); });
