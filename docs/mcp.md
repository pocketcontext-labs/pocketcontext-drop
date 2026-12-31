# Connect an assistant with MCP

Hosted Drop offers a remote Model Context Protocol (MCP) endpoint at `https://HOST/mcp`, with OAuth (automatic client registration, S256 PKCE, endpoint-bound tokens). It is part of hosted mode ([Hosting](hosting.md)): `serve --hosted` requires `--mcp`. The MCP and OAuth implementation comes from pocketcontext-core.

## Tools

Drop has exactly two tools, `drop_read` and `drop_write` (decision 11). Both act with the account that approved the connection and reach Drop only through its operation route, `POST /api/drop/op` ([Operations](ops.md)), in-process: the server checks the account, its role and ownership on every call, exactly as for the reader and the CLI. No tool runs shell commands, reads host files or administers the server. Future features add operations or `what` values, not tools; a new tool needs the owner's approval.

Each MCP request reads `GET /api/drop/me` with the caller’s token and selects the tool descriptions and schemas for the account role. Custom app deployment requires the builder role. An existing OAuth connection picks up a grant or revocation on its next request. The API checks the current account again when executing the operation.

### drop_read

`drop_read {what, app?, all?, archived?, limit?, offset?}`, annotated `readOnlyHint`. Each `what` is one read operation (the table `dropReads` in `internal/client/drop_mcp.go`); `app` is an app's id or slug, `archived: true` lists archived apps, `all: true` (exposed only to admins) asks for admins' everyone-wide lists, and lists page with `limit` (1-500, default 100) and `offset` and answer `has_more`. An argument the operation does not take, or a missing required one, is refused before any call.

The table describes builder and admin results. Users see catalog product names and compact card metadata (`products` plus `apps: [{product, display_name, category, tagline, docs_url}]`), app identity and address (including `action_inbox_supported` and `inbox_open_count`), current runtime state, their account, credit balance/ledger, Action Inbox, schedules and backups.

| `what` | Operation access | Operation | Reads |
| --- | --- | --- | --- |
| `me` | user | `me` | the account: email, role, admin, owner |
| `catalog` | user | `catalog.list` | published catalog releases |
| `catalog_apps` | user | `catalog.apps` | catalog apps directory with status, staged counts, active installs, behind counts and summary (developers and admins) |
| `apps` | user | `app.list` | the caller's apps and disk quota; `archived` for archived apps; `all` (admins) everyone's |
| `app` | user | `app.get` | one app (`app`) with its secret names |
| `releases` | user | `release.list` | an app's releases (`app`) |
| `secrets` | user | `secret.list` | an app's secrets (`app`): `name`, `length`, `updated`, `set_via` only |
| `backups` | user | `backup.list` | portable app backup schedules, archives and jobs |
| `custom_domain` | user | `custom_domain.get` | an app's custom domain configuration, DNS records and validation state |
| `schedules` | user | `schedule.list` | cron webhook schedules and recent runs |
| `inbox` | user | `inbox.list` | cached unified Action Inbox (approvals, needs-attention runs, recent failed runs) across `action_inbox_v1` apps (`app`, `kind`, `limit`, `offset` optional; zero-wake) |
| `credits` | user | `billing.get` | credit balance, personal app limits, daily burn, orders, and ledger entries (admins pass `account` to inspect a customer's account) |
| `usage` | user | `usage.get` | an app's S3 usage (`app`): the last 24 hours by hour, the month to date against its soft and hard limits, stored bytes and an estimated cost |
| `status` | user | `app.status` | an app's runtime status (`app`): phase, message, deployment, restarts; the node's name for admins |
| `deletions` | user | `app.deletions` | app deletion receipts (`app` optional; admins can look up any receipt by immutable app ID) |
| `events` | user | `event.list` | events of the caller's apps or of one app (`app`); `all` (admins) every event |
| `support_tickets` | user | `support.list` | your support tickets (or every account's with `all: true` for admins) |
| `support_ticket` | user | `support.get` | one support ticket and its conversation thread (`ticket`) |
| `support_diagnostics` | user | `support.diagnostics` | metadata-only diagnostic snapshot for an app |
| `push` | user | `push.status` | Web Push (VAPID) enabled state, public key, role-scoped available topics, and registered devices (endpoint host only; never raw URLs, `p256dh`, `auth`, or private key) |
| `users` | admin | `user.list` | every account with role, suspension and personal app limits |
| `app_directory` | admin | `app.directory` | search, filter, sort, and paginate all catalog and custom apps across accounts with live phase, node, open incident counts, and fleet summary (`search`, `category`, `status`, `product`, `node`, `owner`, `sort`, `limit`, `offset`) |
| `invites` | admin | `invite.list` | invites and their state |
| `waitlist` | admin | `waitlist.list` | verified waitlist entries and their invite state |
| `nodes` | admin | `node.list` | nodes (hosts): state, online, desired_seq, capacity and app count |
| `control_plane` | admin | `control_plane.status` | control-plane health and observability (version, uptime, host RAM/disk, SQLite/WAL, Litestream barrier, SSE/wake clients, subsystems) |
| `catalog_releases` | admin | `catalog.releases` | catalog releases across one product or all products (staged, current, previous) |
| `catalog_submissions` | admin | `catalog.submissions` | pending developer GitHub commit submissions for catalog review |
| `billing_accounts` | admin | `billing.accounts` | customer credit accounts, personal app limits, fleet summary, and credit settings including `overdraft_limit` and default app limits |
| `waitlist_settings` | admin | `waitlist.settings` | whether the waitlist is enabled (invite-only) or disabled (open email sign-in) |
| `incidents` | developer / admin | `incident.list` | detected platform, storage/S3, and runtime incidents (developers see only their own `origin="custom"` incidents with `node`/`node_name` omitted; admins default to `origin="managed"` and may filter by `origin=managed|custom|all|platform|catalog` and `node`, with `custom_open`/`custom_critical` summary counts) |
| `private_build` | developer | `builder.build_status` | whether a one-time custom build upload link is pending and your latest inspected custom executable ready for `builder.build_create` |
| `wake_status` | admin | `wake.status` | admin `wake_stream_v1` SSE doorbell status and active subscriber counts |
| `wake_webhook` | admin | `wake_webhook.status` | admin outbound wake webhook status (never exposes secrets) |

A `what` whose operation is not registered yet stays listed, marked "(not available yet)" in the description, and answers `not_available`. Registering the operation under that name, as a read, makes it work with no MCP change.

Every `drop_read` response that may contain customer, stranger, tenant-app, or external runtime text (`support_ticket`, `support_tickets`, `support_diagnostics`, `incidents`, `status`, `inbox`, `app`, `apps`, `app_directory`, `events`, `backups`, `schedules`, `releases`, `waitlist`, `catalog_submissions`) carries a leading `_trust_boundary` JSON object (`nonce`, `untrusted_fields`, `rule`) without mutating existing field values; `support_ticket` messages also carry `"untrusted_user_input": true|false` so staff replies and internal notes remain distinct from customer messages. Pure platform-metadata reads (`me`, `nodes`, `control_plane`, `secrets`, `usage`, `credits`) omit `_trust_boundary`.

### drop_write

`drop_write {op, input?, idempotency_key?}`, annotated `destructiveHint` (the enum includes `app.stop` and `secret.delete`): a thin pass-through to `POST /api/drop/op`. `op` is an enum of the caller's operations, `input` the operation's object (default `{}`), and `idempotency_key` replays the first result of a retried write for 24 hours (`secret.set` ignores keys). The answer is `{op, result, replayed?}`.

The op enum and the op table in the tool description (name, role, input signature such as `{app, name?, env?: {set?, unset?}}` and summary) are generated from the registry in `internal/dropapi`: the operations whose `Spec` has `MCP: true`, filtered to the role and capabilities of the account. `TestMCPWriteTableMatchesRegistry` checks the enum and table against the registry, and `TestMCPWriteOpsFollowTicket` checks the set against decision 11's list:

- users: create a catalog app with `catalog.install {product,name}`, rename an app with `app.rename {app,name}`, upgrade forward with `app.upgrade {app,sha256}`, permanently delete their own app with `app.delete {app,confirm_slug}` after explicit confirmation, manage backups with `backup.configure`, `backup.create`, `backup.restore`, `backup.job_cancel`, `backup.delete`, `backup.import_begin`, `backup.import_apply`, `backup.download_link`, manage cron schedules with `schedule.create`, `schedule.update`, `schedule.delete`, `schedule.run`, triage their Action Inbox with `inbox.sync` and `inbox.act`, manage custom domains with `custom_domain.set`, `custom_domain.check`, `custom_domain.delete`, manage support tickets with `support.create`, `support.reply`, `support.update`, and manage Web Push subscriptions with `push.subscribe`, `push.unsubscribe`, `push.test`;
- developers: user operations, release selection, resizing, upgrades, custom apps (including build inspection, custom app creation and release submission), and acknowledging/resolving their own custom-app incidents with `incident.update`;
- admins: `app.delete`, `app.suspend`, `billing.adjust`, `billing.reconcile_polar`, `billing.configure`, `catalog.upload`, `catalog.publish`, `catalog.listing_set`, `catalog.listings_import`, `catalog.archive`, `catalog.upgrade_app`, `catalog.approve`, `catalog.revoke`, `invite.create`, `invite.revoke`, `user.set`, `waitlist.configure`, `waitlist.invite`, `waitlist.resend`, `waitlist.revoke`, `node.create`, `node.rotate_secret`, `node.set_state`, `node.delete`, `node.evacuate`, `placement.set`, `placement.clear`, `support.reply`, `support.update`, `incident.update`, `push.subscribe`, `push.unsubscribe`, `push.test`.
- Metered Enterprise mode (`DROP_EDITION=enterprise`, `DROP_EDITION=enterprise_demo`, or `DROP_BILLING_MODE=metered`): prepaid wallet and Polar checkout operations (`billing.buy`, `billing.checkout`, `billing.withdraw`, `billing.portal`, `billing.adjust`, `billing.reconcile_polar`) are hidden from MCP `drop_write` and rejected server-side; `drop_read` (`what=me`, `what=credits`, `what=billing_accounts`) reports pure credit consumption (`usage_today`, `usage_30d`, `usage_total`) and app quotas without balances or top-up prompts.
- Drop Enterprise Demo (`DROP_EDITION=enterprise_demo` only): corporate JIT accounts also see `demo.set_role {role}` across `user`, `builder` and `admin` roles to switch roles without revoking their OAuth session; `demo_admin` accounts have infrastructure and global configuration operations (`node.create`, `node.delete`, `node.evacuate`, `node.rotate_secret`, `node.set_state`, `waitlist.configure`, `billing.configure`, `billing.reconcile_polar`) hidden and blocked server-side while retaining governance operations (`app.directory`, `app.suspend`, `user.directory`, `incidents`, `catalog.*`, `support.*`).

Every operation on these lists is registered (`node.create` and `node.rotate_secret` return a node's agent password once: it passes through the conversation, so the instructions ask admins to hand it only to whoever installs the agent). Reads sent to `drop_write` are refused (use `drop_read`), and so are operations not offered through MCP (`app.archive`, `app.restore`).

### Test a custom app

1. Call `drop_read` with `{"what":"me"}`. Check that the account role is `builder`.
2. For a local executable or a tar.gz archive containing one Linux amd64 executable (up to 512 MiB), call `builder.build_upload {}` and PUT the bytes to the one-time URL outside the conversation (single PUT up to 90 MiB, chunked `Content-Range` PUTs up to 512 MiB, or the `direct_upload` S3 presigned URL followed by `builder.build_complete {upload_id}`). For a public HTTPS download, call `builder.build_import {"url":"…"}`. Both paths inspect the executable inside the archive and return its digest for creation. The executable must implement `--drop-manifest`. For subsequent releases on an existing custom app, `builder.upload_link` follows the same pattern (single PUT, chunked `Content-Range`, or `direct_upload` followed by `builder.upload_complete {upload_id}`).
3. Read the inspected product, version, recommended multiplier and SHA-256. Select a size from 1× through 8×. Drop obtains the runtime settings from the executable’s `--drop-manifest`.
4. Call `builder.build_create {"sha256":"DIGEST","name":"Upgrade test","multiplier":4}` with a stable idempotency key. Read the returned app ID and hostname. Custom instances receive a generated `dev-` prefix. Visit the HTTPS root of the returned hostname to open the app. Use `drop_read` with `{"what":"status","app":"APP_ID"}` to follow deployment (for developer-private apps, the owner's status also includes `log_tail` with up to 1024 bytes of secret-redacted stdout/stderr from the active deployment).
5. To push a subsequent iteration onto the same custom app without any Git commit, call `builder.upload_link {"app":"APP_ID","activate":true}` and PUT the rebuilt Linux amd64 executable to the returned one-time URL: Drop inspects `--drop-manifest`, seals the release, and activates the new deployment immediately.

Developer operations remain available when the catalog is active. Publishing a custom build to the catalog requires a separate admin review.

### Errors

A refused call is a tool error whose text is `{"error": {"status", "code", "message", "field"}}`: the server's status, stable code and message (for example 404 `not_found` for another account's app, 403 `forbidden` for an admin operation from a user), or a local `invalid_arguments`, `not_available`, `limit_exceeded` or `timeout`. A protocol error of `tools/call` (an unknown tool, malformed arguments) has a fixed message.

### Secrets (decision 9)

`secret.set` through `drop_write` is write-only. The tool marks its in-process request with `dropserver.WithVia(req, "mcp")`, so the secret's `set_via` is `mcp` and the reader marks it "Set through MCP" with Replace. The value passes through the assistant's conversation, which the `drop_write` description and the server instructions say, preferring the reader's Env & secrets tab. It never comes back: results keep only a secret's `name`, `length`, `updated` and `set_via` (`drop_read what=secrets`, `what=app` and the `secret.set` result alike); tool errors carry only Drop's own error fields, which never quote an input; tools decode their own arguments, so no argument is echoed in an error; and the observe diagnostics hold only fixed labels. `TestMCPSecretSentinel` sets a random value through MCP, along with refusals, argument errors and a failing store whose error echoes the value, and checks that it appears in no MCP answer, no diagnostic line, no log line and no database table.

## Diagnostics

Each MCP request writes metadata-only JSON lines to standard error (pocketcontext-core `mcpobserve`): method, tool (`drop_read`, `drop_write` or `unknown`), outcome, a fixed reason, the API route label (`/api/drop/op` only), status, counts and durations. The lists are `droppolicy.Observe`. No argument, input, result or error message is ever logged.

## Connect and consent

1. Sign in to the hosted reader in the browser profile that will approve the connection.
2. Copy the address from the reader's Connect page and add it as a custom MCP server in the assistant's connector settings. Leave manual client credentials empty.
3. The assistant opens Drop's consent page. If you are not signed in there, Log in returns you to it after the email sign-in. Approve the request.

A grant belongs to the account that approved it and gets only what that account may do. Each account may hold 10 connections; accounts other than the owner stop short of the instance limits, so the owner can always connect.

### Multiple accounts in URL-keyed clients

Some MCP clients (such as Antigravity and Claude.ai custom connectors) store only one OAuth token per server URL. To connect more than one Drop account concurrently from those clients, append any opaque single-segment label to the MCP address — for example `https://HOST/mcp/work` and `https://HOST/mcp/personal` (1–32 characters, lowercase ASCII letters, digits, and hyphens, starting with a letter or digit). Each alias exposes its own RFC 9728 protected resource metadata at `https://HOST/.well-known/oauth-protected-resource/mcp/<label>`. The label only separates client token slots and never grants or changes account permissions.

## Native desktop clients

Native clients can register HTTP callbacks on literal `127.0.0.1`, `[::1]` or exactly `localhost` with their chosen port, and private schemes based on a reversed domain, such as `com.example.app:/oauth/callback`. Other public callbacks must use HTTPS. For an intended client that needs a legacy native scheme, set `DROP_MCP_REDIRECT_EXCEPTIONS` to a JSON array of exact callback URIs in the private service configuration and restart. Malformed values fail startup.

## Operate and revoke

OAuth state is machine-local in the private cache, separate from the database. The reader's Connect page lists the account's connected apps and disconnects one (its tokens stop working at once); a browser visit to `/oauth/connections` leads there.

Read `what: "catalog"` to discover products. Drop chooses the current release and the recommended resources for an ordinary user's install. Developers can supply a release digest and a 1–8 multiplier, resize an app, or install a reviewed upgrade. Use a stable idempotency key when retrying an operation.

Use `drop_read` with `what: "backups"` to list your portable Crew archives, schedules and recent jobs. The authenticated download route delivers archive bytes directly to the owner.
