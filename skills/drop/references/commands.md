# Commands

`drop` below means the command line given in SKILL.md (the absolute binary path with `--db`, talking to a hosted server running on this machine through its private socket). Output is JSON on standard output (`--pretty` indents it); errors go to standard error. Exit codes: 0 ok, 1 HTTP or transport error, 2 usage, 4 conflict (HTTP 409). Never paste tokens, codes or passwords into examples or files.

## app

```sh
drop app list [--all] [--archived] [--limit N]
drop app show APP
drop app status APP
drop app set APP [--name NAME] [--sign-in-email enabled|disabled] [--replica-sync-interval 10s] [...]
drop app env APP KEY=VALUE|-KEY ...
drop app start|stop|archive|restore APP
```

APP is an app's id or slug; another account's app is "not found" (exit 1).

- Apps are created from the catalog (`drop op catalog.install '{"product":"crew","name":"My Crew","multiplier":4}'`) or by developers from an inspected `--drop-manifest` executable (`developer.build_upload` / `developer.build_import` + `developer.build_create`).
- An app: `id`, `name`, `slug`, `owner`, `owner_email`, `product`, `target_sha256`, `installed_version`, `developer_private`, `nib_app_id` (`d-<id>`), `volume_id`, `hostname` (`SLUG.<app domain>`), `desired_state`, `idle_timeout_ms`, `vcpu`, `memory_mib`, `disk_mib`, `http_port`, `hook_port`, `executable_name`, `args`, `env` (plain values only), `health_kind`, `health_path`, `deployment_seq`, `deployment_id`, `current_release`, `archived`, `archived_at`, `created`, `updated`.
- `app list` prints `{"apps", "has_more", "quota"}` newest first; `quota` is retained disk MiB `{"used", "limit", "unlimited"}`. `--archived` lists archived apps; `--all` (admins) every account's.
- `app set` prints `{"app", "deployment_bumped"}`; the slug never changes. `app env` sets `KEY=VALUE` and removes `-KEY` (plain values only; never put passwords or keys there).
- `app archive` stops an app and retains its volume; writes to an archived app exit 4 (`app_archived`). Permanent deletion requires `app.delete` with the immutable app ID and exact typed slug.

## secret

```sh
drop secret list APP
printf '%s' "$VALUE" | drop secret set APP NAME
drop secret delete APP NAME
```

- `secret set` reads the value (1-4096 bytes; one trailing newline removed) from standard input only, stores it in the secret store as a new version and starts a new deployment. Prints `{"secret", "deployment_bumped", "deployment_id"}`.
- A secret: `name`, `version`, `length`, `set_via` (`ui` or `mcp`), `updated_by`, `updated`. No command, operation or log ever returns a value.
- `secret delete` removes the secret from the app, bumps the deployment and queues SSM deletion.

## release

```sh
drop release list APP [--limit N]
drop release upload APP FILE [--activate] [--note TEXT]
drop release deploy APP RELEASE_ID
```

- For custom developer apps, `release upload` requests a one-time link (`developer.upload_link`, valid 15 minutes) and uploads a static linux/amd64 ELF executable (up to 90 MiB). `--activate` deploys it immediately. `release deploy` calls `developer.deploy`.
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
drop node set-pool NODE shared|owner|""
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
