migrate((app) => {
  app.db().newQuery(`CREATE TABLE drop_daily_exports (
    bucket TEXT NOT NULL, day TEXT NOT NULL, lens_revision INTEGER NOT NULL,
    cur_revision INTEGER NOT NULL, lens_digest TEXT NOT NULL, cur_digest TEXT NOT NULL,
    unattributed_egress_nanousd INTEGER NOT NULL,
    PRIMARY KEY(bucket, day)
  )`).execute();
  app.db().newQuery(`CREATE TABLE drop_daily_prefix_costs (
    bucket TEXT NOT NULL, day TEXT NOT NULL, prefix TEXT NOT NULL,
    uploaded INTEGER NOT NULL, downloaded INTEGER NOT NULL, storage_nanousd INTEGER NOT NULL,
    tier1_nanousd INTEGER NOT NULL, tier2_nanousd INTEGER NOT NULL, egress_nanousd INTEGER NOT NULL,
    has_lens INTEGER NOT NULL, has_cur INTEGER NOT NULL, PRIMARY KEY(bucket,day,prefix)
  )`).execute();
}, () => { throw new Error("Restore a backup to roll back daily export accounting."); });
