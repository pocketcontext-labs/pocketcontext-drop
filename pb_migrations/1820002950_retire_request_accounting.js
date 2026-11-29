// Preserve app-day overlap evidence and release unfinished S3 requests at cutover.
// Paid observations are already in the wallet ledger. Drop absorbs any remaining
// difference, including fractional carry, rather than charging on late access logs.
migrate(app => {
  const run = sql => app.db().newQuery(sql).execute();
  run(`INSERT INTO drop_usage_state(name,value)
       SELECT 'retired-s3-hold:' || owner, CAST(sum(held) AS TEXT)
       FROM drop_storage_reservations WHERE held>0 GROUP BY owner`);
  run(`WITH RECURSIVE spans(app,first_day,last_day) AS (
         SELECT app,first_day,last_day FROM drop_legacy_reservation_intervals
         UNION
         SELECT app,date(created,'unixepoch'),CASE WHEN state IN ('pending','observed')
           THEN date('now') ELSE date(created,'unixepoch') END FROM drop_storage_reservations
       ), days(app,day,last_day) AS (
         SELECT app,first_day,max(last_day) FROM spans GROUP BY app,first_day
         UNION SELECT app,date(day,'+1 day'),last_day FROM days WHERE day<last_day
       )
       INSERT OR IGNORE INTO drop_export_legacy_days(app,day) SELECT app,day FROM days`);
  run("DROP TABLE drop_storage_reservations");
  run("DROP TABLE drop_legacy_reservation_intervals");
  run("DROP TABLE drop_credit_s3_receipts");
  run("DROP TABLE drop_credit_s3_carry");
}, () => { throw new Error("Restore the pre-upgrade backup to roll back grant-only storage."); });
