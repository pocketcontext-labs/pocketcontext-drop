# Operations

The reader, CLI and MCP tool `drop_write` submit account operations through `POST /api/drop/op` ([MCP](mcp.md)). For a mutation, the server rechecks the account and its permissions in the transaction that writes the change and its event. Release uploads and node reports have dedicated write routes. `GET /api/drop/me` answers the `me` operation.

The wire contract (request, result and error shapes, the registry of operation names, roles and input types) is `internal/dropapi`; the framework and the operations are `internal/dropserver` (`ops.go`, `ops_*.go`).

## Request and answer

```http
POST /api/drop/op
Authorization: <users token>
Content-Type: application/json

{"op": "invite.create", "input": {"email": "friend@example.com"}, "idempotency_key": "f3c1-1"}
```

- `op` names a registered operation; `input` is its object (absent or `null` means `{}`); `idempotency_key` is optional. Unknown fields in the body or the input are refused. The body is at most 256 KiB.
- Success is HTTP 200 with `{"result": …}`, plus `"replayed": true` when an idempotency key replayed an earlier result.
- Failure keeps PocketBase's error shape and adds a stable code: `{"status": 409, "code": "invite_exists", "message": "…", "data": {…}}`. `data.field` names the invalid input field when there is one.

| Status | Codes |
| --- | --- |
| 400 | `invalid_request` (the body is not `{op, input, idempotency_key}`), `unknown_op`, `invalid_input`, `invalid_idempotency_key` |
| 401 | `unauthenticated` (no session; an invalid or expired token is refused before Drop sees it) |
| 403 | `forbidden` (another auth collection, such as a node, or an operation outside the account role), `suspended` |
| 404 | `not_found`: also for a record of another account, so existence never leaks |
| 409 | `account_exists`, `invite_exists`, `invite_closed`, `quota_exceeded`, `app_limit_reached`, `slug_taken`, `app_archived`, `app_not_archived`, `deployment_limit`, `idempotency_conflict`, `idempotency_result_unavailable` |
| 413 | `invalid_request` (body too large) |
| 500 | `internal` (details only in the server log, never the input) |
| 502 | `secret_store_failed` (the secret store refused or timed out; nothing changed) |
| 502 | `credential_store_failed` (KMS did not encrypt a platform credential; nothing changed) |
| 502 | `usage_collect_failed` (the log bucket could not be listed; nothing was counted twice) |
| 503 | `usage_unavailable`, `secrets_unavailable`, `releases_unavailable`, `credentials_unavailable`, `backups_unavailable`, `presign_unavailable`, `store_unavailable`, `identity_unavailable`, `billing_unavailable` (optional backing service is not configured on this server) |
| 503 | `replica_unavailable` (the [durability barrier](hosting.md#durability-barrier) could not confirm that the control-plane replica holds the commit; the change is saved, nothing outside Drop happened; retry) |

The upload route has its own answers ([Releases](#releases)).

### Idempotency keys

A key is 1-128 letters, digits, `.`, `_`, `:` or `-`, and belongs to the calling account. The first successful call stores the key with a hash of the operation and its input, and the result. A retry with the same key and input within 24 hours replays that result without acting again (no second change, no second event). The same key with another operation or input answers 409 `idempotency_conflict`. A failed call stores nothing, so the key stays usable. An operation whose result is shown only once (`builder.upload_link`, `builder.build_upload`, `catalog.upload`, whose URL carries a credential, and `node.create` and `node.rotate_secret`, which return a node's password) stores no result: its replay answers 409 `idempotency_result_unavailable`. Read operations ignore keys, and so do `secret.set` and `platform_credential.set` (`Spec.SecretInput`): not even a hash of a secret value is stored, and setting a secret again is safe (a new version). Keys live in the private `op_keys` collection (hashes only; every rule closed) and are pruned hourly.

## Roles

Each hosted account has one role. Users deploy approved catalog releases and manage their own apps. Builders can also upload and deploy compatible custom binaries that implement `--drop-manifest`. Admins manage invitations, accounts, nodes, placement, the official catalog and metering. A person who administers Drop and deploys apps signs in with a separate email address for each responsibility. The owner (`DROP_OWNER_EMAIL`) is always an admin: it gets the role at creation and again at every start. An invited account takes its invite's role.

## Operations

| Operation | Role | Input | Result |
| --- | --- | --- | --- |
| `me` | user | `{}` | `{id, email, role, admin, owner}` |
| `event.list` | user | `{app?, all?, limit?, offset?}` | `{events, has_more}`, newest first |
| `user.list` | admin | `{limit?, offset?}` | `{users, has_more}`, newest first |
| `user.set` | admin | `{user, role?, suspended?, unfunded_app_limit?, funded_app_limit?}` | `{user}` |
| `invite.create` | admin | `{email, role?, expires_days?}` | `{invite, sign_in_url}` |
| `invite.list` | admin | `{state?, limit?, offset?}` | `{invites, has_more}`, newest first |
| `invite.revoke` | admin | `{invite}` | `{invite}` |
| `waitlist.settings` | admin | `{}` | `{enabled}` (true = invite-only waitlist, false = open email sign-in) |
| `waitlist.configure` | admin | `{enabled}` | `{enabled}` (toggles waitlist / open email sign-in) |
| `app.list` | user | `{all?, archived?, include_archived?, limit?, offset?}` | `{apps, has_more, quota}`, newest first |
| `app.directory` | admin | `{search?, category?, status?, product?, node?, owner?, sort?, limit?, offset?}` | `{apps, total, summary}`, high-cardinality paginated fleet directory across catalog and custom apps |
| `app.get` | user | `{app}` | `{app, secrets}` |
| `app.rename` | user | `{app, name}` | `{app}` |
| `identity.authorize` | user | `{client_id, redirect_uri, code_challenge, nonce}` | `{code}`, for a configured official workspace owned by the caller |
| `app.set` | user | `{app, name?, sign_in_email_enabled?, replica_sync_interval?, desired_state?, idle_timeout_ms?, vcpu?, memory_mib?, disk_mib?, http_port?, hook_port?, executable_name?, args?, env?: {set?, unset?}, health_kind?, health_path?}` | `{app, deployment_bumped}` |
| `app.start`, `app.stop` | user | `{app}` | `{app}` |
| `app.suspend` | admin | `{app, suspended, reason?}` | `{app}` (stops and locks or resumes a single app without suspending its owner) |
| `app.archive`, `app.restore` | user | `{app}` | `{app}` |
| `secret.list` | user | `{app}` | `{secrets}` |
| `secret.set` | user | `{app, name, value}` | `{secret, deployment_bumped, deployment_id}` |
| `secret.delete` | user | `{app, name}` | `{deleted, deployment_bumped, deployment_id}` |
| `release.list` | user | `{app, limit?, offset?}` | `{releases, has_more, current_release}`, newest first |
| `builder.build_upload` | builder | `{bytes?, sha256?}` | `{url, path, method, max_bytes, single_max_bytes, chunk_bytes, upload_id, direct_upload?, expires_at}`, shown once |
| `builder.build_complete` | builder | `{upload_id?}` | `{sha256, product, version, minimum_multiplier}` (verifies a binary uploaded to `direct_upload`) |
| `builder.build_status` | builder | `{}` | `{pending_upload, build?}` (latest inspected custom executable ready for `builder.build_create`) |
| `builder.build_import` | builder | `{url, sha256?}` | `{product, version, sha256, size_bytes, minimum_multiplier}` |
| `builder.build_create` | builder | `{sha256, name, multiplier}` | `{app}` |
| `builder.upload_link` | builder | `{app, note?, activate?, bytes?, sha256?}` | `{url, path, method, max_bytes, single_max_bytes, chunk_bytes, upload_id, direct_upload?, expires_at, activate, example}`, shown once |
| `builder.upload_complete` | builder | `{upload_id}` | `{release, created, deployed, deployment_id}` (verifies and optionally deploys a release uploaded to `direct_upload`) |
| `builder.deploy` | builder | `{app, release}` | `{app, release, deployment_bumped, deployment_id}` |
| `builder.submit` | builder | `{commit_url}` | `{commit_url}` |
| `app.status` | user | `{app, verify_url?}` | `{app, phase, message, desired_state, deployment_id, reported_deployment_id, hostname, placed, node?, restart_count, last_exit_code, last_hook?, converged_at, observed_at, last_seen}` |
| `node.list` | admin | `{limit?, offset?}` | `{nodes, has_more}`, by name |
| `node.create` | admin | `{name, host_id, ec2_instance_id?, private_ip?}` | `{node, password, identity, collection}`, shown once |
| `node.rotate_secret` | admin | `{node}` | `{node, password, identity, collection}`, shown once |
| `node.set_state` | admin | `{node, state}` | `{node}` |
| `node.delete` | admin | `{node, confirm_name}` | `{deleted, node, name}` (disabled, offline, 0 apps, no pending volume deletions/backups) |
| `node.evacuate` | admin | `{node, target_node?, dry_run?, emergency?, confirm_node?, confirm_fenced?}` | `{node, node_name, node_state, mode, dry_run, drained?, summary, items}` (live maintenance fenced moves or fenced dead-node emergency reassignment) |
| `control_plane.status` | admin | `{}` | `{status, version, edition, domain, boot_id, started_at, uptime_seconds, num_cpu, goroutines, process_rss_bytes, heap_alloc_bytes, load_avg_1, host_memory, disk, database, replica, realtime, subsystems}` |
| `placement.set` | admin | `{app, node}` | `{placement, moved, moving?, previous_node?}` |
| `placement.clear` | admin | `{app}` | `{app, cleared_node}` |
| `usage.get` | user | `{app}` | `{app, nib_app_id, month, hourly, month_to_date, stored, limits, limits_override, estimate, estimate_note, exceeded, metered}` |
| `usage.set_limits` | admin | `{app, requests_a?, requests_b?, bytes_out?, stored_bytes?, reset?}` | `{app, override, limits}` |
| `usage.collect` | admin | `{}` | `{objects_listed, objects_processed, objects_failed, lines, malformed, unattributed, ignored, unknown_apps, hours_updated, inventory?, inventory_day?, inventory_apps, filters_created, filters_deleted, filters_failed, alerts, stopped, errors}` |
| `platform_credential.list` | admin | `{}` | `{credentials: [{name, stored, version?, length?, key_arn?, set_by?, updated?, in_use, pending?}], key_configured}` |
| `platform_credential.set` | admin | `{name, smtp?: {host, port, username, password, from, tls?}, dns?: {zone_id, token}}` | `{credential}` |
| `platform_credential.delete` | admin | `{name}` | `{deleted, in_use}` |
| `incident.list` | developer / admin | `{status?, kind?, origin?, app?, node?, limit?, offset?}` | `{incidents, has_more, summary}` (developers are server-scoped to their own `origin="custom"` incidents with `node`/`node_name` omitted; admins default to `origin="managed"` = `platform`+`catalog` and may pass `custom`, `all`, `platform`, or `catalog`) |
| `incident.update` | developer / admin | `{incident, status}` | `{incident}` (`open`, `acknowledged`, or `resolved`; developers may update only their own `origin="custom"` incidents, `404` otherwise) |
| `push.status` | user | `{}` | `{enabled, public_key?, available_topics, subscriptions}` (never returns raw `endpoint`, `p256dh`, `auth`, or VAPID private key) |
| `push.subscribe` | user | `{endpoint, p256dh, auth, label?, topics?}` | `{subscription, created}` (SSRF-hardened HTTPS push-service allowlist; topics filtered by role) |
| `push.unsubscribe` | user | `{id?, endpoint?}` | `{deleted}` (scoped to caller) |
| `push.test` | user | `{id?}` | `{sent, failed, removed, results}` (sends immediate VAPID test push to one or all caller devices) |
| `demo.set_role` | user / developer / admin | `{role}` | `{role, previous_role, me}` (only when `DROP_EDITION=enterprise_demo`, for non-owner accounts matching `DROP_ENTERPRISE_JIT_DOMAINS`; switches role without revoking sessions or removing existing apps/usage history) |

- **Lists**: `limit` 1-500 (default 100), `offset` 0-10000; `has_more` says more follow.
- **An account** (`user`): `id`, `email`, `role`, `suspended`, `owner`, `signed_in` (false until its first sign-in; core prunes such accounts after 15 minutes), `invited_by`, `created`, plus `unfunded_app_limit` and `funded_app_limit` for customer accounts.
- **`user.set`** names the account by id or email and needs at least one change (`role`, `suspended`, `unfunded_app_limit`, or `funded_app_limit`). An admin may switch customer accounts between user and developer and customize a customer account's soft app-creation limits (`unfunded_app_limit` 0–10000, `funded_app_limit` 1–10000, with `unfunded_app_limit <= funded_app_limit`). Administrative identities are created separately by invitation. The allocated volume sizes determine the enforced disk limit. Nobody changes their own role or suspension, and the owner's role and suspension cannot change (403 `forbidden`). Suspending ends every session of the account at once (its token key changes) and restoration requires fresh email sign-in. A suspended account cannot sign in (the users auth rule is `suspended = false`).
- **An invite**: `id`, `email`, `role`, `state` (`open`, `used`, `revoked` or `expired`), `invited_by`, `expires_at`, `used_at`, `used_by`, `revoked_at`, `created`.
- **`invite.create`** takes one plain ASCII address (at most 254 characters, lower-cased), role `user` by default and `expires_days` 7 by default (1-30). An address with an account answers 409 `account_exists`, one with an open unexpired invite 409 `invite_exists`; an expired open invite is closed and replaced. The result's `sign_in_url` is `https://HOST/#/invite?email=…`: the reader's sign-in page with the address filled in. It carries no credential. Drop queues a direct admin invitation email. For direct customer invitations the admin shares the link; the invitee's first sign-in sends the ordinary sign-in code email, which creates the account with the invite's role and marks the invite used.
- **`invite.list`** takes `state` `all` (default) or `open` (unused, unrevoked and unexpired).
- **`invite.revoke`** closes an open invite (expired or not); a used or revoked one answers 409 `invite_closed` (suspend the account instead).

## Apps

- **`app`** names an app by record id or slug. Reads (`app.get`, `secret.list`) show an account its own apps and admins every app; writes require a user account that owns the app. Any other app answers 404, so existence never leaks.
- **An app**: `id`, `name`, `slug`, `owner`, `owner_email` (current Drop account address), `kind`, `crew_owner_email` (Crew only), `sign_in_email_enabled`, `nib_app_id` (`d-<id>`), `volume_id` (`d-<id>-vol`), `hostname` (`<slug>.<DROP_APP_DOMAIN>`, empty when the server has no app domain), `desired_state`, `idle_timeout_ms`, `vcpu`, `memory_mib`, `disk_mib`, `http_port`, `hook_port`, `executable_name`, `args`, `env` (plain values only), `health_kind`, `health_path`, `deployment_seq`, `deployment_id` (`<nib_app_id>-dep-<deployment_seq>`), `archived`, `archived_at`, `created`, `updated`.
- **Validation** follows `internal/appspec`, the rules the node's renderer (`internal/render`) applies again before writing nibrunner's `desired.json` (plan 7.3), so the server refuses up front what the node would reject: name 1-80 characters of text; slug `^[a-z][a-z0-9-]{1,30}[a-z0-9]$`, not `drop`, `drop-dev`, `crew-dev`, `www`, `api`, `mail` or `canary`, unique (409 `slug_taken`) and immutable; `desired_state` `running`, `on-request` or `stopped`; `idle_timeout_ms` 60000-86400000; `vcpu` 1-2; `memory_mib` 128-4096; `disk_mib` 256-16384; `http_port` 1-65535; `executable_name` `^[a-z][a-z0-9-]{0,31}$`; at most 64 `args` of at most 4096 bytes each and 4096 in all, no NUL; `health_kind` `tcp` (no path) or `http` (a path `/…` of printable characters, at most 1024; `/` by default); environment and secret names `^[A-Z][A-Z0-9_]{0,63}$`, not `HOME`, `PATH`, `NIBRUN_*` or `DROP_*`, a name either plain or secret, at most 64 together; values at most 4096 bytes, no NUL, and no `${NIBRUN_…}` reference other than `${NIBRUN_HOSTNAME}` and `${NIBRUN_HTTP_PORT}`; the plain environment at most 32 KiB as JSON. `data.field` names the input field.
- `http_port` is the port the executable listens on inside its microVM. Ports below 1024 require a guest image that permits the app user to bind them. Upgrade the Drop node agents before assigning low ports to apps.
- **Apps** are created either from published catalog releases (`catalog.install`) or by developers from inspected `--drop-manifest` executables (`builder.build_create`).
- `hook_port` is 0 for no lifecycle listener or a guest port from 1 through 65535 distinct from the app HTTP listener. A change starts a new deployment.
- **Crew sign-in.** When creating a catalog Crew app, Drop requires a verified hosted account and copies its current email to the immutable `crew_owner_email` property in the creation transaction. Later account changes affect only new apps. The creating account supplies no mail settings. A Crew owner can switch delivery off or back on with `app.set` and the boolean `sign_in_email_enabled` (CLI `--sign-in-email disabled|enabled`).
- **`app.rename`** changes an active app's display title (`name`, 1–80 characters of text, trimmed) for any official catalog or custom app owned by the caller. Its slug, hostname and deployment stay unchanged, and no node desired document is bumped.
- **`app.set`** changes the given fields (`args` replaces the list; `env` sets and unsets names, a name in both is refused). The slug is not an input (unknown field, 400). A change to the instance configuration bumps the deployment (below) and answers `deployment_bumped: true`. The disk is refused (409 `disk_locked`) once the app has been placed on a node (even after the placement is cleared: the volume exists there); `disk_locked` in the app says so.
- **Replica sync interval.** A Crew app's Litestream sync interval, `replica_sync_interval` on `app.set` (CLI `--replica-sync-interval`), is a Go duration of whole seconds from `1s` to `300s`; new Crew apps start at `1s` (pre-0.3.0 Crew apps have none and keep the guest's default until it is set). The node hands it to the guest as `DROP_REPLICA_SYNC_INTERVAL` (`1s`). A change starts a new deployment; ordinary apps refuse it (400).
- **`app.start`** sets `desired_state` back to the state the app had before it stopped (`running` or `on-request`, kept as `start_state`); **`app.stop`** sets `stopped`. Neither bumps the deployment.
- **`app.suspend`** (admin-only) sets or clears `admin_suspended` (with optional `reason`, max 300 chars) on a single catalog or custom app without suspending the owner's account. While suspended, the control plane emits `DesiredState = stopped` and refuses owner start/deploy/upload/restore/resize mutations with 409 `app_suspended`.
- **`app.directory`** (admin-only) provides server-side search, multi-facet filtering (`category`, `status`, `product`, `node`, `owner`), sorting (`newest`, `oldest`, `name`, `owner`, `size_desc`, `incidents_desc`), pagination (`limit`, `offset`, `total`), and fleet summary counts (`total`, `catalog`, `custom`, `suspended`, `degraded`, `with_incidents`, `archived`, plus `products` and `nodes` facets) in one SQL CTE without N+1 queries.
- **`app.deletions`** lists your deletion receipts newest first (limit and offset), or looks up one by immutable app ID in `app`. Admins may look up an individual receipt for another account. Each receipt gives the original slug, the number of former nodes still to confirm disk removal, and `completed`, which becomes true only after final cleanup releases the slug. Receipts remain available through the operation after cleanup. Use `app.get` with `deletion_inventory:true` to preview the release count and replica mode alongside the app and secret names.
- **`app.delete`** takes the immutable app record ID in `app` and its exact slug in `confirm_slug`. Owners and admins can request it. Once accepted, the request immediately hides the app from lists and lookups and queues permanent removal. Each former node confirms volume removal before the worker erases replica versions, secrets, release records and unshared release objects. The slug becomes available after cleanup succeeds. Retrying the same ID cannot affect a replacement app. Hosting restore pauses pending removals for reconfirmation.
- **`app.archive`** marks an app archived (its node stops it, retaining its volume, secrets and slug and continuing to count its disk against the allowance). Writes to an archived app answer 409 `app_archived`; **`app.restore`** brings it back when the account can deploy and its existing placement has capacity (409 `app_not_archived` for an app that is not archived). `app.list` lists archived apps with `archived: true`. The reader uses `include_archived: true` to include retained legacy apps in the main list; with `all: true` (admins only, else 403) it lists every account's. Its `quota` is `{used, limit, unlimited}` for the caller.

### Deployments

nibrunner acts on an instance only when its `deploymentId` changes: a changed configuration under the same id does nothing. So every change to what Drop renders into the instance gives the app the next `deployment_seq` (`internal/dropserver/deployment.go`):

- `app.set`, when one of the instance fields changes value: the run mode (`running` versus `on-request`, which decides the activation block), `idle_timeout_ms`, `vcpu`, `memory_mib`, `http_port`, `hook_port`, `executable_name`, `args`, `env`, `health_kind`, `health_path`, `sign_in_email_enabled`, `replica_sync_seconds`. Values are compared normalized (JSON re-encoded, an empty list or object the same as none), so setting a field to its current value bumps nothing.
- `secret.set` and `secret.delete`, always (a new version or a removed name changes the instance environment).
- `builder.deploy`, `app.upgrade`, `catalog.upgrade_app`, and a developer upload link with `activate`, when the current release changes.

The name, `app.start`/`app.stop` (only the desired state, which nibrunner applies to the current deployment), the disk (the volume, fixed once placed) and archive/restore do not bump it. The node's `desired_seq` is a separate counter that goes up on every change to a node's desired document, these included ([Nodes](#nodes-and-placements)). A deployment number past 999999999 answers 409 `deployment_limit`.

A resource increase or restore on a placed app includes the other active placements in the node’s capacity check. Insufficient capacity returns 409 `node_too_small`.

## Secrets

A secret is an environment variable whose value lives only in SSM, at `<prefix>/apps/<app id>/<NAME>` (`awsx.SecretParameter`; the app id without `d-`). The server holds the store as an `awsx.SecretWriter` (put and delete, no read; `TestServerNeverReadsSecrets`), handed over by `serve` (`internal/client/serve_aws.go`, `dropserver.UseServices`). The database keeps `app_secret_names`: name, SSM version, the value's length, `set_via` and who set it ([Data model](data-model.md#app-secret-names)).

- **`secret.set`** checks the name and value (above), stores the value as a new version, records the name and bumps the deployment. The value is never stored, logged, returned or written to an event; a store error is logged with a fixed diagnostic and answers 502 `secret_store_failed` with nothing changed. `set_via` is `mcp` when the MCP tool `drop_write` made the call (it marks its in-process request with `dropserver.WithVia`), else `ui`; the reader marks secrets set through MCP, whose values passed through an assistant's conversation (decision 9).
- **`secret.list`** returns `{name, version, length, set_via, updated_by, updated}` per secret, never a value.
- **`secret.delete`** removes the name from the app, bumps the deployment and queues deletion of all its SSM versions in one database transaction. After commit the server immediately attempts the SSM deletion. A successful operation confirms the change to the app. During a store outage the parameter may remain in SSM until background cleanup succeeds. The server retries at startup and every minute, and completes pending cleanup before reusing the name. An unknown name returns 404.
- `secret.set` uses a 15-second store timeout. If its transaction fails after a successful SSM put, the new version remains unreferenced.
- `TestSecretSentinel` sets a random value through every path (success, refusals, a failing store whose error echoes the value, an MCP-marked call) and checks that it appears in no database table, no operation answer, no `_logs` row and no standard log line.

## Releases

A release is one executable of an app: a static linux/amd64 ELF file of at most 90 MiB (decision 2: under Cloudflare's 100 MB body limit). Its bytes live in the release store (S3, or the `--fake-aws` directory) once per content, at `releases/<sha256>` (`awsx.ReleaseKey`); the database keeps a `releases` row per app and content ([Data model](data-model.md#releases)). The server holds the store as an `awsx.BlobWriter` (put-if-absent and head; `dropserver.Services.Releases`, handed over by `serve`).

- **A release**: `id`, `app`, `sha256`, `size_bytes`, `s3_key` (`releases/<sha256>` or encrypted custom key), `note`, `created_by`, `created`, `current` (it is the app's `current_release`).
- **`builder.upload_link`** (the owner of a custom developer app that is not archived) creates a one-time upload link: a 32-character random token whose SHA-256 alone is stored, valid for 15 minutes and for one successful upload. The result is shown once (`OnceResult`: a replayed idempotency key answers 409 `idempotency_result_unavailable`): `url` (`https://HOST/api/drop/upload/<token>`), `path` (the same without the origin), `method` `PUT`, `max_bytes`, `expires_at` (RFC 3339), `activate` and `example` (`curl -fT FILE 'URL'`). `note` (at most 500 characters, one line) is kept with the release; `activate: true` deploys it once uploaded. Its event holds the link id, expiry and `activate`, never the token. A server without a release store answers 503 `releases_unavailable`.
- **`release.list`** shows an app's releases newest first (to its owner and admins) with `current_release`.
- **`builder.deploy`** makes one of a custom app's releases (by id; another app's release is 404) its current release and bumps the deployment; the current release again changes nothing (`deployment_bumped: false`).

### The upload route

`PUT /api/drop/upload/<token>` (`internal/dropserver/upload.go`) is anonymous: the token is the credential, so the link can be used by `curl -fT FILE URL` from any machine, by the reader (with a progress bar) and by `drop release upload`. It is public only for a token of exactly 32 letters and digits (`droppolicy.PublicRoute`; anything else is 404 before Drop sees it).

1. Each client address gets 6 attempts at once, then one every 10 seconds, and the server runs at most 4 uploads at a time: 429 `rate_limited` with `Retry-After`.
2. The link must exist, be unused and unexpired, belong to an app that is not archived and to an account that is not suspended: otherwise one 404 `upload_link_invalid` for every case (409 `app_archived` for an archived app). These checks happen before the body is read, so a client that sends `Expect: 100-continue` (curl does) sends nothing to a dead link.
3. The body streams to a private temporary file while it is hashed (SHA-256), at most `max_bytes` (90 MiB, or `DROP_RELEASE_MAX_BYTES`): 413 `release_too_large` beyond, from `Content-Length` or while reading. Its first 64 bytes must be a 64-bit little-endian ELF executable or position-independent executable for x86-64 with the System V or Linux ABI (`dropapi.ReleaseHeaderProblem`): 400 `invalid_release` otherwise (also for an empty or interrupted body), checked before the rest is read. Before storage, the server checks the program headers, file-backed executable entry point, and absence of an interpreter or shared-library dependencies.
4. The file goes to the release store with `PutIfAbsent(releases/<sha256>, size, sha256)`: an object already there holds the same bytes. A store failure answers 502 `release_store_failed`.
5. One transaction creates the release (or reuses the app's release with the same digest), marks the link used, deploys the release when the link says `activate` (a deployment bump unless it was already current), and writes one `release.upload` event as the link's account.

The answer is 200 `{release, created, deployed, deployment_id}`: `created` is false when the app already had these bytes, `deployed` true when the upload changed the current release. Only a successful upload uses the link: a refused body leaves it usable until it expires, and two uploads at once to one link answer 409 `upload_in_progress` to the second. Unused links are deleted a day after they expire.

## Nodes and placements

Nodes are the hosts that run apps; each runs one agent that signs in as its node and uses only the agent routes ([Agent API](agent-api.md)). These operations are admin-only, except `app.status`.

- **A node**: `id`, `name` (2-31 lowercase letters, digits and hyphens: the agent's sign-in identity), `host_id` (nibrunner's `hostId`), `ec2_instance_id`, `private_ip` (for people), `state` (`active`, `draining` or `disabled`), `desired_seq`, `online` (a report in the last 90 seconds), `last_heartbeat`, `last_report_at`, `host_state`, `agent_version`, `accepted_revision`, `boot_id`, `last_boot_changed_at` (when a boot ID change was last observed), `capacity`, `allocatable`, `versions` (nibrunner's, from the reports) and `apps` (how many are placed on it). `node` names one by id or name.
- **`node.create`** generates a 40-character password and returns it once (`OnceResult`; never in an event). A taken name or host id answers 409 `node_exists`. **`node.rotate_secret`** replaces it the same way; the old password and the agent's tokens stop working. **`node.set_state`**: `active` takes automatic and explicit placements once online and ready; `draining` keeps the node's apps and serves its agent but takes no new placements; `disabled` ends its tokens and refuses its sign-in. **`node.delete`** permanently removes a disabled, offline node with zero placed or moving apps and no pending volume deletions or backup jobs after confirming its exact name in `confirm_name`, clearing stale `node_reports`/`drop_probe_jobs` and preserving historical `events` rows (clearing `actor_node`).
- **`node.evacuate`** evacuates all non-deleting placements off a node in one action, targeting `target_node` (must be `active`, `online`, `ready`, and distinct from source) or automatically selecting the best-fit active, online, ready node per app (respecting `customPublicIngress`, fractional CPU quotas, and cumulative `nodeMemoryRoom`). Pass `dry_run: true` to preview the exact per-app plan (`would_move`, `would_reassign`, `would_clear_archived`, `skipped` with reasons) without mutating state. In **maintenance mode** (`emergency: false`, default), the source must be `active` or `draining` and `online`; live execution drains an `active` source and initiates standard two-phase fenced moves (apps without a release move immediately; archived, moving, resizing, restoring, or unplaceable apps are skipped best-effort). In **emergency dead-node mode** (`emergency: true`), the source must be `disabled` and offline, the resume barrier must be open, `confirm_node` must match `node.name` verbatim, and `confirm_fenced` must be `true`; live execution clears archived placements, clears stuck move fields, reassigns active apps with `generation + 1`, drops stale source reports, and triggers desired-seq and DNS syncs. See the [Dead Node Emergency Runbook](runbooks/dead-node-emergency.md).
- **`placement.set`** places any account's app (by id or slug; not archived, else 409 `app_archived`) on an active node (409 `node_unavailable` otherwise) whose reported host `capacity` fits the app's single-VM vCPU count, hard RAM budget (always-running ceiling plus 85% peak awake VMM-committed budget once 24-hour memory telemetry exists, or static sum before telemetry), and hard disk budget (`capacity.cacheBytes` minus a 24 GiB reserve across all placed apps including stopped and archived volumes, plus free `allocatable.cacheBytes` for new/grown volumes; 409 `node_too_small` otherwise, unknown capacity skips the check). CPU is a proportional share (`cpuWeight`), never summed across apps as a placement limit. One node per app. The first placement is immediate. Placing an app with a release on another node starts a fenced move ([Hosting](hosting.md#moves)): the answer has `moving: true`, `placement.node` is still the source and `placement` adds `moving_to`, `moving_to_name`, `move_seq` and `move_deadline` (two minutes ahead, `dropapi.MoveTimeoutSeconds`). The move commits (`generation` goes up, the source keeps its data as a stopped tombstone; volumes do not move) or aborts later, from the source node's report or the timeout, never in the operation. While it is under way, `placement.set` to the same node is idempotent (same `move_seq`) and to any other node answers 409 `move_in_progress`, like `app.resize`, a resource increase or restore (`app.set`, `app.restore`) and a backup capture or restore for that app; `placement.set` refuses 409 `disk_locked` during a disk resize. An app without a release moves at once (`moved: true`): nothing can run on its node. The target's room counts the moving app from the start. The first placement fixes the app's disk. **`placement.clear`** removes the placement (404 when there is none), also during a move (the source stops the app; the target never received it); the node stops the app and keeps its data. Both delete the app's node reports from nodes it left.
- **`app.status`** (an account's own app; admins any) gives the runtime phase: `archived`, `no_release`, `unplaced`, `pending` (placed, not reported yet), the node's reported phase (`staging`, `staging_failed`, `secret_failed`, `deploying`, `starting`, `running`, `sleeping`, `unhealthy`, `stopped`, `failed`), `deploying` while the node still reports an older deployment, and `unknown` when the node has not reported for 90 seconds. `node` (the node's name) is for admins only. During a move `moving` is true; admins also get `moving_to` (the target's name) and `move_deadline`. `last_hook` uses `snake_case` (`event`, `outcome`, `time`, `duration_ms`). For a developer-private app's active deployment, the owner's status also includes `log_tail` (up to 1024 bytes of secret-redacted stdout/stderr).

### Desired sequence

Every mutating operation, and an upload link with `activate`, rebuilds each node's desired document in its transaction and bumps the node's `desired_seq` where the content changed (`internal/dropserver/seq.go`): app settings and the desired state, archive and restore, secrets, the current release, placements (the source when a move starts; both nodes when it commits, from the source's report; the source when it aborts, from the report or the timeout loop) and, from the agent's reports, a new allocatable. A rename, an upload without `activate` or an invite changes no document and bumps nothing. The agent subscribes to its own `nodes` record and pulls when `desired_seq` goes up.

## Platform credentials

The control plane's own credentials for outside services, stored envelope-encrypted with AWS KMS ([Hosting](hosting.md#platform-credentials), [Data model](data-model.md#platform-credentials)): `smtp` (the sign-in email account) and `dns` (the Cloudflare zone and API token of per-app DNS). Admins only; users and developers get 403. Not offered through MCP (a value would pass through an assistant's conversation) and not a `drop_read` value.

- **`platform_credential.set`** takes `name` and exactly the object of that name. `smtp`: `host`, `port` 1-65535, `username` (1-1024) and `password` (1-4096) without control characters, `from` a plain address, `tls` `tls` (default) or `starttls`. `dns`: `zone_id` (32 lower-case hex) and `token` (1-1024 printable characters without spaces). It asks KMS for a new data key under `DROP_KMS_KEY_ID` (15-second timeout, before opening the SQLite write transaction), seals the value, stores the next version and, after the commit, uses it at once: the mailer's settings change in memory and the DNS sync runs with the new zone. Idempotency keys are ignored. A KMS failure answers 502 `credential_store_failed` with nothing changed and logs `Drop platform credential store failed` with the name and the AWS error code only; a server without KMS or `DROP_KMS_KEY_ID` answers 503 `credentials_unavailable`. On the server host, pass the input on stdin so no value reaches a command line or shell history: `drop --db DB op platform_credential.set - < smtp.json`.
- **`platform_credential.list`** returns every known name with its metadata, never a value: `stored`, `version`, `length` (of the sealed JSON), `key_arn`, `set_by`, `updated`, `in_use` (`database`, `environment` or `none`) and `pending` (stored but not decrypted yet; the server retries every minute and meanwhile uses the environment). `key_configured` says whether `set` can work.
- **`platform_credential.delete`** removes a stored credential (404 when none) and returns what the server falls back to (`environment` or `none`).
- Events: `platform_credential.set` `{name, version, length, key_arn, fields}` (field names only) and `platform_credential.delete` `{name, version}`, with no app; only admins see them.
- `TestPlatformCredentialSentinel` sets random values through every path (success, refusals, a failing KMS whose error echoes the value) and runs the leak scan over the database, operation answers, events, record routes and logs.

## Usage

S3 usage is metered from the replica bucket's server access logs and daily inventory by the usage collector ([Hosting](hosting.md#usage-metering), [Data model](data-model.md#usage)). Every guest's STS session may touch only keys under `<app id>/`, so the first segment of a request's key (or of a listing's `prefix`) names the app; requests S3 refused (401, 403) count only as denied.

- **`usage.get`** (an account's own apps; admins any; another account's app is 404): `hourly` is the last 24 hours by UTC hour, oldest first, hours without requests left out; `month_to_date` sums the calendar month (UTC); `stored` is the latest inventory row (or null); `limits` lists `requests_a` (Class A plus DELETE), `requests_b` (Class B), `bytes_out` and `stored_bytes` (current plus noncurrent bytes of an inventory at most a week old) with `value`, `soft`, `hard` and `level` (`ok`, `soft`, `hard`); `estimate` is the month's cost at list prices (Class A $0.005 per 1,000, Class B $0.0004 per 1,000, egress $0.09 per GB, storage $0.023 per GB-month; DELETE free), an estimate and never a bill; `exceeded` lists the month's `app.usage_exceeded` events; `metered` says whether the server runs the collector.
- **Limits ("Standard").** Soft limits per app and calendar month: 100,000 Class A and DELETE requests, 1,000,000 Class B requests, 2 GB sent, 1 GB stored (GB = 2^30 bytes). Hard limits are ten times the soft ones. Past a soft limit the collector writes one `app.usage_exceeded` event (level `soft`) per limit and month; past a hard limit one more (level `hard`), and it stops the app through the stop path (`desired_state` `stopped`, the node's `desired_seq` bumped in the same transaction) once: the owner may start it again, and that limit does not stop it again that month. Archived and already stopped apps are not stopped again.
- **`usage.set_limits`** (admins, any app) sets an app's soft limits (1 to 2^50 each); absent fields keep their value, `reset: true` returns every limit to the default first. It writes one event with `{before, after, reset}`. It does not reopen alerts already raised this month. Not offered through MCP.
- **`usage.collect`** (admins) runs the collector once and returns its counts. It is a standalone operation (`Spec.Standalone`): it reads S3 outside the framework's transaction, commits each log object with its cursor row on its own, ignores idempotency keys and writes one `usage.collect` event with its counts. 503 `usage_unavailable` without metering; 502 `usage_collect_failed` when the log bucket cannot be listed. Not offered through MCP.
- **Request-metrics filters.** With metering on and `DROP_CREW_REPLICA_BUCKET` set, `app.create` of a Crew app and `app.restore` of an archived one create a CloudWatch request-metrics configuration on the replica bucket (Id the app id, filter prefix `<app id>/`), and `app.archive` removes it. The call runs after the operation commits, best effort: a failure never fails the operation. Each attempt writes an `app.metrics_filter` event `{action, id, prefix, ok, error?}` (`error` an AWS error code, never a message) with the caller as actor. Every collector run reconciles the filters (creating missing ones, removing archived apps'; filters whose id is not a Drop app are left alone) and records each change as an `app.metrics_filter` event with `reconciled: true` and no actor.

## Events

Each successful mutating operation writes one `events` row in its transaction: `actor` (the caller), `action` (the operation name unless the operation says otherwise), `app` and `subject_user` when it acts on one, and `detail`, a JSON object of at most 8 KiB that never holds a secret value (names, lengths and before/after values of plain fields only). App events name what changed: `app.create` `{name, slug}`; `app.set` `{changed, env_set?, env_unset?, deployment_bumped, deployment_seq}` (environment names, never values); `app.start`/`app.stop` `{desired_state}`; `app.archive`/`app.restore` `{slug}`; `secret.set` `{name, version, set_via, deployment_seq}`; `secret.delete` `{name, deployment_seq}`; `release.upload_link` `{link, expires_at, activate}` (never the token); `release.upload` (written by the upload route, actor the link's account) `{release, sha256, size_bytes, link, created, activate, deployed, deployment_seq}`; `release.deploy` `{release, sha256, deployment_bumped, deployment_seq}`; `node.create` `{node, name, host_id}` and `node.rotate_secret` `{node, name}` (never the password); `node.set_state` `{node, name, state, previous_state}`; `placement.set` `{node, generation, moved, previous_node?, moving?, move_seq?, move_deadline?}` (`node` is the requested node, also for a move that is only starting) and `placement.clear` `{node, moving_to?, move_seq?}` (node ids). The usage collector writes `app.usage_exceeded` `{metric, level, month, value, limit, soft, hard, stopped, message}` and reconciled `app.metrics_filter` events with no actor; operations that create, archive or restore a Crew app write `app.metrics_filter` after their own event; `usage.set_limits` writes `{before, after, reset}` and `usage.collect` its counts. The agent's report route writes `app.phase` `{phase, previous_phase?, deployment_id}` with `actor_node` (the node) instead of `actor` when an app's phase changes (not between `running`, `sleeping` and `starting`), `placement.moved` `{from, to, move_seq, generation, hook_outcome}` with `actor_node` (the source) when a fence commits a move, and `placement.move_aborted` `{node, to, move_seq, reason}` (`reason` `hook_error`, `hook_timeout`, `hook_unreachable`, `timeout` or `target_unavailable`) with `actor_node` when a fence decided it and no actor when the timeout loop did. Read operations write nothing. Collection rules show admins every event and other accounts the events of their own apps.

**`event.list`** reads them the same way: without input, the events of the caller's own apps; with `app` (id or slug), that app's events (admins may name any app; another account's app is 404); with `all: true` (admins only, else 403; not with `app`), every event, account events included. Each entry is `{id, action, actor, actor_email, app, subject_user, detail, created}`; `actor_email` is filled for the caller's own actions and, for admins, everyone's.

## Adding an operation

1. **Contract.** Add a `Spec` to `specs` in `internal/dropapi/ops.go` (`Name` like `app.create`, `Role`, a one-line `Summary` that MCP shows, `Read` for operations that change nothing, `Input: &YourInput{}`, `OnceResult` for results shown only once, `SecretInput` for an input holding a secret value, `MCP` to offer a mutating operation through the MCP tool `drop_write`, whose op enum and table are generated from these specs; reads reach MCP through `drop_read`'s `what` table in `internal/client/drop_mcp.go`) and its input and result types beside it (JSON names in `snake_case`; pointer fields for optional changes).
2. **Handler.** In `internal/dropserver/ops_<area>.go`, register it in an `init` function:

   ```go
   func init() { register("app.create", appCreate) }

   func appCreate(c *Ctx, in *dropapi.AppCreateInput) (any, error) {
       // c.App is the transaction: query and save only through it.
       // c.Auth is the caller's users record; c.Admin and c.Owner its standing.
       app, err := c.LoadOwned("apps", in.App, "owner", "App") // 404 unless the caller owns it
       ...
       c.Event(Event{App: app.Id, Detail: map[string]any{"slug": slug}})
       return dropapi.AppResult{App: out}, nil
   }
   ```

   `register` panics at start when the name has no spec or the input type differs, and `TestEveryOperationHasAHandler` fails when a spec has no handler.
3. **Errors.** Return `Invalid(field, message)` (400), `NotFound(what)` (404, also for other accounts' records), `Forbidden(message)` (403) or `Conflict(code, message)` (409, with a new `Code…` constant in `dropapi`). Any other error is a 500 whose text goes only to the log. Returning an error rolls the transaction back.
4. **Ownership.** `c.LoadOwned(collection, id, ownerField, what)` returns the record only to its owner; `c.LoadVisible` also to admins. Both answer 404 otherwise.
5. **Events outside operations.** Routes that are not operations (uploads, the agent) call `dropserver.WriteEvent(app, dropserver.EventRecord{…})` themselves.
6. **Clients.** Add the name to `OPS` in `ui/src/dropApi.ts` (`TestReaderKnowsEveryOperation` compares the lists), a CLI command if people need one (`internal/client`, building the request with `dropapi.Build`), and the operation to this page, [MCP](mcp.md) and the skill. A write for assistants sets `MCP: true` (`TestMCPWriteOpsFollowTicket` lists the operations decision 11 expects there); a new read for assistants gets a row in `dropReads` (`internal/client/drop_mcp.go`), never a new tool.
7. **Tests.** Cover the role (a user calling an admin operation gets 403), ownership (another account's record is 404), validation, the event and isolation with the `internal/droptest` helpers (`h.User`, `h.Invite`, `h.Op`, `h.MustOp`).

## Manifest inspection and release admission

Static Linux amd64 executables up to 90 MiB are inspected in an isolated NibRunner microVM and cached by SHA-256. An administrator can revoke or re-approve a specific digest across catalog and custom apps.

| Operation | Input | Result |
|---|---|---|
| `catalog.approve` (admin) | `{sha256}` | Re-enables a revoked digest. |
| `catalog.revoke` (admin) | `{sha256}` | Revokes the admission and stops apps running that digest in the same transaction. Reapproval does not automatically restart them. |

Builders can inspect a custom binary with `builder.build_upload` (one-time file PUT) or `builder.build_import` (public HTTPS URL), then create an instance with `builder.build_create {sha256,name,multiplier}`. Both sources accept a raw Linux amd64 executable or a tar.gz archive containing a single compatible executable. The extracted executable must implement `--drop-manifest`. The server binds the executable digest to the builder account and generates a `dev-` hostname whose HTTPS root opens directly. Guest applications handle their own sign-in. Users create apps from published catalog releases. Catalog and probe records stay out of account queries and the public route table.

Manifest probes run on the nodes, so the control plane needs no KVM and can run on a plain VM. For each inspection the server seals the validated bytes with a key made for that job, stores them under `releases/<stored sha256>` and hands the job to the least busy active node that reported within two minutes and advertises `manifestProbe`. The job reaches the node in its desired document; the agent verifies the bytes and sends them to the node's socket-activated inspection helper. The helper invokes `nibrunnerd probe-manifest` with the host's `/etc/nibrunner/config.toml`. NibRunner uses an isolated, time-limited microVM for `--drop-manifest`. The guest receives no account credentials, network or app volume. The upload waits at most 85 seconds for the answer. No capable node, a node error, a timeout or an unreachable store answer `409 probe_pending` (retriable, never a negative probe); the job and its object are removed in every case. See [agent API](agent-api.md#manifest-probes).

Optional, on a control plane that runs on a NibRunner host: set `DROP_MANIFEST_PROBE_SOCKET=/run/drop-manifest-probe.sock` and install `deploy/drop-ax41/drop-manifest-probe.socket` and `drop-manifest-probe@.service` in the systemd unit directory, with the socket owned by the Drop service account (`systemctl daemon-reload`, `systemctl enable --now drop-manifest-probe.socket`). Drop then streams the validated bytes and digest to the local `drop agent manifest-probe` worker instead of a node. Without the variable the units are unused and can be removed.

#### Public manifest interface

When invoked with `--drop-manifest`, print one JSON object of at most 16 KiB to stdout and exit. Example:

```json
{"schema":"drop.manifest/v1","app":"sample","version":"1.0","http_port":8080,"hook_port":0,"health":"tcp","hooks":[],"requires":["persistent_volume"],"optional":[],"minimum":{"memory_mib":256,"cpu_quarters":1,"disk_mib":2048}}
```

Use a lowercase app slug (3–32 characters), an alphanumeric release version that may include periods, hyphens and plus signs, a TCP port from 1 through 65535, and positive resource minima. Declare all three lifecycle hooks (`suspend`, `resume`, `terminate`) when a distinct hook port is supplied. Runtime features are `persistent_volume`, `verified_owner_email`, `sign_in_email`, `s3_replica`, and `identity_login_v1`; optional control capabilities are `platform_backup_v1` and `cron_webhook_v1` (both require a `hook_port`). Each service can be declared independently. Declaring `identity_login_v1` (in `optional` or `requires`) opts any catalog or custom developer app into federated Drop owner sign-in: Drop injects the `POCKETCONTEXT_IDENTITY_LOGIN` JSON issuer configuration into the guest environment, directs **Open app** to `https://<hostname>/api/drop/sign-in`, and authorizes PKCE/nonce OIDC codes for the app's Drop owner back to `https://<hostname>/` (`POCKETCONTEXT_IDENTITY_LOGIN` is platform-managed and cannot be modified through `app.set` or `secret.set`). Requiring `identity_login_v1` fails deployment with `409 identity_unavailable` when the Drop control plane has no guest identity issuer configured. The host uses the verified account address to deliver sign-in email. Only the verified-owner-email declaration exposes that address in the guest environment. Required S3 blocks deployment until the account has credits. Declare optional replication when the binary can start without S3. Drop grants platform S3 through the metered host proxy. The local volume is an unguaranteed cache.

#### Federated Drop sign-in contract (`identity_login_v1`)

Any catalog app or private developer app (`dev-*`) can opt into automatic owner sign-in through Drop by declaring `"identity_login_v1"` in either `optional` or `requires` of its `drop.manifest/v1` output:

- Use `"optional": ["identity_login_v1"]` when the guest can still serve its own fallback sign-in (such as email codes) if the Drop server has no guest identity issuer configured.
- Use `"requires": ["identity_login_v1"]` when Drop sign-in is mandatory; Drop refuses installation or deployment with `503 identity_unavailable` when no issuer is configured.

When an issuer is configured and the app's verified release manifest declares `identity_login_v1`, Drop automatically:

1. Injects a platform-managed JSON object into the guest environment variable `POCKETCONTEXT_IDENTITY_LOGIN` (mutations via `app.create`, `app.set`, or `secret.set` are rejected):

```json
{
  "issuer": "https://drop.example",
  "authorization_url": "https://drop.example/",
  "token_url": "https://drop.example/oidc/token",
  "subject": "<drop-owner-user-id>",
  "key_id": "<rsa-key-id>",
  "public_key": "<base64-pkix-der-rsa-public-key>"
}
```

2. Directs Drop's **Open app** button to `https://<hostname>/api/drop/sign-in` (instead of `/`) and authorizes exact OIDC callbacks to `https://<hostname>/` for `client_id` equal to the Drop app ID (`CREW_DROP_APP_ID` / app record ID) and `subject` equal to the active, verified, non-suspended Drop owner.
3. Serves standard OIDC discovery at `/.well-known/openid-configuration`, RSA verification keys at `/oidc/jwks`, and authorization-code exchange at `POST /oidc/token`.

Guest implementation flow:

1. On `GET /api/drop/sign-in`, generate a random `state`, `nonce` (1–256 chars), and PKCE `S256` pair (`code_verifier` of 43–128 URL-safe `[A-Za-z0-9._~-]` characters, `code_challenge = base64url_no_pad(sha256(code_verifier))`, 43 characters), bind them to a short-lived `HttpOnly; Secure; SameSite=Lax` cookie, and redirect the browser to `authorization_url` with `client_id`, `redirect_uri=https://<hostname>/`, `response_type=code`, `response_mode=fragment`, `scope=openid`, `code_challenge`, `code_challenge_method=S256`, `nonce`, and `state`.
2. Drop checks the user's active Drop session and ownership, issues a single-use 90-second authorization code (43 characters), and redirects back to `https://<hostname>/#code=...&state=...`.
3. The guest reader posts `code` and `state` to the guest backend (`POST /api/drop/sign-in`), which validates `state` against the cookie, sends `application/x-www-form-urlencoded` (`grant_type=authorization_code`, `client_id`, `redirect_uri`, `code`, `code_verifier`) to `token_url`, verifies the returned RS256 `id_token` locally against `public_key` and `key_id` (`iss == issuer`, `sub == subject`, `aud == client_id`, matching `nonce`, valid `exp`/`iat`), and issues a normal local session. Existing guest sessions and any fallback sign-in continue working without a live connection to the Drop control plane.

For a pending invitation, both the six-digit code and emailed-link redemption requests carry `X-Drop-Accept-Terms` with the current immutable version after the user explicitly accepts the terms. Sending an email address or opening a link creates no receipt. A valid credential without the current acceptance receives `428 terms_required`; unpublished or incomplete operator legal configuration receives `409 activation_closed`. Neither response issues a session. The user may request another code after reviewing the documents. Catalog app results include `product` and `target_sha256`.

### Verified waitlist

For a deploy-time or login access lookup, POST `{email,check_access:true}` to `/api/drop/waitlist/request`. This deliberately discloses whether the address has access and does not enqueue email or create an entry. The ordinary login adds `login_flow:true` so the response also indicates whether activation requires Beta consent. Drop checks only on submit, applies the existing source-address limit and returns no account IDs, invitation records or waitlist membership. Returning activated accounts receive the sign-in code immediately. New Beta invitations require acceptance before requesting the code. An unrecognized address stays on the same screen with the waitlist terms and a Join the waitlist button. The standalone `#/waitlist` page remains available. For enrollment, the hosted reader posts an email and the accepted waitlist document version (`2026-11-26-waitlist`) to `/api/drop/waitlist/request`. A valid request returns 202 even when the address is already enrolled or delivery is limited. The waitlist branch requests only a waitlist verification code. Existing accounts and addresses with an open invitation use sign-in. Other addresses receive the waitlist verification email with a six-digit code valid for ten minutes. A returning waitlist member can reconfirm without changing the original verification date. POST the email and code to `/api/drop/waitlist/verify` to join. Verification creates a queue entry. The account and hosting terms are handled separately at invited sign-in. The email also includes a withdrawal link. POST its token to `/api/drop/waitlist/leave` to remove the entry and close an outstanding invitation. An activated account retains its hosting access.

Admins use `waitlist.list` with an optional case-insensitive email substring (`search`), `limit` and `offset`. Only verified addresses appear, ordered by verification time, oldest first. `waitlist.invite`, `waitlist.resend` and `waitlist.revoke` take an entry `id`. Inviting accepts an optional account role (default `user`), records the invitation and queues its welcome email in the same transaction. A repeated invite reuses the existing invitation. Resend queues another welcome for an open invitation after a one-minute cooldown. Use `user.set` to suspend or restore an active account. Restoring queues an email to the verified address.

Each source address gets a burst of 20 public waitlist operations, replenished by one every five seconds. The hosted proxy supplies the source after checking its configured trusted peer. A mailbox can request a code once per minute and five times in 24 hours. The service caps code issuance at 100 per hour. Five wrong guesses exhaust a code. The hourly cleanup removes unverified requests older than 24 hours. Codes and withdrawal links are derived from a private per-project key. Delivery jobs persist across restarts. SMTP failures retry with increasing delays for up to eight attempts; an administrator can resend an open invitation after a failed delivery. A crash after SMTP accepts a message but before Drop records delivery can produce a duplicate email.

A hosted restore drops unverified waitlist requests and cancels queued delivery, including jobs leased before the backup. Verified entries retain their withdrawal links. An administrator may resend an invitation that remains open after reviewing the restored records. The admin list includes invitation, expiry and activation timestamps when available.

## Private Beta credits

The Credits page and these operations use integer microcredits (1,000,000 per credit). Only users and developers have a personal credit account. Accounts can go negative down to the configured `overdraft_limit` (default 50 credits, €0.50 at €0.01/credit, customizable by admins via `billing.configure` or the Credits page), so new accounts with zero balance immediately have full access to apps, S3 replica files, scheduled/manual backups, and restores before buying credits.

Compute is metered centrally from NibRunner's monotonic awake counters on each node report (flushed hourly to the ledger, or immediately on stop/upgrade or near the overdraft floor): at size N×, the hourly rate is N credits, and sleeping consumes zero compute credits. S3 requests, egress (`bytes_out`), and replica storage (`current_bytes + noncurrent_bytes`) are settled once per completed UTC day from S3 server access logs and daily S3 Inventory (`kind = 's3'`), while an ephemeral in-RAM estimator on the control plane provides a 15-minute-throttled live estimate for today from node proxy counters. Backup storage accrues daily per ready archive. The Credits page and `me` summary expose `balance`, `available` (`0` while blocked, otherwise `max(0, balance + overdraft_limit*1_000_000)`), `overdraft_limit`, `daily_cost` (recent 7-day average running cost), `awake_rate`, `active_rate`, and `live_s3_today` so the UI displays estimated days left.

| Operation | Role | Input and result |
| --- | --- | --- |
| `billing.get` | User or admin | Balance, available spendable credits (including overdraft), burn summary (`daily_cost`, `awake_rate`, `active_rate`, `live_s3_today`), next credit expiry (`next_expiry_at`, `next_expiry_microcredits` summed across all open lots sharing the earliest expiry date), per-app usage, active credit lots (`lots`), paginated Polar purchase/withdrawal status (`orders`, `orders_total`, `orders_has_more`, controlled by `orders_limit` 1–50 and `orders_offset`), Polar billing packs (`billing`, when Polar is configured), and ledger entries. An administrator may select `account`. Filter with `kind` and search visible app names, IDs or transaction types with `search`. Set `limit` from 1 to 500 (default 100), and page older entries when `has_more` is true with `offset` (0–10000) or by passing the oldest returned ID as `before`. |
| `billing.accounts` | Admin | Account email, balance, blocked state, 30-day S3 spend, disputed flag, and total purchases, paginated with `limit` and `offset`, plus exact `total` and fleet `summary` (`total_accounts`, `blocked_accounts`, `overdraft_accounts`, `disputed_accounts`). Optional `search` searches email, account ID, or Polar `order_id`; optional `status` filters by `blocked`, `overdraft`, `positive`, `paid`, or `disputed`; optional `sort` orders by `email`, `balance_asc`, `blocked`, `s3_30d`, or `purchases_desc`. |
| `billing.buy` | User | Empty input, required request idempotency key. Adds one configured simulated pack in `--fake-aws` development mode and returns the updated balance. A purchase above the cap returns `credit_cap`. Disabled (`409 polar_billing_enabled` when Polar is configured, `503 billing_unavailable` otherwise in production); use `billing.checkout` instead. |
| `billing.checkout` | User | `{pack?, success_url?}` (standalone op). Starts a Polar hosted checkout session for a configured prepaid credit pack (`5eur`, `15eur`, `50eur` or `POLAR_PACKS`) and returns `{checkout_id, checkout_url, pack, amount_cents, currency, environment}`. Polar webhooks are received at `POST /api/drop/webhooks/polar`. |
| `billing.withdraw` | User | `order_id` and `confirm: true` (no reason required). Exercises the 14-day statutory EU/German consumer withdrawal right (§ 355, § 356a BGB) for unused credits of a Polar order (proportional to remaining unused credits under § 357a Abs. 2 BGB), atomically reserves the withdrawal and deducts the held balance before calling Polar (`POST /v1/refunds/`), records the withdrawal in `drop_billing_withdrawals`, and sends an immediate email confirmation (§ 356a Abs. 4 BGB). Purchased credit packs expire FIFO at the end of the 3rd calendar year after the year of purchase (§ 195, § 199 Abs. 1 BGB). |
| `billing.portal` | User | Empty input. Creates a short-lived authenticated Polar Customer Portal URL (`POST /v1/customer-sessions/`) so the customer can view orders and download VAT invoices; the session URL is never stored in the database or events. |
| `billing.adjust` | Admin | `account` and signed `microcredits` (or `target_microcredits` between `-overdraft_limit` and `cap`), required request idempotency key. |
| `billing.configure` | Admin | Supply any subset of integer `pack` (default 500), `cap` (default 10000), `starting` (default 0), `overdraft_limit` (default 50) in whole credits, `default_unfunded_app_limit` (0–10000, default 2), `default_funded_app_limit` (1–10000, default 10), `euro_micros_per_credit` (default 10000, EUR checkout/refund conversion only), and native microcredit resource tariffs: `compute_microcredits_per_unit_hour` (default 1000000 = 1 credit/unit-hour), `s3_class_a_microcredits_per_1k` (default 625000), `s3_class_b_microcredits_per_1k` (default 50000), `s3_egress_microcredits_per_gib` (default 11250000), `s3_storage_microcredits_per_gib_month` (default 2875000), `backup_microcredits_per_gib_month` (default 2875000), and `custom_domain_daily_microcredits` (default 4000000 = 4 credits/day, prepaid daily from positive credits and non-refundable). Omitted fields keep their current values. Changing the default app limits seeds newly created accounts without overwriting existing accounts' personal limits. Also available through admin MCP (`drop_write`) and the Admin Credits UI. |

Retained disk includes every app volume owned by the account, including archived volumes. The app listing's `quota.used` and `quota.limit` are MiB. Creating a new app (`catalog.install`, `builder.build_create`, `backup.restore` with `new_name`, `backup.import_begin` with `product`, `backup.import_apply` with `new_name`) also checks the account's personal soft app limit (`unfunded_app_limit` when `balance <= 0`, `funded_app_limit` when `balance > 0`, returning 409 `app_limit_reached` once reached); `me.credits` and `billing.get` (`state`) expose the same precomputed `app_limit_reached`, `app_limit_message`, `app_limit_next_step` (`add_credits` or `delete_app`), and `min_top_up_label` fields for early feedback across UI, REST API, and MCP; existing apps are never stopped or removed when a funded account's balance later drops to or below €0. When an account reaches `-overdraft_limit`, it becomes `blocked`: Drop places a billing hold on running apps (`desired_state = stopped`), retains all volumes, S3 replicas and backups, continues accruing daily S3 storage charges for remaining S3 files, and blocks new deployments or backups until the user tops up to a strictly positive balance (`> €0.00`). Bringing the balance above €0.00 clears `blocked`, removes holds and resumes held apps without changing releases or volumes; manually archived or stopped apps stay as the owner left them.

## Official Crew and Atlas apps

The official catalog is always active. Use **Releases** in the hosted admin reader to stage, publish and archive releases. All transitions also use the authenticated operation endpoint.

Builders submit one full GitHub commit URL with `builder.submit {commit_url}`. They can submit before creating a private app. The administrator sees pending commits through `catalog.submissions {search?,limit?,offset?}`. An administrator can also enter a commit directly.

1. Review the indicated revision, dependencies, build instructions, manifest requirements and product-specific checks. Build that revision in an isolated environment without production credentials.
2. In **Releases**, click **+ Stage release**, pick an existing catalog app (or enter a new slug for a breaking replacement app such as `crew-v2`), enter the reviewed commit and version, and upload the administrator-built executable. The API is `catalog.upload {commit_url,product,version}` followed by a PUT to its one-time path. Drop checks the bytes and manifest and records the digest, source and uploading administrator. The upload is the administrator's attestation of the build source.
3. Publish with `catalog.publish {sha256,prefix?}`. The first release sets the permanent product prefix. Every published release of a product **must** be forward-compatible with all prior releases of that product: publishing automatically supersedes the previous `Current` release into `Previous` history and enables one-click forward-only **`Upgrade`** for every existing app of that product regardless of how old its installed version is. `catalog.publish` refuses builds that change `http_port`, `hook_port` or managed services relative to prior releases (`409 incompatible_release`); breaking changes ship as a new catalog app. `catalog.archive {sha256}` retires a product's `Current` release without rolling back to an older version.

For large catalogs (1,000+ apps × 1,000+ releases), the reader and operators use paginated directory operations:

- `catalog.apps {search?,status?,sort?,limit?,offset?}` pages catalog apps (`active`, `staged`, `retired` and install/upgrade counts are admin-only; non-admins see active catalog apps only). Supports `sort=order` to inspect editorial catalog card order; admin results also include raw `listing` overrides and `manifest_defaults`.
- `catalog.releases {product?,state?,search?,limit?,offset?}` (admin-only) pages release history for one product or globally across all products (`state`: `in_use`, `staged`, `current`, `previous`, `all`), with live running-install counts per release and, for single-product queries, the product's `listing`, `manifest_defaults`, and `resolved` card metadata.
- `catalog.listing_set {product, display_name?, category?, tagline?, description?, highlights?, docs_url?, icon?, badge?, sort_order?, create_notice?, custom_domain_notice?, custom_domain_placeholder?, public_deeplink?, reset?}` (admin-only, MCP `drop_write`, also allowed for `demo_admin` in Enterprise Demo) creates, partially updates, or resets (`reset: true`) the runtime presentation metadata for a catalog product that has at least one staged or published release. Enforces plain-text limits, `https://`-only `docs_url`, and the named icon preset allowlist (`brand:*` and curated `lucide:*`).
- `catalog.listings_import {schema?, listings, only_existing?, overwrite?}` (admin-only, MCP `drop_write`) imports a portable `drop.catalog-listings/v1` JSON bundle (such as the `catalog-listings.json` release artifact or an export from another Drop instance). Defaults to `only_existing: true` (skips slugs without a staged/published release) and `overwrite: false` (preserves cards already customized by an admin), returning `{schema, applied, skipped, applied_count, skipped_count}`.
- `catalog.list {product?,search?,limit?,offset?,all_versions?,include_archived?}` remains available for customers, MCP (`drop_read what=catalog`), and single-product upgrade checks (`{product}`), returning resolved card presentation fields ordered by `sort_order ASC, published DESC, product ASC`.

`catalog.install` optionally accepts `sha256` to pin a published version of the selected product. For an archived digest, also pass `allow_archived:true`. An unavailable digest returns an error. Omitting the digest installs the latest active version.

Official apps suspend automatically and wake on HTTP requests. Manual `app.start` and `app.stop` return 403 for an official app.

Customers use `catalog.list`, `catalog.install {product,name,multiplier?}` (defaults to the selected release’s manifest minimum when omitted),
`app.resize {app,multiplier}` and `app.upgrade {app,sha256}`. Administrators can also force-upgrade any active, non-private official catalog app forward to the current release on behalf of its owner with `catalog.upgrade_app {app,sha256?}` (preserving volume, hostname, and `desired_state`, enforcing forward-only manifest/port/service compatibility and disk-resize/restore/move guards, and recording an audit event with both the admin actor and the affected app owner).
Every catalog release supports 1×–8× compute. Manifest resource values guide the recommendation. Creating, resizing and upgrading an app accept any of the eight tiers, subject to node RAM/disk capacity and safe disk resizing. Each unit provides a hard limit of 256 MiB memory and 2 GiB persistent disk plus a 1× proportional CPU share (bursting up to 1 vCPU for 1×–4× or 2 vCPU for 5×–8×), independently of the legacy per-account disk quota. On a node reporting `localVolumeResize`, a change of disk size creates a durable resize request. Drop reserves the target resources on that placement while serving and metering the current allocation. The node fences traffic during maintenance. A matching successful receipt applies the new allocation; a refusal keeps the original disk and allocation. Older nodes support compute-only upgrades and refuse a downgrade that needs a smaller disk. A fresh guest filesystem measurement can explain when the data already exceeds the selected tier. Publication affects
new apps immediately. Existing apps install only the specific
version their owner accepts. A matching healthy node report confirms the
installed version. Failed deployments can retry the same target; a failed
migration never selects an older executable to open the migrated volume.

Hosted admins use `user.directory` to page a combined directory of signed-in
accounts, verified waitlist entries and invitations, with exact `total` and fleet
`summary` counts (`total`, `active`, `waiting`, `invited`, `suspended`, `revoked`,
`expired`). Search accepts an email substring or account ID. Filters cover
account status, role, presence of apps, and credit state (`positive`, `negative`
for overdraft, or `none`). Optional `sort` orders by `newest` (default),
`oldest`, `email`, `apps_desc`, `credits_asc`, or `credits_desc`. Waiting is a directory status. The response includes `activation_paused` and `waitlist_enabled`. Admins can toggle the waitlist between invite-only (`waitlist_enabled: true`) and open email sign-in (`waitlist_enabled: false`) via `waitlist.configure`, admin MCP (`drop_write`), or the Users page; when disabled, anyone with a valid email can sign in with a 6-digit code (accepting Beta Terms when enabled) and receives a `user` account without an invitation. When enrollment requires terms and the legal settings are incomplete, the Users page warns admins that invitees cannot activate their accounts.

## App backups and scheduled webhooks

Owners can enable scheduled backups for any active app (official catalog or private custom build) whose manifest declares a `hook_port` and optional capability `platform_backup_v1`. An archive may occupy up to `min(app.disk_mib, 5 GiB)` (streamed directly between the node agent and S3 via short-lived presigned URLs). The platform retains backups for seven days from capture. Deleting the source app leaves its backups available until expiry.

| Operation | Input | Result |
| --- | --- | --- |
| `backup.list` | `{}` | Owner's eligible apps, current policies (including `cron_expr` and `timezone`), backups, transfer jobs and storage price. Timestamps are Unix seconds. |
| `backup.configure` | `app`, `enabled`, `cron_expr?`, `timezone?` | Enables or disables scheduled backups. Defaults to daily capture (`0 3 * * *` UTC) or accepts a 5-field cron expression and IANA timezone. |
| `backup.create` | `app` | Queues an immediate capture for an enrolled app. |
| `backup.restore` | `backup`, `new_name` | Creates a new app at the captured release and compute size, then queues import. |
| `backup.restore` | `backup`, `same_app` | Replaces the contents of the original app. Supply the original app’s exact slug as confirmation. The installed target release must match the captured release. |
| `backup.job_cancel` | `job` | Cancels a pending backup restore job owned by the caller. |
| `backup.delete` | `backup` | Permanently deletes a ready or failed backup owned by the caller (refused while a capture or restore job is pending), settles accrued storage billing and purges the stored archive. |
| `backup.import_begin` | `product`, `bytes`, `multiplier?` | Reserves an external portable backup import (up to 4 active uploads per account) and returns a one-time presigned S3 upload URL (`OnceResult`). |
| `backup.import_apply` | `backup`, `new_name` or `same_app`, `multiplier?` | Verifies the uploaded ZIP archive's size and `drop-backup.json` manifest before opening the transaction, marks the backup ready (starting storage billing), and queues restore into a new or existing app. |
| `backup.download_link` | `backup` | Issues a short-lived out-of-band download URL (`OnceResult`; direct presigned S3 GET or fallback `/api/drop/backup-download/<token>`) with `filename`, `bytes`, `sha256`, `expires_at`, and `example` curl command for a ready backup owned by the caller. |

For a queued capture or restore, the response includes `app`, `backup` and `job`. Supply an idempotency key when retrying these operations. Follow the job in `backup.list`; restoration completes after the guest confirms the restored data is live. To export a ready copy, GET `/api/drop/backups/{backup}/download` with the owning account's authorization header (returns a `303 See Other` presigned S3 redirect by default, or `{url, filename}` JSON when `?presign=1` or `Accept: application/json` is sent). A failed capture never becomes downloadable.

Apps whose manifest declares a `hook_port` and optional capability `cron_webhook_v1` also support up to 10 scheduled HTTP webhooks per app (delivered to `POST /control/cron` over host→guest vsock `51008`, waking sleeping apps automatically).

| Operation | Input | Result |
| --- | --- | --- |
| `schedule.list` | `app?` | Owner's `cron_webhook_v1`-eligible apps, cron schedules (with next 3 planned runs) and recent run history. |
| `schedule.create` | `app`, `name`, `cron_expr`, `timezone?`, `job?`, `params?`, `timeout_sec?`, `enabled?` | Creates a cron webhook schedule (5-field cron + `@hourly`/`@daily`/`@weekly`/`@monthly` + IANA timezone; minimum interval 1m funded / 5m default; JSON `params` up to 4 KiB; `timeout_sec` 1–300, default 60). |
| `schedule.update` | `schedule`, `cron_expr?`, `timezone?`, `job?`, `params?`, `timeout_sec?`, `enabled?` | Updates an existing cron schedule and recomputes `next_at`. |
| `schedule.delete` | `schedule` | Deletes the cron schedule and cancels pending runs. |
| `schedule.run` | `schedule` | Queues an immediate manual webhook execution and wakes the target node agent via `nodes.job_seq`. |
| `inbox.list` | `app?`, `kind?`, `limit?`, `offset?` | Zero-wake read of the caller's cached `action_inbox_v1` approvals, `needs_attention` runs, and recent failed runs (`counts`, `items`, `apps`, `has_more`). |
| `inbox.sync` | `app?` | Queues live `inbox_sync` refresh job(s) across one or all of the caller's `action_inbox_v1` apps. |
| `inbox.act` | `app`, `item_id`, `kind`, `action`, `comment?` | Applies an inline action (`approve`, `reject`, `replay`, or `cancel`) with idempotency key support, server-enforced `actor_email`, and immediate cache reconciliation. |
