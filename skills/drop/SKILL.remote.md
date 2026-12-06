---
name: drop
description: Create and configure apps and their secrets in Drop, inspect status and usage, read events, and invite people and manage accounts, releases and nodes as an admin, through Drop's two MCP tools (drop_read, drop_write) on a hosted Drop. Use for any Drop operation.
---

# Drop (hosted MCP)

When this assistant has Drop's MCP connector (a hosted Drop at `https://HOST/mcp`, added by the user and approved in their browser; you cannot approve it for them), it has exactly two tools, acting with the account that approved the connection:

- `drop_read {what, app?, all?, archived?, limit?, offset?}` reads: start with `what: "me"`, then `catalog`, `apps`, `app`, `releases`, `secrets`, `backups`, `schedules`, `credits`, `status`, `usage`, `events`; admins also `users`, `invites` and `nodes`.
- `drop_write {op, input, idempotency_key?}` calls one of Drop's operations, filtered to the account's role. Reuse the same `idempotency_key` when retrying a write whose result you did not see.

The official catalog is always active. Read `what: "catalog"` and use `catalog.install {product, name}` (or with `multiplier` for developers) for Crew, Atlas or other published products (1–8, recommended 4, 1 credit per unit per awake hour). Upgrade forward on the owner's selection through `app.upgrade {app, sha256}`, manage backups (`backup.*`) and cron schedules (`schedule.*`), and resize through `app.resize` (developers).

Developers can also inspect a custom `--drop-manifest` executable (`developer.build_upload` or `developer.build_import`), create a custom app (`developer.build_create`), deploy updates (`developer.upload_link`, `developer.deploy`), and submit a reviewed GitHub commit (`developer.submit`).

Prefer that the user sets secrets in Drop's reader; use `secret.set` only when the user gives you the value for that purpose and never repeat it. Details: [commands](references/commands.md).
