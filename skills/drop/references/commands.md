# Commands

`drop` below means the command line given in SKILL.md (the absolute binary path with `--db`, talking to a hosted server running on this machine through its private socket). Output is JSON on standard output (`--pretty` indents it); errors go to standard error. Exit codes: 0 ok, 1 HTTP or transport error, 2 usage, 4 conflict (HTTP 409). Never paste tokens, codes or passwords into examples or files.

## app

```sh
drop app list [--all] [--archived] [--limit N]
drop app show APP
drop app status APP
drop app delete APP_ID --confirm-slug SLUG
```

APP is an app's id or slug; another account's app is "not found" (exit 1). The host-local CLI acts as the instance owner/admin; tenant app configuration (`app.set`, `app.start`/`app.stop`, `secret.set`/`secret.delete`) is performed by account owners in the web reader or MCP.

- Apps are created from the catalog (`catalog.install`) or by developers from an inspected `--drop-manifest` executable (`developer.build_upload` / `developer.build_import` + `developer.build_create`).
- An app: `id`, `name`, `slug`, `owner`, `owner_email`, `product`, `target_sha256`, `installed_version`, `developer_private`, `nib_app_id` (`d-<id>`), `volume_id`, `hostname` (`SLUG.<app domain>`), `desired_state`, `idle_timeout_ms`, `vcpu`, `memory_mib`, `disk_mib`, `http_port`, `hook_port`, `executable_name`, `args`, `env` (plain values only), `health_kind`, `health_path`, `deployment_seq`, `deployment_id`, `current_release`, `archived`, `archived_at`, `created`, `updated`.
- `app list` prints `{"apps", "has_more", "quota"}` newest first; `quota` is retained disk MiB `{"used", "limit", "unlimited"}`. `--archived` lists archived apps; `--all` (admins) every account's.
- `app delete` permanently removes an app after confirming its exact slug (`app.delete`).

## secret

```sh
drop secret list APP
```

- A secret: `name`, `version`, `length`, `set_via` (`ui` or `mcp`), `updated_by`, `updated`. No command, operation or log ever returns a value. Setting or deleting secrets belongs to the app's owner via the web reader or developer MCP.

## release

```sh
drop release list APP [--limit N]
```

- For custom developer apps, uploads go through `developer.upload_link` and `developer.deploy` (or the web reader / developer MCP).
- For catalog apps, admins browse and filter apps/releases through `catalog.apps` and `catalog.releases`, stage and publish forward-compatible releases through `catalog.upload` and `catalog.publish`, and retire a current release with `catalog.archive`; owners upgrade forward from any prior version through `app.upgrade`.

## Invites and accounts (admins)

```sh
drop invite create friend@example.com [--role user|developer|admin] [--expires-days N]
drop invite list [--state all|open] [--limit N]
drop invite revoke INVITE_ID
drop user list [--limit N]
drop user set USER_ID|EMAIL [--role user|developer] [--suspend | --unsuspend]
```

- `invite create` lower-cases the address (plain ASCII, at most 254 characters); role `user` by default, valid 7 days (1-30). Prints `{"invite", "sign_in_url"}`; Drop emails admin invitations; share customer invitation links directly. An address with an account (`account_exists`) or an open invite (`invite_exists`) exits 4.
- An invite has `id`, `email`, `role`, `state` (`open`, `used`, `revoked` or `expired`), `invited_by`, `expires_at`, `used_at`, `used_by`, `revoked_at`, `created`.
- An account has `id`, `email`, `role`, `suspended`, `owner`, `signed_in`, `invited_by`, `created`. Suspending ends the account's sessions at once. Nobody changes their own role or suspension, and the owner is always an unsuspended admin.

## Nodes and placement (admins)

```sh
drop node list
drop node create NAME --host-id HOST_ID
drop node rotate-secret NODE
drop node set-state NODE active|draining|disabled
drop node evacuate NODE [--to TARGET] [--dry-run] [--emergency --confirm-node NAME --confirm-fenced]
drop node delete NODE --confirm-name NAME
drop place APP NODE
drop place APP --clear
```

## usage

- `usage show APP` prints `{app, month, hourly, month_to_date, stored, limits, estimate, exceeded, metered}`.
- `usage limits APP [--requests-a N] [--requests-b N] [--bytes-out BYTES] [--stored-bytes BYTES] [--reset]` (admins) overrides an app's monthly soft limits; hard limits are ten times these.
- `usage collect` (admins) reads new S3 usage logs now.

## op

```sh
drop op me
drop op catalog.list
drop op invite.list '{"state":"open"}'
printf '%s' "$INPUT_JSON" | drop op invite.create - --idempotency-key "$KEY"
```

Calls one operation (`POST /api/drop/op`) with a JSON object as input and prints its result. Reuse `--idempotency-key` when retrying a write whose result you did not see (`secret.set` ignores keys).

## App backups

Use `drop_read` with `what: "backups"` for eligible Crew apps, enrolled schedules, backup archives and restore progress. Use `drop_write` with `backup.configure`, `backup.create` or `backup.restore`. Restoring into a new app takes `backup` and `new_name`. An in-place restore takes `backup` and `same_app` equal to the original app slug and replaces that app's data. Obtain explicit user direction before an in-place restore.
