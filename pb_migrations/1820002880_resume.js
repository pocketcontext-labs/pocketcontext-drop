// Resume after failover (docs/hosting.md#resume-after-failover). The nodes
// are the second source of truth when the control-plane database lost its
// last transactions (restored from its asynchronous replica):
//
// drop_node_holdings lists, per node, the apps the node reports it may still
// run although the database does not place them there. While any other
// enabled node holds an app, its placed node receives it stopped, so an app
// never runs on two nodes. A node's rows are replaced by each report that
// changes them.
//
// drop_deployment_floors keeps, per app, the highest deployment number a node
// reported holding above the app's own: the next deployment goes above it,
// so a deployment ID never names two contents.
//
// Plain tables: no records API, no SQL reader columns (server.json).
migrate((app) => {
  for (const sql of [
    "CREATE TABLE drop_node_holdings (node TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, nib TEXT NOT NULL, deployment TEXT NOT NULL DEFAULT '', PRIMARY KEY(node, nib))",
    "CREATE INDEX idx_drop_node_holdings_nib ON drop_node_holdings (nib)",
    "CREATE TABLE drop_deployment_floors (app TEXT PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE, seq INTEGER NOT NULL CHECK (seq > 0))",
  ]) {
    app.db().newQuery(sql).execute();
  }
}, () => { throw new Error("Restore the pre-upgrade backup."); });
