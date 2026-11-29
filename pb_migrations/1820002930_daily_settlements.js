migrate((app) => {
  app.db().newQuery(`ALTER TABLE drop_offline_grants ADD COLUMN s3_charged INTEGER NOT NULL DEFAULT 0 CHECK(s3_charged BETWEEN 0 AND s3_cap)`).execute();
  app.db().newQuery(`CREATE TABLE drop_daily_grant_charges (
    grant_id TEXT NOT NULL, day TEXT NOT NULL, amount INTEGER NOT NULL CHECK(amount>=0), PRIMARY KEY(grant_id,day)
  )`).execute();
  app.db().newQuery(`CREATE TABLE drop_export_enrollment (
    app TEXT PRIMARY KEY, owner TEXT NOT NULL, first_day TEXT NOT NULL
  )`).execute();
  app.db().newQuery(`CREATE TABLE drop_export_legacy_days (
    app TEXT NOT NULL, day TEXT NOT NULL, PRIMARY KEY(app,day)
  )`).execute();
  app.db().newQuery(`CREATE TRIGGER drop_mark_legacy_reserve AFTER INSERT ON drop_storage_reservations BEGIN
    INSERT OR IGNORE INTO drop_export_legacy_days VALUES(NEW.app,date(NEW.created,'unixepoch'));
  END`).execute();
  app.db().newQuery(`CREATE TABLE drop_legacy_reservation_intervals (
    token TEXT PRIMARY KEY, app TEXT NOT NULL, first_day TEXT NOT NULL, last_day TEXT NOT NULL
  )`).execute();
  app.db().newQuery("CREATE INDEX drop_legacy_reservation_days ON drop_legacy_reservation_intervals(app,first_day,last_day)").execute();
  app.db().newQuery(`CREATE TRIGGER drop_mark_legacy_finish AFTER UPDATE OF state ON drop_storage_reservations BEGIN
    INSERT INTO drop_legacy_reservation_intervals VALUES(NEW.token,NEW.app,date(NEW.created,'unixepoch'),date('now'))
      ON CONFLICT(token) DO UPDATE SET last_day=excluded.last_day;
  END`).execute();
  app.db().newQuery(`CREATE TABLE drop_daily_settlements (
    bucket TEXT NOT NULL, day TEXT NOT NULL, app TEXT NOT NULL, owner TEXT NOT NULL,
    lens_revision INTEGER NOT NULL, cur_revision INTEGER NOT NULL,charged INTEGER NOT NULL,
    euro_micros_per_credit INTEGER NOT NULL,markup_ppm INTEGER NOT NULL,eur_per_usd_ppm INTEGER NOT NULL,
    PRIMARY KEY(bucket,day,app)
  )`).execute();
}, () => { throw new Error("Restore a backup to roll back daily settlements."); });
