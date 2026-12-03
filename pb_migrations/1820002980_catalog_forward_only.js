// Move catalog upgrades to forward-only universal compatibility and add scale indexes.
migrate((app) => {
  const run = (sql) => app.db().newQuery(sql).execute();
  run(`UPDATE drop_official_releases
    SET archived = 1
    WHERE published > 0 AND archived = 0
      AND EXISTS (
        SELECT 1 FROM drop_official_releases n
        WHERE n.product = drop_official_releases.product
          AND n.archived = 0
          AND n.published > drop_official_releases.published
      )`);
  run("DROP TABLE IF EXISTS drop_upgrade_sources");
  run("CREATE UNIQUE INDEX IF NOT EXISTS idx_drop_official_releases_one_current ON drop_official_releases(product) WHERE published > 0 AND archived = 0");
  run("CREATE INDEX IF NOT EXISTS idx_drop_official_releases_product_pub ON drop_official_releases(product, archived, published DESC)");
  run("CREATE INDEX IF NOT EXISTS idx_drop_official_releases_published ON drop_official_releases(published DESC)");
  run("CREATE INDEX IF NOT EXISTS idx_drop_official_releases_commit ON drop_official_releases(commit_url)");
  run("CREATE INDEX IF NOT EXISTS idx_apps_official_product_target ON apps(official_product, official_target) WHERE deleting = 0");
}, () => { throw new Error("Restore the database backup to roll back forward-only catalog migrations."); });
