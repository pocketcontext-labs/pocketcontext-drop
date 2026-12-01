// Rename the node placement pool "beta" to "shared" and drop retired catalog tables.
migrate((app) => {
  const nodes = app.findCollectionByNameOrId("nodes");
  nodes.fields.getByName("pool").values = ["shared", "owner"];
  app.save(nodes);
  const run = (sql) => app.db().newQuery(sql).execute();
  run("UPDATE nodes SET pool='shared' WHERE pool='beta'");
  run("DROP TABLE IF EXISTS drop_official_config");
  run("DROP TABLE IF EXISTS drop_manifest_uploads");
  run("DROP TABLE IF EXISTS drop_official_rehearsals");
  run("DROP TABLE IF EXISTS drop_legacy_catalog_releases");
}, () => { throw new Error("Restore the database backup to roll back."); });
