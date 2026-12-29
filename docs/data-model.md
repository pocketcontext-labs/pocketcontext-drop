# Data model

Drop stores accounts with roles (`users`), `invites`, `apps`, the names of their secrets (`app_secret_names`; values live only in SSM), their `releases` (the executables live in S3), one-time `upload_links`, `events` and the private idempotency keys of its operations (`op_keys`). Drop runs exclusively in hosted multi-account mode (the owner and the people an admin invited; see [Hosting](hosting.md)); users see and change only their own apps, and admins read non-private app metadata across accounts. Every request must prove which account it is. All migrations live in native Go (`internal/dropmigrations/`); all rules and hooks are enforced by PocketBase collection rules and Go hooks/operations in `internal/appconfig` and `internal/dropserver` (no PocketBase JSVM / goja runtime). All public PocketBase collection record routes (`/api/collections/*/records`) are closed on the hosted origin; clients interact exclusively through `POST /api/drop/op`, `GET /api/drop/me`, release uploads, and node agent routes. See [Operations](ops.md).

`1820000200_apps.js` replaced the unreleased placeholder `1810000100_apps.js` (an owner, a name and a slug) before any database had shipped. Migration `1820001300_secret_cleanup.js` adds the private SQLite table `drop_secret_deletions` for outstanding SSM deletions and removes the shared object store’s deduplication flag from historical upload events. The queue holds parameter names only, and Drop exposes it through neither the collection API nor the SQL reader. Back up the project before upgrading. To roll back, restore the pre-upgrade backup and account for external parameter changes made since the backup.

Migration `1820001700_usage.js` (0.3.0) adds S3 usage metering: the collections `app_usage_hourly` and `app_usage_daily` ([Usage](#usage)), the apps fields `usage_limits` and `replica_sync_seconds`, and three private SQLite tables of the collector (`drop_usage_log_objects`, `drop_usage_state`, `drop_usage_alerts`). Existing apps keep the default limits and no sync interval (their Crew guest keeps its own default). Back up the project before upgrading; rolling back needs the backup.

Migration `1820001400_app_http_port.js` lowers the minimum guest HTTP port to 1. It preserves existing app settings and deployment numbers. Back up the control database before upgrading so it can be restored if you roll back to 0.1.0.

## The account

- `users` is PocketBase's built-in auth collection, configured by `pb_migrations/1810000000_users.js` (password sign-in by email locally, 7-day tokens, no OAuth2, OTP or MFA) and `1820000000_drop_users.js`, which adds Drop's fields and rules:

  | Field | Type | Rules |
  | --- | --- | --- |
  | `role` | select `user`, `builder` or `admin` | required; set at creation (below), changed only by `user.set` |
  | `app_quota` | number 0-100 | legacy app count (default 3), retained for API compatibility |
  | `suspended` | bool | changed by `user.set`; a suspended account cannot sign in or renew a session |
  | `invited_by` | relation to `users` | the admin whose invite created the account |

  The list rule and every create, update, delete and manage rule are closed; an account may view only its own record (`@request.auth.collectionName = 'users' && @request.auth.suspended = false && id = @request.auth.id`), and users records are never a public route of the hosted origin. Admins list accounts with the `user.list` operation. The auth rule is `suspended = false`. The SQL reader never exposes the collection.
- **Hosted** (`serve --hosted`, `Policy.Accounts` = `AccountsMulti`): core switches the collection to email sign-in (one-time codes and links, password sign-in off, 30-day sessions) and creates accounts itself: the owner (`DROP_OWNER_EMAIL`) on `--hosted-init`, and any other address only when `Hooks.AllowSignIn` admits it. Drop is invite-only: `AllowSignIn` (`internal/dropserver/accounts.go`) admits an address only with an open (unused, unrevoked) and unexpired invite. Core prunes accounts that never signed in (unverified) after 15 minutes. `Runtime.IsOwner` tells the owner apart.
- **Account creation** (`OnRecordCreate("users")`, model level, so it covers core's creation and every other save): the owner's address (captured from the hosted configuration before anything is created) and, locally, the local account get `role = admin`; any other address needs an open invite, else the save is refused (defence in depth behind `AllowSignIn`), and takes the invite's `role` and `app_quota`, with `invited_by`. Every account gets `emailVisibility = true` and `suspended = false`, and the invite is marked used (`used_at`, `used_by`). When core prunes an account that never signed in, its invite opens again (unless the address has a newer open invite), so the person can still sign in before it expires. At every start the owner is made an admin again.
- `internal/appconfig/hooks.go` (native Go hooks) accepts more than one account (core decides which exist), lets core delete an account that never signed in but refuses to delete one that has (on every path: REST, superuser, internal saves; suspend it instead), turns an invalid bearer token into an explicit 401 instead of an anonymous request on every route, and delivers realtime messages only to authenticated clients.

## Invites

`pb_migrations/1820000100_invites.js` creates `invites`, written only by the `invite.*` operations and the account hooks:

| Field | Type | Rules |
| --- | --- | --- |
| `email`, `email_lower` | text, at most 254 | the canonical (trimmed, lower-cased ASCII) address |
| `role` | select `user`, `builder` or `admin` | the role the account gets |
| `app_quota` | number 0-100 | legacy app-count metadata |
| `invited_by` | relation to `users` | required: the admin who invited |
| `expires_at` | date | required: 1-30 days after creation (default 7) |
| `used_at`, `used_by` | date, relation to `users` | set when the account is created |
| `revoked_at` | date | set by `invite.revoke`, or when an expired invite is replaced |
| `created`, `updated` | autodate | |

A partial unique index allows one open invite per address (`email_lower` where `used_at` and `revoked_at` are empty); used and revoked invites stay as history. List and view rules: admins only (`@request.auth.collectionName = 'users' && @request.auth.suspended = false && @request.auth.role = 'admin'`); writes closed.

## Events

`pb_migrations/1820000900_events.js` creates `events`, one row per change made through an operation (and, later, the agent routes): `actor` (relation to `users`), `app` (relation to `apps`), `subject_user` (relation to `users`), `action` (the operation, such as `invite.create`), `detail` (JSON, at most 8 KiB, never a secret value) and `created`. Indexes on `(app, created)` and `(created)`. List and view rules: admins see every event, and an account the events of its own apps (`app.owner = @request.auth.id`); writes closed. `1820001000_nodes.js` adds `actor_node` (relation to `nodes`): the node behind an event of the agent routes (`app.phase`), whose `actor` is empty.

## Idempotency keys

`pb_migrations/1820000950_op_keys.js` creates `op_keys`, private to the server (every rule closed, never a public route or an SQL table): `key_hash` and `input_hash` (SHA-256, hidden), `op`, `result` (hidden JSON, empty for results shown only once), `stored` and `created`. A unique index on `key_hash`. Rows expire after 24 hours and are pruned hourly; see [Operations](ops.md#idempotency-keys).

## Apps

`pb_migrations/1820000200_apps.js` creates `apps`, written only by the `app.*` and `secret.*` operations (`internal/dropserver/ops_apps.go`, `ops_secrets.go`):

| Field | Type | Rules |
| --- | --- | --- |
| `owner` | relation to `users` | required; the account that created the app; never changes |
| `crew_owner_email` | text, at most 254 | Verified hosted account email copied when creating a Crew app. Empty on ordinary apps. Its value fixes the app kind and the Crew owner through moves, redeployments and restores. |
| `sign_in_email_enabled` | bool | Enables managed delivery for a Crew app. Set at creation and editable through `app.set`. |
| `name` | text, at most 80 | required |
| `slug` | text | required, `^[a-z][a-z0-9-]{1,30}[a-z0-9]$`, unique across all accounts, not a reserved name; immutable |
| `nib_app_id` | text | `d-<record id>`: nibrunner's app id; unique, immutable |
| `volume_id` | text | `d-<record id>-vol`; immutable |
| `hostname` | text | `<slug>.<DROP_APP_DOMAIN>` at creation, empty when the server has no app domain |
| `desired_state` | select `running`, `on-request`, `stopped` | required |
| `start_state` | select `running`, `on-request` | required: the state `app.start` returns to (the last non-stopped state) |
| `idle_timeout_ms` | number 60000-86400000 | required (default 300000); the sleep timeout of an on-request app |
| `vcpu` | number 1-2 | required (default 1) |
| `memory_mib` | number 128-4096 | required (default 512) |
| `disk_mib` | number 256-16384 | required (default 1024); fixed once placed (`first_placed_at`) |
| `hook_port` | integer 0–65535 | 0 disables hooks. A nonzero value must differ from the HTTP port. |
| `crew_enrollment` | select | New Crew apps start `fresh`; the owner can finish enrollment to transition to `established`. Empty on ordinary and pre-upgrade apps. |
| `http_port` | integer 1-65535 | required (default 8080) |
| `executable_name` | text | required, `^[a-z][a-z0-9-]{0,31}$` (default `server`): the file `/app/<name>` |
| `args` | json, at most 4 KiB | a list of strings |
| `env` | json, at most 32 KiB | plain environment variables (never secrets) |
| `health_kind`, `health_path` | select `tcp`, `http`; text | required kind; a path only for `http` |
| `deployment_seq` | number 1-999999999 | required: the deployment number, bumped when the instance configuration changes ([Operations](ops.md#deployments)) |
| `current_release` | relation to `releases` | the release the app runs, set by `release.deploy` or an upload link with `activate` (added by `1820000300_releases.js`); empty before the first deploy |
| `deleting` | bool | confirmed permanent removal pending cleanup; hidden from app lists and lookups |
| `archived`, `archived_at` | bool, date | set by `app.archive`, cleared by `app.restore` |
| `first_placed_at` | date | set by the first `placement.set` (added by `1820001100_placements.js`): from then on the disk cannot change |
| `usage_limits` | json, at most 1 KiB | an admin's overrides of the app's monthly soft limits, `{requests_a, requests_b, bytes_out, stored_bytes}` (zero or absent keeps the default); written by `usage.set_limits` (added by `1820001700_usage.js`) |
| `replica_sync_seconds` | number 0-300 | a Crew app's Litestream sync interval, handed to the guest as `DROP_REPLICA_SYNC_INTERVAL`; new Crew apps get 1, 0 leaves the guest's default; written by `app.set` (`replica_sync_interval`) |
| `created`, `updated` | autodate | |

Unique indexes on `slug` and `nib_app_id`, and an index on `(owner, created)`. List and view rules: `deleting = false && @request.auth.collectionName = 'users' && @request.auth.suspended = false && (@request.auth.role = 'admin' || owner = @request.auth.id)`; create, update and delete are closed (superusers only). The value rules are `internal/appspec`, shared with the node's renderer; the migration repeats the ranges and patterns as a second check. The retained volumes of all apps together must fit the account’s 10 GiB allowance. Hosted admins cannot create or restore apps.

## App secret names

`pb_migrations/1820000400_app_secret_names.js` creates `app_secret_names`, one row per secret: `app` (relation to `apps`), `name` (`^[A-Z][A-Z0-9_]{0,63}$`), `ssm_version` (the SSM parameter version the app uses), `length` (of the value, 1-4096), `set_via` (`ui` or `mcp`), `updated_by` (relation to `users`), `created`, `updated`. **No value field**: values live only in SSM at `<prefix>/apps/<record id>/<NAME>` ([AWS](aws.md)). A unique index on `(app, name)`. List and view rules: admins, and the app's owner (`app.owner = @request.auth.id`); writes closed. The records are not a public route of the hosted origin: the reader reads them with the `secret.list` and `app.get` operations.

## Platform credentials

`pb_migrations/1820002900_platform_credentials.js` creates the private table `drop_platform_credentials` (not a collection, so no records API, realtime or rule; not in `server.json`, so no SQL read or MCP). One row per credential named in `dropapi.PlatformCredentialNames` (`smtp`, `dns`; adding a name needs no migration): `name`, `ciphertext` (AES-256-GCM nonce, sealed JSON value and tag), `wrapped_key` (the value's own data key as KMS `GenerateDataKey` returned it, encrypted), `key_arn`, `encryption_context` (JSON `{"drop:purpose": "platform-credential", "drop:credential": NAME, "drop:domain": HOST}`), `version` (1, 2, … per name; also in the GCM authenticated data), `length` (of the plaintext JSON), `set_by` (the admin's account id) and `updated`. **No plaintext column**: only Drop's Go code reads the table, decrypts with KMS `Decrypt` and keeps the value in memory ([Hosting](hosting.md#platform-credentials)). The operations are `platform_credential.*` ([Operations](ops.md#platform-credentials)).

## Releases

`pb_migrations/1820000300_releases.js` creates `releases`, one row per app and executable, written only by the upload route (`internal/dropserver/upload.go`): `app` (relation to `apps`, required), `sha256` (64 lower-case hex characters), `size_bytes` (1 to 90 MiB), `s3_key` (`releases/<sha256>`, where the bytes live in the release store; [AWS](aws.md)), `note` (at most 500 characters), `created_by` (relation to `users`: the account that asked for the upload link) and `created`. There is no PocketBase file field: PocketBase's storage uses its own key layout, and Drop stores by content itself. A unique index on `(app, sha256)` (the same bytes uploaded again reuse the row; another app's row with the same digest shares the stored object) and an index on `(app, created)`. List and view rules as `app_secret_names` (admins, and the app's owner); writes closed. The records are not a public route of the hosted origin: the reader and the CLI read them with `release.list`. It also adds `apps.current_release`.

Migration `1820002580_archive_provenance.js` adds optional `archive_sha256`, `executable_sha256`, and `executable_path` fields to releases. The reader records the source archive digest and selected member in the packaged release, and the upload handler reads that metadata. The server computes the complete upload’s `sha256` for storage and admission.

What the node needs to run a release (M7 and M9) is `sha256`, `s3_key` and `size_bytes` of the app's `current_release`: the desired-state route fills `render.Release{SHA256, S3Key, SizeBytes}` from them, and the agent downloads `s3_key` and refuses bytes whose size or digest differ. An app without a current release is not rendered.

### Catalog submissions

`drop_source_submissions` records submitted GitHub commit URLs and the submitting account. The admin queue is private. Each official upload link is bound to its admin, reviewed URL, product and version. The checked release records the commit, builder and executable digest. Previous binary submissions and receipts are historical.

## Nodes

`pb_migrations/1820001000_nodes.js` creates `nodes`, an **auth** collection (never `users`): the hosts that run apps, one agent each ([Agent API](agent-api.md)). Fields: `name` (`^[a-z][a-z0-9-]{1,30}$`, unique: the password identity field), `host_id` (nibrunner's `hostId`), `ec2_instance_id`, `private_ip`, `state` (`active`, `draining`, `disabled`), `desired_seq` (bumped when the node's desired document changes) and `desired_hash` (that document's content hash), and from the agent's reports `capacity`, `allocatable`, `versions` (JSON, at most 2 KiB each), `host_state`, `agent_version`, `accepted_revision`, `last_heartbeat`, `last_report_at`, and `tunnel_id` (the node's Cloudflare Tunnel, since 0.11.0; the legacy `pool` field was removed by `1820003800_remove_node_pool.js`), plus `created`, `updated` and PocketBase's auth fields (`password` at least 32 characters, `tokenKey`; `email` optional and unused). Auth: password only (identity `name`), no OTP, OAuth2 or MFA, tokens for 3600 s, auth rule `state != 'disabled'`. List rule: admins; view rule: admins, and an active/draining node its own record (`@request.auth.collectionName = 'nodes' && @request.auth.state != 'disabled' && id = @request.auth.id`, which also governs the realtime subscription `nodes/<id>`); create, update, delete and manage closed. Not a public record route and not an SQL table. Heartbeat fields and steady-state guest memory samples are written at most every five minutes in steady state. `1820002720_node_memory.js`, `1820003070_cpu_weight_and_billing.js`, and `1820003080_hardening_and_indexes.js` maintain the private `drop_node_memory` table (`node`, `at`, `used_mib`, `committed_mib`, `running_vms`) holding 24-hour node guest memory samples; `1820003070` also updates `drop_credit_executions` triggers so `private_tiered` 1×–8× apps bill by tier units (`memory_mib / 256`), and `1820003080` bills imported backups (`uploading`→`ready`), adds scale indexes, and hardens `nodes`/`placements` rules against disabled nodes.

## Placements

`pb_migrations/1820001100_placements.js` creates `placements`, which node runs an app: `app` (unique: one node per app in v0), `node`, `generation` (up by one per move), `created_by`, `created`, `updated`. List and view: admins, and a node its own placements; writes closed (`placement.set`, `placement.clear`). It also adds `apps.first_placed_at`. `pb_migrations/1820002860_fenced_moves.js` adds the move state ([Hosting](hosting.md#moves)), all hidden (never returned by the records API, to admins or nodes): `moving_to` (the target node while a move is under way, else empty; `node` stays the source until the move commits), `move_seq` (the placement's move attempts, up by one per move and never reused, so a fence for an earlier attempt never matches) and `move_deadline` (when the move aborts without the source's fence). Not SQL columns.

`pb_migrations/1820002880_resume.js` adds two plain tables for the [reconciliation with the nodes](hosting.md#resume-after-failover) (no records API, not SQL tables): `drop_node_holdings` (`node`, `nib`, `deployment`; primary key `(node, nib)`, deleted with the node), the apps a node reports it may still run although they are not placed on it, and `drop_deployment_floors` (`app` primary key, deleted with the app, `seq`), the highest deployment number a node reported for an app above the app's own. `placement.adopted` events (`actor_node` the adopting node; detail `from`, `to`, `node`, `moving_to`, `generation`, `move_seq`) record a placement taken over from a node's report; `node.desired_seq_resumed` events (no app, admins only; detail `node`, `reported`, `previous`, `desired_seq`) a desired_seq set above a node's report.

## Node reports

`pb_migrations/1820001200_node_reports.js` creates `node_reports`, the last phase each node reported for each app placed on it: `node`, `app`, `nib_app_id` (unique with `node`), `deployment_id`, `phase` (`pending`, `staging`, `staging_failed`, `secret_failed`, `deploying`, `starting`, `running`, `sleeping`, `unhealthy`, `stopped`, `failed`, `unknown`), `message` (at most 2000), `restart_count`, `last_exit_code` with `has_exit_code`, `converged_at`, optional `last_hook` (event, outcome, time and duration), `observed_at` (when the phase was first reported). A row is rewritten only when something in it changes. `pb_migrations/1820001900_host_usage.js` adds the host services usage: `host_usage_deployment`, `host_usage_seq` and `host_usage` (the last counters taken), `host_usage_total` (the running sum of their differences) and `host_usage_at`. List and view: admins, and the app's owner; writes closed. The `status` operation reads it.

Migration `1820002590_private_setup.js` adds the hidden `first_run` field. Like the hidden `log_tail`, it belongs to one app and reported deployment. The owner’s status can return the short-lived installer token or pairing code. SQL reads, record responses and phase events omit it.

## Usage

`pb_migrations/1820001700_usage.js` creates two collections written only by the usage collector (`internal/dropserver/usage.go`, [Hosting](hosting.md#usage-metering)). List and view rules as `node_reports` (admins, and the app's owner); writes closed. Neither is a public record route: the reader and MCP read them with `usage.get`.

- `app_usage_hourly`, one row per app, UTC hour and source: `app`, `hour` (`2026-11-25T14:00:00Z`), `source` (`s3log`), `class_a` (PUT, COPY, POST, LIST and the multipart create, part and complete requests), `class_b` (GET, HEAD and every other request), `deletes`, `bytes_in` (the object size of successful uploads), `bytes_out` (bytes sent), `status_4xx`, `status_5xx`, `denied` (requests S3 refused with 401 or 403: counted only here and in `status_4xx`, never in the classes, bytes or limits, because the key alone does not prove who sent them), `created`, `updated`. A unique index on `(app, hour, source)`.
- `app_usage_daily`, one row per app and inventory day: `app`, `day` (`YYYY-MM-DD`), `current_bytes`, `noncurrent_bytes`, `objects` (current versions that are not delete markers), `versions` (all versions that are not delete markers), `created`, `updated`. A unique index on `(app, day)`; a report replaces its day's rows.

The private tables (no collection API, no SQL reader): `drop_usage_log_objects` (the access-log objects already counted, with when and how many lines; the collector's cursor, pruned after 10 days), `drop_usage_state` (the last inventory manifest read) and `drop_usage_alerts` (one row per app, month, limit and level already raised). They hold object keys, counts and app ids only: never a requester, address or request id from a log. Migration `1820003190_app_memory.js` adds two private SQLite tables for per-app cgroup v2 memory telemetry: `drop_app_memory_cursors` (one cursor row per app tracking the last accepted monotonic deployment counters) and `drop_app_memory_hourly` (14-day hourly rollups keyed by `(app, tier_mib, hour)` holding working-set peak, limit, OOM/thrash kill counts, major page faults, and active sample seconds). Steady-state updates flush to SQLite at most every five minutes (or immediately on OOM/thrash or a significant peak jump). Neither table is exposed through collection routes or SQL reads; `app.get`, `app.status` and `usage.get` return the computed summary and rightsizing recommendation only to `builder` and `admin` roles (never to `user` accounts).

## Upload links

`pb_migrations/1820000500_upload_links.js` creates `upload_links`, private to the server (every rule closed, never a public route or an SQL table): `app` (relation to `apps`), `token_hash` (the SHA-256 of the 32-character token, hidden; the token itself is shown once and never stored), `created_by` (relation to `users`), `note`, `activate` (deploy on upload), `expires_at` (15 minutes after creation), `used_at` and `release` (set by the one successful upload) and `created`. A unique index on `token_hash` and an index on `expires_at`. Unused links are deleted a day after they expire (hourly); used links stay with their release. See [Operations](ops.md#releases).

## SQL reads

`server.json` lists the SQL-readable tables and columns:

| Table | Columns |
| --- | --- |
| `apps` | `id`, `owner`, `name`, `slug`, `nib_app_id`, `hostname`, `desired_state`, `idle_timeout_ms`, `vcpu`, `memory_mib`, `disk_mib`, `http_port`, `hook_port`, `executable_name`, `health_kind`, `health_path`, `deployment_seq`, `current_release`, `archived`, `archived_at`, `created`, `updated` (not `env` or `args`) |
| `app_secret_names` | `id`, `app`, `name`, `ssm_version`, `length`, `set_via`, `updated_by`, `created`, `updated` |
| `releases` | `id`, `app`, `sha256`, `size_bytes`, `s3_key`, `note`, `created_by`, `created` |
| `events` | `id`, `actor`, `actor_node`, `app`, `subject_user`, `action`, `detail`, `created` |
| `placements` | `id`, `app`, `node`, `generation`, `created_by`, `created`, `updated` |
| `node_reports` | `id`, `node`, `app`, `nib_app_id`, `deployment_id`, `phase`, `message`, `restart_count`, `last_exit_code`, `has_exit_code`, `converged_at`, `observed_at` |
| `app_usage_hourly` | `id`, `app`, `hour`, `source`, `class_a`, `class_b`, `deletes`, `bytes_in`, `bytes_out`, `status_4xx`, `status_5xx`, `denied`, `created`, `updated` |
| `app_usage_daily` | `id`, `app`, `day`, `current_bytes`, `noncurrent_bytes`, `objects`, `versions`, `created`, `updated` |

`POST /api/context/query {"sql": "SELECT ..."}` (`drop sql`) runs one read-only `SELECT` and returns `{columns, rows, truncated}`; `GET /api/context/schema` (`drop schema`) lists the readable tables, columns and search indexes with `"permissionModel": "shared"`. Both require a `users` token. The vendored SQL reader (`internal/pocketcontext/sqlread`) reads the live working database through read-only connections and authorizes every statement with an SQLite authorizer: only listed columns of listed tables, an allowlist of functions, no writes, `PRAGMA`, `ATTACH`, `sqlite_schema`, `dbstat`, `pragma_*` table-valued functions, FTS shadow tables or auth collections. Results are bounded (`maxRows` 500, `maxBytes` 1 MiB, `timeoutMs` 2000); `truncated` says a limit was hit. The column allowlist is the only read restriction and SQL reads whole tables, whoever owns the rows, so these reads stay on the loopback server (the owner's local key) and are never public routes; list only what the owner may read and never secrets.

## Search

`server.json` defines one search index:

```json
"apps": {"collection": "apps", "columns": ["name", "slug"], "snippetColumn": "name"}
```

`POST /api/context/search {"index": "apps", "query": "...", "limit": N, "offset": N, "expectedGeneration": "..."}` (`drop search`) ranks apps with SQLite FTS5 (bm25) over `name` and `slug` and returns hits with `id`, `score` and an `excerpt` of `name`, plus `generation` and `hasMore`. The index is a built index (no `table`): each request reads the indexed columns with fixed SQL in one read transaction of the live database, then searches an in-memory FTS5 index cached by a fingerprint of exactly those rows (`maxIndexBytes` and `cacheBytes` bound it). There is no FTS table in the database and nothing to maintain in migrations or hooks. Every column an index reads must be listed under `tables`. Queries take 1-16 terms, each matched as a whole word, all required, at most 4096 bytes; `limit` is 1-100 and `offset` at most 10,000. The `generation` is that fingerprint: a continuation passes it as `expectedGeneration`, and HTTP 409 (CLI exit 4) means the apps changed, so the client restarts at offset 0. The CLI reads the full records of the hits through SQL.

A built index may also restrict its rows with `"where"`, a predicate over the collection's SQL-readable columns such as `"archived = 0"` (no parameters, comments or quoted identifiers), and may be scoped by a `scope` record whose JSON object values list member IDs, with `"members": "all"` (every member must exist) or `"visible"` (members filtered out by `where` are skipped). Drop uses neither.

## Reader

The reader (`ui/`) asks the server how people sign in (`GET /api/bundle/auth-mode`). On the hosted origin it signs in by email (`ui/src/Login.tsx`, from Crew: the address, then the six-digit code from the email, or the email's link at `#/login`, which asks to confirm); locally it uses the password, a single-use link from `open` or a one-time code from `login-code` (`ui/src/SignIn.tsx`). Hash routes (`ui/src/routes.ts`): `#/apps` (the default) lists the account's apps newest first with its quota (`app.list`; including previously archived apps); `#/apps/new` creates one (name, slug and settings); `#/apps/<id>` is an app's page with the tabs Overview (state, hostname, deployment; Start, Stop, permanent deletion, and Restore for previously archived apps), Settings (`#/apps/<id>/settings`: only changed fields are sent, and a new deployment is reported) and Env & secrets (`#/apps/<id>/env`: plain variables, and write-only secrets in a password field that is cleared after saving, with secrets set through MCP marked and Replace); another account's app shows Not found; `#/admin/users` (admins only; anyone else sees Not found) invites people (showing the sign-in link with Copy), lists and revokes invites and changes accounts’ role and suspension through Drop's operations (`ui/src/dropApi.ts`); `#/connect` shows the MCP address and the account's connected apps with Disconnect; `#/invite?email=…` (an invite's sign-in URL) opens the email sign-in with the address filled in; `#/signin?next=/oauth/authorize?…` is where the OAuth consent page sends a browser to sign in and come back. The reader asks `/api/drop/me` for the account's role to show the Users link. Realtime app changes and deletion events refresh the list and the app page. All app reads and writes go through Drop's operations (`ui/src/dropApi.ts`). The header shows a hosted account's email, never the local account's address. It stores its session in `localStorage` under `drop.reader.auth`.

## Hosted origin

The hosted origin answers only the allowlist in `internal/droppolicy/routes.go` (golden table `internal/droppolicy/testdata/public_routes.json`, test `internal/droppolicy/routes_test.go`) plus the routes core adds; see [Hosting](hosting.md). All `/api/collections/*/records` endpoints stay off the hosted allowlist; clients interact through `POST /api/drop/op`, `GET /api/drop/me`, and `/api/realtime` (where collection rules enforce per-account and private-app isolation). Record writes, `users` records, `op_keys`, SQL/search reads, and all local administration are closed. The frozen loopback route table `tests/testdata/public_routes.json` (`tests/public_routes.py`) is separate and unaffected.

## Databases from other releases

`pocketcontext-core` (`appserver/legacy.go`, `CheckDatabase`) reads the working copy before PocketBase opens it and refuses the database when its `_migrations` table records a `pb_migrations/*.js` file this binary does not embed: a database of a newer release or of another product (including the template Drop was derived from, whose collection is not `apps`). Drop has no earlier schemas (`Policy.Legacy` is empty). The file is left unchanged and the error says so. Never edit, rename or delete a migration that has shipped; add a new one.

## Adding a collection

To add a collection:

1. **Migration.** Register a new native Go migration in `internal/dropmigrations/` with a timestamped name above the existing ones. Drop's own collections close every write rule (`null`) and change records only through operations ([Operations](ops.md), "Adding an operation"). Never edit a migration that has shipped; add a new one. Give every rule `signedIn` (`@request.auth.id != '' && @request.auth.collectionName = 'users'`) narrowed to the requester's own records (an owner field), or `null` where clients must not act; never an empty rule, which would admit anonymous requests, and never a rule that lets one account read another's records. Add indexes for the reads you expect.
2. **Hooks.** Implement server hooks in native Go under `internal/dropserver/` (PocketBase JSVM / goja is completely removed and forbidden by `internal/appconfig/hooks_test.go`). Set server-managed fields on create and refuse changes to immutable fields on every update path.
3. **SQL exposure.** List the readable columns in `server.json` `tables`, never secrets or auth collections. The list is the whole read policy of SQL: there are no per-requester filters, which is why SQL stays local.
4. **Search.** For full-text search add an index under `search.indexes` with the collection, its text `columns` and a `snippetColumn` (and `where` to leave rows out); every column must also be listed under `tables`. Excerpts come only from the `snippetColumn`, so a match in another column is ranked but its words may not appear in the excerpt. Never list auth or system collections.
5. **Client.** Add commands in `internal/client` (writes through operations with `c.Op`, local reads through `c.Rows`/`c.Query` and `/api/context/search`), with entries in `commandHelp` (`help.go`), the overview (`usage.go`) and the argument spec in `commands.go`; `help_test.go` checks they agree and pins each data command's output keys, so update its expected strings too. `--url` and `--db` are global flags accepted anywhere on the line (`commands.go`), so a record field with one of those names (a bookmark's url) must be positional or use another flag name.
6. **Hosted routes.** A collection whose records the reader reads on the hosted origin goes into `readableCollections` in `internal/droppolicy/routes.go`; regenerate the golden table with `go test ./internal/droppolicy -run TestPublicRouteTable -update-routes` and review the diff.
7. **Reader, skill and tests.** Show the collection in `ui/src`, document the commands in `skills/drop`, and cover the rules (anonymous and invalid-token requests are refused, the account reads and writes), the SQL policy (unlisted columns and writes are refused) and search in `tests/e2e.py`, in `internal/appconfig/sqlite_test.go` if the table needs SQLite features, and in the browser tests.

Then run `make ui build test names identity e2e`.

## Catalog and inspected releases

Migration `1820002000_beta.js` adds the private tables `drop_beta_catalog` (digest and current approval, managed by `catalog.approve`/`catalog.revoke`) and `drop_beta_probes` (digest and probe contract primary key, state, short-lived attempt and expiry, validated manifest). They are absent from the PocketBase collection API and realtime. Approval and inspection are checked independently on each deployment.

Migration `1820002970_catalog_cleanup.js` renames the node placement pool value `"beta"` to `"shared"` (`nodes.pool` values: `["shared", "owner"]`) and drops the retired tables `drop_official_config`, `drop_manifest_uploads` and `drop_legacy_catalog_releases`.

Migration `1820002870_node_probe_jobs.js` adds the private table `drop_probe_jobs`: one row per manifest probe handed to a node (job id, node, plaintext digest and size, the probe object's key, the job's own encryption key, state, manifest, message). A row lives only while one server request waits for the node's answer; that request deletes it, and every server start deletes all rows. It is absent from the SQL reader, PocketBase collection API and realtime; the node sees its own jobs only in its desired document ([agent API](agent-api.md#manifest-probes)).

Hosted restore clears all Beta approvals and pending probe leases and stops restored Beta apps. Reconcile the approved release catalog against current trusted release digests before reapproving and resuming any affected app.

Migration `1820002100_beta_terms.js` adds three private fields to `users`. `beta_terms_pending` identifies an invited Beta account awaiting first activation. The first successful email-code or email-link sign-in with explicit acceptance sets `beta_terms_version` and `beta_terms_accepted_at` and clears the pending marker. The credentials must be valid before a receipt is written. The timestamp and version stay out of the reader and SQL views. Privacy is a notice and has no acceptance flag.

The waitlist uses private SQL tables outside the collection API. `drop_waitlist` holds the canonical address, accepted waitlist terms, challenge generation and attempt count, verification timestamp and associated invitation. `drop_waitlist_key` supplies the project-specific HMAC key for mailbox proofs. `drop_waitlist_mail` tracks challenge, welcome and account-restored delivery jobs, leases, attempts and delivery status. `drop_waitlist_settings` (migration `1820003110_waitlist_settings.js`, singleton row `id=1`) stores `enabled` (`1` = invite-only waitlist, default; `0` = open email sign-in), read via `waitlist.settings` / `user.directory` / `X-Drop-Waitlist-Enabled` and updated via `waitlist.configure`. Email bodies and six-digit codes are generated when sending. Admin list operations expose only verified entries. Withdrawal removes the entry and its delivery jobs.

## Private Beta accounting

Migration `1820002400_credits.js` creates private SQLite tables, migration `1820003020_simple_credits.js` simplifies them to a single central-metering model with negative balances allowed down to `drop_credit_settings.overdraft_limit` (lowered to 50 credits by `1820003100_default_overdraft_50.js`), migration `1820003120_app_limits.js` adds AWS-style soft app-creation limit defaults (`default_unfunded_app_limit = 2`, `default_funded_app_limit = 10`) to `drop_credit_settings` and personal per-account copies (`unfunded_app_limit`, `funded_app_limit`) to `drop_credit_accounts` (seeded automatically on account creation by `drop_credit_create` and individually editable via `user.set`), migration `1820003030_s3_billing.js` adds daily S3 + egress billing (`drop_s3_billing`) and the persistent `drop_credit_accounts.blocked` latch, and migration `1820003150_credit_native_pricing.js` moves all metered resource tariffs (compute, S3 requests/egress/storage, backup storage, and prepaid daily custom domains) to native microcredit columns on `drop_credit_settings`, `drop_credit_executions`, `drop_backup_meter`, and `drop_custom_domains` while removing legacy fiat/FX metering columns (`markup_ppm`, `eur_per_usd_ppm`, `custom_domain_monthly_euro_cents`, `price_euro_cents`, `provider_cost_euro_cents`, and `drop_custom_domain_carry`). `euro_micros_per_credit` remains strictly for EUR checkout and statutory refund conversion on Polar orders. Migration `1820003040_polar_billing.js` and `1820003050_german_b2c_billing.js` add the private append-only `credit_transactions` journal (recording Polar `order.paid` and `order.refunded` events in integer euro cents with a `UNIQUE` constraint on `external_event_id` linked 1:1 to `drop_credit_ledger.source`, a `disputed` flag when a refund drives a balance to `<= 0`, and `expires_at` set to the German statutory 3-year end-of-calendar-year rule under § 195 / § 199 Abs. 1 BGB), `drop_polar_checkouts` (recording checkout sessions initiated via `billing.checkout`), `drop_billing_withdrawals` (recording § 356a BGB statutory withdrawal requests and email confirmation receipts), and `drop_credit_lots` / `drop_credit_lot_cursor` (tracking FIFO consumption and statutory expiration of purchased credit packs, writing immutable `kind='expiry'` debits when unused purchased credits expire). No raw accounting table is exposed over the record, SQL, or realtime API. New customer accounts receive a wallet through `drop_credit_create`. Each insertion into the append-only `drop_credit_ledger` atomically updates `drop_credit_accounts.balance` and `blocked` (latching `blocked=1` at `<= -overdraft_limit` and clearing `blocked=0` only when `balance > 0`), and triggers reject ledger updates and deletes. Permanent source keys deduplicate purchases, refunds, adjustments, compute debits, daily S3 + egress debits, prepaid daily custom-domain debits, and backup debits. `drop_credit_meter` and `drop_credit_compute_carry` persist per-deployment NibRunner awake-counter baselines and fractional microcredit remainders; `drop_credit_executions` retains each deployment's original compute tier (`units`) and `microcredits_per_unit_hour`; `drop_backup_meter` freezes `microcredits_per_gib_month` per ready archive; `drop_custom_domains` freezes `daily_microcredits` per custom hostname (prepaid daily from positive credits only, non-refundable on delete); `drop_credit_holds` distinguishes automatic overdraft stops from owner actions; and `drop_s3_billing` tracks cumulative billed microcredits per `(app, day)` from S3 access logs and daily S3 Inventory (starting from `s3_billing_start_day` in `drop_usage_state` so historical usage is never back-billed). Obsolete offline-grant, daily-export settlement and retention tables are dropped by `1820003020_simple_credits.js`.

### Official app releases

Private tables `drop_official_releases` and `drop_official_uploads` hold the
immutable product/version-to-digest mapping and short-lived hashed admin upload
links. Migration `1820002980_catalog_forward_only.js` drops `drop_upgrade_sources`,
supersedes older active releases per product so each product has at most one
`Current` release (`published > 0 AND archived = 0`, enforced by a partial unique
index), and adds scale indexes for paginated `catalog.apps` and `catalog.releases`
queries. Every published release must migrate forward cleanly from all prior
releases of its product; breaking changes ship as a new catalog product.
Per-app deletion retains every catalog digest. The app's internal
`official_product` column (exposed on the API as `product`) marks a catalog
app, `official_target` (exposed as `target_sha256`) pins its desired binary,
and `official_installed` and `official_version` track the most recent healthy
target confirmed by the node. Hosted restore invalidates outstanding admin
upload links alongside customer links.

Migration `1820004200_catalog_listings.js` adds the private table
`drop_catalog_listings` (keyed by `product`), storing admin-managed runtime
catalog card overrides (`display_name`, `category`, `tagline`, `description`,
`highlights_json`, `docs_url`, `icon`, `badge`, `sort_order`, `create_notice`,
`custom_domain_notice`, `custom_domain_placeholder`, `public_deeplink`,
`updated_at`, `updated_by`) layered on top of each release's `drop.manifest/v1`
defaults (`display_name`, `summary`). Existing environments with published
official products receive a conditional backfill so visual presentation is
preserved across upgrades while fresh/Enterprise instances start clean and can
seed from the `catalog-listings.json` release artifact via
`catalog.listings_import`. Preserved across `--hosted-restore`.

### Custom app release storage

Migration `1820002680_developer_apps.js` adds the app's developer-private
classification, a hidden 256-bit app master and the release's hidden, bounded
inspection manifest. Custom apps use their public hostname for direct HTTPS access. For older records with an empty hostname, Drop derives the address from the stored slug and configured app domain. Custom slugs stay reserved after deletion. Uploads
use the isolated probe on their own bytes. A declared manifest is validated and
stored on that app release; executables without a manifest use the developer's
declared runtime settings. Placement checks declared ports, resource minima
and required services before installation.

For new custom releases (Drop 0.46.0+), `releases.sha256` and `size_bytes` describe the Linux executable and `s3_key` addresses the plaintext executable at `releases/<sha256>` (matching catalog releases so admins can inspect running artifacts). Legacy custom releases encrypted with per-app AES-256-GCM `privateblob` keys remain read-compatible: when `s3_key != "releases/" + sha256` and `private_release_master` is set, the control plane derives and supplies the content key in the node's authenticated desired document as before.

Migration `1820003200_admin_visibility_and_incidents.js` adds per-app admin kill-switch columns (`admin_suspended`, `admin_suspended_reason`, `admin_suspended_at`, `admin_suspended_by`) to `apps`, restores read-only admin visibility rules across both catalog and custom apps (`apps`, `releases`, `app_secret_names`, `app_usage_hourly`, `app_usage_daily`, `node_reports`, `placements`, `events`; secret values remain strictly write-only in SSM and all collection writes stay closed), and adds `origin` (`'platform' | 'catalog' | 'custom'`) and `owner` (backfilled from `apps` / `drop_app_deletions`) plus index `drop_incidents_origin_owner_status_seen` on `drop_incidents`. Migration `1820003300_app_directory_indexes.js` adds `idx_apps_directory_active` and `idx_apps_directory_owner` on `apps` to keep `app.directory` fast across thousands of users and apps.

Migration `1820003900_builder_role.js` renames the account and invitation `role` select option from `developer` to `builder` (`user`, `builder`, `admin`), migrates existing `users` and `invites` rows in place, and recreates the `drop_credit_create` SQLite trigger for `NEW.role IN ('user','builder')`.

### Migrating existing hosted roles

The exclusive-role migration keeps account IDs. An existing user with Developer access becomes a developer and keeps the same apps, billing history and invitations. Existing admins retain their administrative role. New invitations record the selected role directly.

Before upgrading, inspect a consistent backup for private apps owned by an admin:

```sql
SELECT a.id, a.slug, u.email
FROM apps AS a JOIN users AS u ON u.id = a.owner
WHERE a.developer_private = 1 AND u.role = 'admin';
```

If any rows appear, identify a separate developer account with the owner before proceeding. The migration stops in that case. Keep the previous binary and matching database backup together for rollback.

### Private builds and catalog hostnames

Drop keeps one pending upload link per developer in `drop_private_build_links`. A successful file upload or URL import runs the manifest probe and temporarily retains the inspected executable for that developer. The staging file expires and a server restart clears it. Creating the app binds the inspected digest to its private release and assigns a generated `dev-` hostname.

`drop_official_products` maps each published product to its unique hostname prefix. Crew and Atlas have existing mappings. The administrator assigns a new product’s prefix when publishing its first release. Future catalog instances use that prefix. Publication preserves the hostname and access rules of the developer’s original app.

## App backups and schedules

Migration `1820002810_platform_backups.js` creates three private tables. `drop_backup_policies` holds one next capture time per enrolled app. `drop_backups` records the captured account, app identity, release digest, tier and final archive receipt. Its source ID survives deletion of the app. `drop_backup_jobs` binds each capture or restore to a destination app, placement node and exact deployment. Each app has at most one pending job. The control database holds metadata. Immutable archive bytes are stored under `backups/<owner>/<backup>` in the dedicated backup bucket, transferred directly between node agents and S3 via short-lived presigned URLs.

Migration `1820002990_schedules_and_jobs.js` adds `nodes.job_seq` (for instant PocketBase SSE job wakeups independent of `desired_seq`) and two private tables: `drop_schedules` (unified cron expressions, IANA timezones, JSON parameters, timeouts and next-run timestamps for both `kind='backup'` and `kind='cron'` schedules, backfilled from `drop_backup_policies`) and `drop_cron_jobs` (queued and completed webhook executions). Both tables are absent from the PocketBase collection API, SQL reader and realtime.

Retention marks expired rows before removing all object versions, then removes the metadata. A pending restore holds its archive until completion or timeout. A hosted control-plane restore cancels previously pending backup and cron jobs and disables restored schedules.

Migration `1820002820_backup_billing.js` initializes `drop_backup_meter` when an archive becomes ready. Each meter records the start of retention, the last billed second and the storage rate in effect at capture. `drop_backup_carry` keeps fractional microcredits per owner. A single transaction advances the meter and writes any whole-microcredit debit to `drop_credit_ledger` with kind `backup_storage`. Expiry removes the meter with the archive. The wallet and ledger retain the charge history.

### Daily S3 export evidence

`drop_daily_exports` records the latest independent Storage Lens and CUR revisions, their content hashes, and unattributed egress for a replica bucket and UTC day. `drop_daily_prefix_costs` records uploaded and downloaded bytes, provider storage and Tier 1/2 request costs, attributed egress, and which source included each prefix. Costs use integer USD nanodollars. A single transaction replaces the evidence for a corrected day. Missing prefix data stays distinguishable from an explicit zero.
