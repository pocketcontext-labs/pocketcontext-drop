// Platform credentials (docs/hosting.md#platform-credentials): the control
// plane's SMTP account and Cloudflare DNS token, envelope-encrypted with AWS
// KMS. A private table, not a collection: no records API, realtime, SQL
// reader or MCP access, and only Drop's Go code reads it. It holds the
// AES-256-GCM ciphertext, the KMS-wrapped data key, the key ARN and the
// encryption context, never a plaintext value. The name list lives in Go
// (dropapi.PlatformCredentialNames) so a new credential needs no migration.
migrate((app) => {
  app.db().newQuery(`CREATE TABLE drop_platform_credentials (
    name TEXT PRIMARY KEY NOT NULL CHECK (name GLOB '[a-z]*' AND length(name) <= 32),
    ciphertext BLOB NOT NULL CHECK (length(ciphertext) BETWEEN 29 AND 40000),
    wrapped_key BLOB NOT NULL CHECK (length(wrapped_key) BETWEEN 1 AND 4096),
    key_arn TEXT NOT NULL CHECK (length(key_arn) BETWEEN 1 AND 2048),
    encryption_context TEXT NOT NULL CHECK (json_valid(encryption_context)),
    version INTEGER NOT NULL CHECK (version >= 1),
    length INTEGER NOT NULL CHECK (length >= 1),
    set_by TEXT NOT NULL DEFAULT '',
    updated TEXT NOT NULL
  )`).execute();
}, () => {
  throw new Error("Rollback requires restoring the database backup.");
});
