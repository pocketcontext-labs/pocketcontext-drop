// Control-plane retention decisions survive restarts and replica restores.
migrate(app => {
  app.db().newQuery(`CREATE TABLE drop_retention (
    app TEXT PRIMARY KEY, owner TEXT NOT NULL, bucket TEXT NOT NULL, due INTEGER NOT NULL,
    state TEXT NOT NULL DEFAULT 'funded' CHECK(state IN ('funded','notice','grace','deleting','deleted')),
    deadline INTEGER NOT NULL DEFAULT 0, completed INTEGER NOT NULL DEFAULT 0
  )`).execute();
  app.db().newQuery("CREATE TABLE drop_retention_fences(app TEXT NOT NULL,grant_id TEXT NOT NULL,PRIMARY KEY(app,grant_id))").execute();
  app.db().newQuery("CREATE TABLE drop_retention_inventory(bucket TEXT NOT NULL,app TEXT NOT NULL,day TEXT NOT NULL,current_bytes INTEGER NOT NULL,noncurrent_bytes INTEGER NOT NULL,PRIMARY KEY(bucket,app))").execute();
}, () => { throw new Error("Restore a backup to roll back retention decisions."); });
