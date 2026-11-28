// Manifest probes on the nodes (docs/agent-api.md#manifest-probes): the
// control plane hands each inspection to one capable node through its
// desired document. A row lives only while one server request waits for its
// answer; the server deletes it then, and every row on start. release_key is
// the job's own encryption key of the probe object. Private: only Drop's Go
// code reads it, never a node directly, the records API or the SQL reader.
migrate((app) => {
  app.db().newQuery(`CREATE TABLE drop_probe_jobs (
    id TEXT PRIMARY KEY, node TEXT NOT NULL, digest TEXT NOT NULL,
    size INTEGER NOT NULL, s3_key TEXT NOT NULL, release_key TEXT NOT NULL,
    created_at INTEGER NOT NULL, state TEXT NOT NULL DEFAULT 'pending',
    manifest TEXT NOT NULL DEFAULT '', message TEXT NOT NULL DEFAULT '')`).execute();
  app.db().newQuery("CREATE INDEX idx_drop_probe_jobs_node ON drop_probe_jobs (node)").execute();
}, () => { throw new Error("Restore a database snapshot to roll back."); });
