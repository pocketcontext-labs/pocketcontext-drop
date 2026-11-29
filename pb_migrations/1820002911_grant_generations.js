// Freeze how each generation was first served, including all pre-upgrade executions.
migrate((app) => {
  app.db().newQuery("ALTER TABLE drop_credit_executions ADD COLUMN offline_mode INTEGER NOT NULL DEFAULT -1 CHECK(offline_mode IN (-1,0,1))").execute();
  app.db().newQuery("UPDATE drop_credit_executions SET offline_mode=0").execute();
}, () => { throw new Error("Restore the database backup."); });
