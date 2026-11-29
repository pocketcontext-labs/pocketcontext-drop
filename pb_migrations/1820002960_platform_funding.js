// Existing grants retain the customer settlement terms under which they were issued.
migrate(app => {
  app.db().newQuery("ALTER TABLE drop_offline_grants ADD COLUMN platform_funded INTEGER NOT NULL DEFAULT 0 CHECK(platform_funded IN (0,1))").execute();
  app.db().newQuery("CREATE INDEX drop_platform_grants_due ON drop_offline_grants(ends,owner) WHERE platform_funded=1 AND closed=1 AND settled=0").execute();
}, () => { throw new Error("Restore the pre-upgrade database backup."); });
