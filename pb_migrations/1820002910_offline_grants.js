// Private deployment spending authorities survive moves, node loss and deletion.
migrate((app) => {
  app.db().newQuery(`CREATE TABLE drop_offline_grants (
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
  )`).execute();
  app.db().newQuery("CREATE INDEX drop_grants_owner ON drop_offline_grants(owner,settled)").execute();
  app.db().newQuery("CREATE UNIQUE INDEX drop_grants_app_open ON drop_offline_grants(app) WHERE closed=0").execute();
}, () => {
  throw new Error("Rollback requires restoring the database backup.");
});
