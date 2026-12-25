# Agent API

What a node's agent (`drop agent`, milestone M9) uses to talk to the Drop server: sign-in as its node, a realtime wake-up, the full desired document and the report. The wire types are `internal/dropapi/agent.go`; the server side is `internal/dropserver/agent_routes.go`, `desired.go`, `seq.go`, `reports.go` and `heartbeat.go`. `tests/fake_agent.py` implements the contract in Python and `tests/e2e.py` runs it against the real binary with `--fake-aws`.

## Transport

The agent runs on the host, beside the server, and speaks plain HTTP to the hosted listener (for example `DROP_AGENT_SERVER=http://127.0.0.1:8100`). Hosted mode checks the `Host` header exactly, so every request sends `Host: <the Drop domain>` (`DROP_AGENT_HOST`) and no `Origin` header. Every route below is on the hosted allowlist (`droppolicy.PublicRoute`, golden table `internal/droppolicy/testdata/public_routes.json`); nothing else is reachable with a node token.

## Nodes and credentials

An admin adds a node with `node.create {name, host_id}` (`drop node create NAME --host-id HOST_ID`, the reader's `#/admin/nodes`, or MCP `drop_write`). The answer `{node, password, identity, collection}` shows a generated 40-character password once (never stored for replay or written to an event); `node.rotate_secret` replaces it the same way. `host_id` is nibrunner's `hostId` from `reported.json`. Node states: `active` (takes placements), `draining` (keeps its apps and keeps being served, takes no new ones), `disabled` (cannot sign in; its current tokens end at once).

A node is an auth record of the `nodes` collection, never a `users` account. Its token reaches only the agent routes, its own `nodes` record and its own `placements`; `POST /api/drop/op` and `GET /api/drop/me` answer 403 `forbidden`; every other collection rule refuses it.

## Sign-in

| Request | Answer |
| --- | --- |
| `POST /api/collections/nodes/auth-with-password` `{"identity": "<node name>", "password": "<node secret>"}` | 200 `{token, record}` (`record.id` is the node id, `record.collectionName` `nodes`); 400 wrong name or password; 403 a disabled node |
| `POST /api/collections/nodes/auth-refresh` with `Authorization: <token>` | 200 `{token, record}`; 401 when the token is invalid or ended |

Tokens last 3600 s: refresh every 30 minutes. A 401 on any route means sign in again (with backoff); a 400 on sign-in means the password is wrong (rotated) and a 403 that the node is disabled: keep the current `desired.json` and retry slowly. The sign-in routes take bodies of at most 16 KiB and each client address gets 10 requests at once over both routes, then one every 6 seconds (429 `rate_limited`, `Retry-After`); PocketBase's own auth limit (2 password sign-ins per 3 seconds per address) applies as well (`TestNodeSignInRateLimit`). After the server restores a backup (`--hosted-restore`) every earlier node token gets 401: sign in again.

## Wake-up: realtime on `nodes/<id>`

1. `GET /api/realtime` (no token needed) opens a server-sent event stream; the first event, `PB_CONNECT`, carries `{"clientId": "..."}`.
2. `POST /api/realtime` with `Authorization: <token>` and `{"clientId": "...", "subscriptions": ["nodes/<node id>"]}` answers 204.
3. Each change to the node's record arrives as an event named `nodes/<node id>` with `{"action": "update", "record": {..., "desired_seq": N, ...}}`.

`desired_seq` goes up when the node's desired document changes content (below), once when a restarted server opens its resume barrier, and above a seq the node reports it applied when the server's database does not know it ([resume](hosting.md#resume-after-failover)). Heartbeat writes also update the record (at most every five minutes), so compare `desired_seq` with the one applied and pull only when it is higher. The hosted server closes long streams (its write timeout is 5 minutes) and proxies may too: reconnect with jittered backoff (1-30 s), resubscribe, and pull after every (re)connect. A 60-second safety pull and the report's answer (`desiredSeq`) cover missed events, so the design is level-triggered: losing an event delays a change, never loses it.

## The desired document: `GET /api/drop/agent/desired`

`Authorization: <node token>`. 200 with `drop.desired/v1` (`dropapi.Desired`):

```json
{
  "schema": "drop.desired/v1",
  "node": "walter-aws",
  "nodeId": "<node record id>",
  "hostId": "<nibrunner hostId>",
  "state": "active",
  "desiredSeq": 7,
  "contentHash": "<64 hex>",
  "apps": [
    {
      "appId": "d-<15>",
      "deploymentId": "d-<15>-dep-5",
      "desiredState": "on-request",
      "idleTimeoutMs": 300000,
      "volume": {"volumeId": "d-<15>-vol", "sizeBytes": 1073741824},
      "release": {"sha256": "<64 hex>", "s3Key": "releases/<sha256>", "sizeBytes": 1234567},
      "executableName": "server",
      "httpPort": 8080,
      "args": [],
      "resources": {"vcpu": 1, "memoryMib": 512},
      "healthCheck": {"kind": "tcp"},
      "hostnames": [{"hostname": "<slug>.<app domain>", "kind": "platform"}],
      "env": {"MODE": "demo"},
      "secrets": [{"name": "API_TOKEN", "parameter": "/drop/apps/<15>/API_TOKEN", "version": 2}]
    }
  ],
  "rejected": [{"appId": "d-<15>", "code": "invalid_app", "field": "resources.vcpu", "message": "..."}]
}
```

- **`apps`**: the apps placed on this node that are not archived and have a current release, sorted by `appId`. Each is `render.App` (the renderer's input, `internal/render`) except that secrets carry **no value**: the server holds no secret reader. The agent reads each secret from SSM at `parameter` and `version` (with decryption) and fills it in (`DesiredApp.RenderApp(values)`), stages the release (`s3Key`, refusing bytes whose size or sha256 differ) and calls `render.Render` with its own limits (`DROP_AGENT_ALLOWED_HOST_SUFFIX`, `DROP_SSM_PREFIX`, nibrunner's static host `capacity` and capability flags such as `cpuWeight`) and the current file as `Previous`. Validation limits are never sent: the server does not control the node's validation. A managed Crew app may carry `limits` `{rps, burst, maxObjectBytes, storedBytesQuota, monthlyBytesOut}` for the node's host services proxy (`docs/agent.md`). `storedBytesQuota` and `monthlyBytesOut` are the app's effective hard limits for stored bytes and bytes sent: its `usage_limits` override or the defaults, times ten. The node therefore enforces at once what the usage collector enforces only after the access logs arrive. Zero `rps`, `burst` and `maxObjectBytes` keep the node's defaults; any `limits` change bumps `desiredSeq`. The agent refuses an app whose limits are out of range.
- A managed Crew app may carry `replicaSyncSeconds` (1-300; omitted when unset): the agent validates it and injects `DROP_REPLICA_SYNC_INTERVAL` (`<n>s`) into the guest. Anything else, or the field on an app that is not managed Crew, rejects the app alone. An agent older than 0.3.0 refuses a document carrying the field, so upgrade agents before the server.
- A Crew app carries the service-owned `crewOwnerEmail` copied at creation. `signInEmailEnabled` defaults to false when absent. The agent validates the address and injects it as the reserved guest environment variable `DROP_OWNER_EMAIL`. When enabled on a runnable app it also emits `instances[].signInEmail.recipient` with exactly that address. Upgrade NibRunner and its agent before enabling Crew placements. Ordinary apps need no mail configuration.
- **Moves**: on the source node of a move an app carries `desiredState: "stopped"` and `handoff` (the move's seq, a positive integer; omitted otherwise). The agent keeps the app's host S3 access until NibRunner reports its VM stopped, cancels any local cron runs for the app, then cuts S3 access and reports `fence` (below). A `handoff` on an app that is not stopped rejects the app alone on the node.
- **Node-local cron schedules**: when a node advertises `versions.nodeScheduler = true`, each active non-handoff app that declares `cron_webhook_v1` carries its enabled `schedules` array in `drop.desired/v1`. The agent re-validates every schedule locally, persists it in `<stateDir>/scheduler.db`, executes due webhooks over NibRunner's local `guest-connections.sock` independently of control-plane availability (even across node restarts before sign-in), and buffers `cronReceipts` for `POST /api/drop/agent/report`. The control plane skips central cron triggering for nodes advertising `nodeScheduler` and acknowledges reconciled receipt IDs in `acceptedCronReceipts`. Manual `schedule.run` invocations continue to dispatch through `GET /api/drop/agent/jobs`.
- **Gone apps**: an app the node ran before that is in neither `apps` nor `rejected` (archived, unplaced, moved away, or no release) becomes a stopped tombstone with its volume kept (`render` does this for appIds of `Previous` missing from the input). Nothing is ever `absent` in v0.
- **`rejected`**: apps the server's own check refused (it runs `render.Render` over the same apps with its limits, no secret values and the node's last reported static `capacity`): put their appIds in `render.Input.Keep` (keep the previous entry unchanged, never tombstone them) and report them `failed` with an agent-generated message.
- **Per-app failures on the node** (staging, SSM, the node's own render check): keep the previous entry (`Keep`) or leave a new app out, never reference an unstaged artifact; report `staging_failed`, `secret_failed` or `failed`.
- **`desiredSeq`** is the node's counter; one `desiredSeq` always means one content (when the stored hash is stale the route bumps first). **`contentHash`** is the hex sha256 of the document's JSON with `desiredSeq`, `state` and `contentHash` empty; it is not the rendered file's hash (`render.Output.ContentHash` is). The revision the agent writes is `render`'s `drop-<desiredSeq>-<12 hex>`.
- **`state`**: `active` or `draining` (both are served the same way).

Errors (body `{status, code, message, data}`): 401 `unauthenticated` (no or ended token: sign in again), 403 `forbidden` (not a node token), 403 `node_disabled`, 429 `rate_limited` (`Retry-After`; each node gets 30 requests at once, then one a second), 503 `desired_unavailable` (keep what runs, send a report, retry). After every start the server answers 503 `desired_unavailable` (`Retry-After: 5`) to every node until each recent node has reported ([resume after failover](hosting.md#resume-after-failover)); then every node's `desiredSeq` goes up once, so the report's answer and the realtime event make each agent pull at once. On any failure or a malformed body, write nothing and retry; a malformed document as a whole is refused, a bad app alone.

## The report: `POST /api/drop/agent/report`

`Authorization: <node token>`, a JSON body of at most 1 MiB, every 30 seconds and after each write of `desired.json`. `drop.report/v1` (`dropapi.Report`), unknown fields refused:

```json
{
  "schema": "drop.report/v1",
  "hostId": "<nibrunner hostId>",
  "agentVersion": "0.1.0",
  "desiredSeq": 7,
  "acceptedRevision": "drop-7-0123456789ab",
  "tunnel": "8cd529b8-e868-4fe0-bcf2-09283ea078af",
  "nibrunner": {
    "state": "ready",
    "message": "",
    "reportedAt": "2026-11-20T10:00:00Z",
    "capacity": {"vcpuCount": 8, "memoryMib": 16384, "cacheBytes": 1073741824},
    "allocatable": {"vcpuCount": 6, "memoryMib": 12288, "cacheBytes": 1073741824},
    "versions": {"agent": "...", "firecracker": "...", "guestImage": "...", "zerofs": "..."}
  },
  "apps": [
    {"appId": "d-<15>", "deploymentId": "d-<15>-dep-5", "phase": "running", "message": "",
     "restartCount": 0, "lastExitCode": null, "convergedAt": "2026-11-20T09:59:00Z"}
  ]
}
```

- `hostId` must be the node's (409 `host_mismatch` otherwise: the agent is on the wrong host and must stop reconciling). `agentVersion` 1-64 of `[A-Za-z0-9._+-]`. `desiredSeq` is the seq of the last document applied; optional `desiredHash` that document's `contentHash` (64 lower-case hex); `acceptedRevision` nibrunner's. Optional `boot_id` is the trimmed Linux kernel boot UUID from `/proc/sys/kernel/random/boot_id` (empty on non-Linux or older agents): the control plane persists it on the node without alerting when first observed, preserves the existing value when an older agent omits it, and opens a sticky `node_rebooted` platform incident whenever a non-empty stored `boot_id` changes. A `desiredSeq` above the node's, or equal with another `desiredHash`, means the node applied a document the server's database lost: the server sets the node's `desiredSeq` above it (event `node.desired_seq_resumed`), so it never issues a seq the agent already applied. `tunnel` (optional) is the node's own Cloudflare Tunnel ID, lower case; the server stores it as the node's `tunnel_id` and points the node's apps at it ([hosting](hosting.md#per-app-dns-records)). A report without it clears it.
- `nibrunner` is the host part of `reported.json`, or `null` when the agent could not read it. Never send `cron` (it holds tenant environment values), checkpoints or exports. `capacity`, `allocatable` and `versions` are at most 2 KiB of JSON each; a new `capacity` or capability flag (such as `versions.cpuWeight`) can change rendered desired entries (and bump `desiredSeq`). Optional `guestMemory` carries `{at, used_mib, committed_mib, running_vms}` for one complete node-wide guest sampling pass. Optional `hostServices` carries node-level host-services health and monotonic failure counters (`{healthy, seq, mailAccepted, mailFailed, mailThrottled, lastMailError, wakeRingFailed}`, where `lastMailError` is a sanitized failure phase token only). Optional `metrics` carries numeric host-level counters scraped from NibRunner's loopback Prometheus endpoint (`{slotsUsed, slotsTotal, memoryAvailableMiB?, wakeRefusalsNoRoom, startRefusalsNoRoom}`) for slot enforcement, `NodePressure` reporting, and automatic `node_wake_no_room` / `node_slots_low` platform incidents.
- `apps` (at most 256, each appId once): `phase` is one of `pending`, `staging`, `staging_failed`, `secret_failed`, `deploying`, `starting`, `running`, `sleeping`, `unhealthy`, `stopped`, `failed`, `unknown` (mapping from nibrunner in plan 7.7); `deploymentId` `<appId>-dep-<n>` or empty; `message` for people (never secret or environment values; cut to 2000 characters); `lastExitCode` an integer or `null`; `convergedAt` RFC 3339 or empty. Optional `lastHook` carries `event` (suspend, resume or terminate), `outcome` (ok, error, timeout or unreachable), RFC 3339 `time` and nonnegative `durationMs`. Optional `usage` `{deploymentId, seq, counters: {readRequests, writeRequests, listRequests, deleteRequests, rejectedRequests, bytesIn, bytesOut, upstream4xx?, upstream5xx?, upstreamTransport?, stsErrors?, lastUpstreamError?}}` holds the host services proxy's monotonic counters for the app's `deploymentId` (`lastUpstreamError` is a sanitized `Op:Status:Code` token with no request/response payload). The server takes it only for a new deployment or a higher `seq`, adds the difference to `node_reports.host_usage_total` and writes usage on its own at most every five minutes. Optional `runtimeMetrics` carries host-side numeric error counts scanned from the guest log stream (`{deploymentId, litestreamErrors, sqliteErrors, panics, measuredAt}` — counts only, never log text) for automatic non-private incident detection. Optional `volumeUsage` carries `usedBytes`, `totalBytes` and RFC 3339 `measuredAt` from the canonical guest data volume. Drop uses a reading from the current deployment that is at most five minutes old to explain a disk downgrade refusal. Optional `memory` carries per-app tenant cgroup v2 telemetry (`deploymentId`, `source`, `currentMiB`, `peakMiB`, `limitMiB`, cumulative `oomKills`, `thrashKills`, `majorFaults`, `activeSampleSeconds`, and `measuredAt`), persisted by NibRunner even while `sleeping`; the server aggregates monotonic deltas into 14-day hourly buckets (`drop_app_memory_hourly`) for developer/admin rightsizing and automatic admin incidents on non-private apps (never exposed to standard `user` accounts). Apps not placed on this node are ignored (listed in the answer). Optional `heldDeploymentId` (`<appId>-dep-<n>` or empty) is the app's instance in the `desired.json` the agent wrote, optional `live` (boolean) false only when the node is sure no VM of the app runs or will run (without it, the phases `deploying`, `starting`, `running`, `sleeping`, `unhealthy` and `unknown` count as live). An entry with `tombstone: true` only states what the node holds (an app its applied document no longer gives it, or before its first pull any app of `desired.json`): it is never stored as the app's report, is not counted in `accepted` or `ignored`, and carries no `fence`, `localResize`, `usage`, `firstRun`, `logTail`, `awakeCounter`, `volumeUsage`, `memory` or `runtimeMetrics` (400 otherwise). The server uses these fields only to reconcile (below). Optional `fence` `{seq, hookOutcome}` is set on an app whose desired entry has `handoff`, once its VM is down and its host S3 entry is gone: `seq` is that `handoff`, `hookOutcome` NibRunner's terminate hook outcome (`ok`, `error`, `timeout`, `unreachable`) or `none` when no VM was running. It repeats on every report while the handoff stays and never carries another seq; the control plane decides the move's outcome (`docs/agent.md` "Moves: handoff and fence").
- A node with `versions.localVolumeResize=true` accepts a desired volume containing `localResize:{requestId,fromBytes}` and a target `sizeBytes`. The agent reports `apps[].localResize:{deploymentId,requestId,outcome,sizeBytes}` from the canonical volume after the runner accepts its desired revision. An applied receipt must show the target size; a refusal must show the original size. The control plane matches the ID, deployment, node and placement generation before committing. Upgrade the control plane before the agents.
- Developer-private apps (`developer_private`) may report up to 1024 bytes of `logTail` from the matching deployment’s stdout and stderr, with resolved app secret values redacted on the node agent. The server stores it in a hidden report field, clears it on `--hosted-restore`, and returns it only in the matching app owner's `app.status` (never to other users or admins, and never in phase events).
- Optional `wakeRings` (at most 32 entries, each `appId` once: `{appId, deploymentId, topic?, count}`) reports coalesced guest `POST /_drop/wake` (`wake_stream_v1`) doorbell rings forwarded from `drop-agent-host-services` to `drop-agent` over `/var/lib/drop-agent/inbox-push.sock`. The control plane checks placement and current `deploymentId` read-only (zero SQLite writes), dispatches privacy-safe owner Web Push alerts (`doorbell` topic, rate-limited per app), and acknowledges processed app IDs in `acceptedWakeRings`. Upgrade the control plane before node agents so strict report decoding accepts `wakeRings`.

- 400 `invalid_request` (not a report, unknown fields, over 1 MiB) or `invalid_input` with `data.field`: fix the agent, do not retry the same body. 401, 403, 429 as for the desired route.

200 answers `{"desiredSeq": N, "state": "active", "accepted": 1, "ignored": []}`: pull again when `desiredSeq` is above the one applied.

**Reconciliation** (`internal/dropserver/resume.go`, [hosting](hosting.md#resume-after-failover)). Only from a node the app's placement history names (its node, move target, an earlier placement or report), or from a node ahead of the database (above) while the resume barrier is closed:

- a deployment number above the app's (from `deploymentId` or `heldDeploymentId`, at most 1000 above) raises the app's deployment floor; the next deployment goes above it;
- a `live` app that is not placed on the reporting node is a holding: while another enabled node holds an app, its own node receives it `stopped`. A holding lasts while the node reports the app live, and ends with a report that does not;
- while the barrier is closed, a node ahead of the database that runs an app placed elsewhere (or moving to it) takes the placement (`placement.adopted`) when the app's history names it and its placed node has not reported it running since the start.

**Writes.** The server keeps each node's last report time in memory and writes the node's fields (`agent_version`, `accepted_revision`, `host_state`, `capacity`, `allocatable`, `versions`, `last_heartbeat`, `last_report_at` from `reportedAt`) only when they change or five minutes after the last write; `node_reports` rows only when an app's phase, message, deployment, restart count, exit code or convergence time changes. A steady node costs one database write every five minutes (`TestHeartbeatWritesAtMostEveryFiveMinutes`). A phase change writes an `app.phase` event with `actor_node` (not between `running`, `sleeping` and `starting`).

## What people see

`status {app}` (`drop app status APP`, the app's Overview in the reader, MCP `drop_read` `what=status`) gives the phase: `archived`, `no_release` or `unplaced` before a node is involved; `pending` until the node reports the app; the reported phase; `deploying` while the node reports an older deployment (unless it failed); `unknown` when the node has not reported for 90 seconds. Admins also see the node's name. `node.list` (`drop node list`, `#/admin/nodes`, `what=nodes`) shows each node's state, whether it is online (a report in the last 90 seconds), `desired_seq`, nibrunner's numbers and its app count.

The optional desired `deleted` array names app IDs awaiting confirmed volume deletion on this node. The report echoes an ID in `deleted` only after NibRunner accepts the matching revision, removes the instance and reports the volume deleted or absent. The server accepts acknowledgements only for this node and current desired sequence.

### Awake accounting and hourly comparison

The server timestamps a sample from the authenticated node's `nibrunner.reportedAt`. It settles each placed deployment about once a minute or on phase transitions. Running and starting are awake. With phase-only reports the last observed phase spans missing reports. A node with the persistent per-deployment counter sends `apps[].awakeCounter` with nonnegative integer `measuredSeconds` and `billableSeconds`. Billable time may be lower when a platform shutdown takes time. The server settles the increase between observations and retains overlapping sample estimates. Stable timestamps and durable baselines make retries safe across process restarts.

For the one-day comparison, query a consistent operator snapshot after the window closes. Bind the PocketBase node record ID and UTC Unix start second. Each row covers two consecutive comparable reports; the query prorates a partial boundary interval by its overlap with the day. A phase-only sample spanning an outage cannot identify transitions between observations. Long intervals make that uncertainty visible in `longest_gap_seconds`.

```sql
WITH intervals AS (
  SELECT *, (MIN(until, :start + 86400) - MAX(since, :start)) * 1.0
              / (until - since) AS fraction
  FROM drop_credit_comparison
  WHERE node = :node AND until > :start AND since < :start + 86400
)
SELECT app, deployment,
       ROUND(SUM(sampled * fraction), 2) AS phase1_seconds,
       ROUND(SUM(measured * fraction), 2) AS measured_seconds,
       ROUND(SUM(billable * fraction), 2) AS phase2_seconds,
       MAX(until - since) AS longest_gap_seconds
FROM intervals
GROUP BY app, deployment;
```

### S3 spending authority

Each funded deployment receives a grant in its desired document. The proxy reserves the maximum cost of each upstream exchange against the node's durable grant ledger, including response bytes and prepaid retention on a write. A missing, exhausted or expired grant prevents forwarding. Node reports carry cumulative grant receipts. Replaying a receipt after a disconnect preserves the recorded spend. Daily provider reports are independent of node authorization.

### Node guest memory history

An agent can include `nibrunner.guestMemory` in its node report. `used_mib` is the sum of guest memory used by simultaneously active microVMs, rounded up to MiB after addition. `running_vms` counts the guests contributing to that measurement and `at` is their common NibRunner sampling time in Unix seconds. An idle node reports zero. Missing, stale or incomplete measurements leave a gap. Drop keeps the last 24 hours and includes the peak measurement in each of 24 consecutive one-hour intervals ending at `memory_history_end` (Unix seconds, upper endpoint inclusive) in the admin-only `node.list` response. This measures guest RAM, excluding host services and virtualization overhead. Upgrade the control plane before the agents to enable the new report field.

## Manifest probes

The control plane never executes an uploaded executable and needs no KVM: it hands each `--drop-manifest` inspection (beta probe uploads, catalog candidates, developer builds and private releases) to one node. A node advertises the capability with `nibrunner.versions.manifestProbe: true` in its report (agent probes enabled and the node helper ready; 0.13.0 used only a PATH check). The server picks the active node with the fewest jobs among those that advertise it and reported within two minutes, records the job (table `drop_probe_jobs`) and bumps that node's `desiredSeq`. Only such nodes receive jobs: older agents decode the desired document strictly and would refuse the field.

The job arrives in the optional desired array `probes` (at most 4, sorted by `id`):

```json
"probes": [{"id": "<15 [a-z0-9]>", "kind": "manifest",
  "release": {"sha256": "<plaintext sha256>", "s3Key": "releases/<stored sha256>", "sizeBytes": 4096, "privateKey": "<64 hex>"}}]
```

The release object is sealed with a key made for this job only (`privateblob`, the same format as private releases), so the object is useless to every other node; the server deletes it with the job. The agent treats a job as untrusted input: malformed or unsorted ids, or more than 4 jobs, refuse the document whole; an unknown `kind`, an unencrypted or malformed release, a store, size, decryption or sha256 failure fail that job alone. It decrypts the verified bytes into a private file under `<state>/probes` (never nibrunner's artifact store), runs `nibrunnerd probe-manifest --config /etc/nibrunner/config.toml --binary FILE --sha256 SHA` (an isolated, time-limited microVM with no credentials, network or volume), removes the file and reports, in the optional report array `probes`, one answer per finished job of the applied document until the job leaves it:

```json
"probes": [{"id": "<job id>", "outcome": "success", "manifest": {"schema": "drop.manifest/v1", "...": "..."}}]
```

`outcome` is `success` (with `manifest`, at most 16 KiB of JSON), `invalid` (a completed isolated probe found no valid manifest: definite for those bytes) or `error` (anything else, with a `message` for operators; retriable). A malformed answer refuses the report (400). Answers to another node's job, to a job that is no longer pending or that no longer exists are ignored. The waiting request takes the answer, deletes the job (bumping `desiredSeq` again) and purges the object; after 85 seconds without an answer it does the same and answers `409 probe_pending`. A server start deletes every job a previous process left.

## App jobs (backups, restores and cron webhooks)

An enabled node subscribes to its `nodes` realtime record (waking immediately on `job_seq` bumps) and polls `GET /api/drop/agent/jobs` as a fallback. Each pending job is one of:

- `kind: "backup_capture"` — capture a backup archive from the guest's `GET /control/backup` endpoint up to `max_bytes` (capped by `min(app.disk_mib, 5 GiB)`), stage locally in an unlinked temp file while computing SHA-256, request a short-lived S3 presigned `PUT` URL from `POST /api/drop/agent/jobs/{id}/upload-url`, stream the archive directly to S3 with pinned `Content-Length`, `x-amz-checksum-sha256` and `If-None-Match: *`, and report completion to `POST /api/drop/agent/jobs/{id}/result`. The control plane verifies the S3 object with `HeadObject` before marking the backup `ready`.
- `kind: "backup_restore"` — request a short-lived S3 presigned `GET` URL from `POST /api/drop/agent/jobs/{id}/download-url`, download directly from S3 while verifying the control plane's expected `bytes` and `sha256`, stream to `POST /control/restore`, poll `GET /control/restore-status` until applied, and report completion to `POST /api/drop/agent/jobs/{id}/result`.
- `kind: "cron"` — deliver a JSON payload (`{job, params}`) to the guest's `POST /control/cron` endpoint with `X-Drop-Delivery-Id`, `X-Drop-Schedule-Id` and `X-Drop-Scheduled-At` headers within `timeout_sec`, and report HTTP status and duration to `POST /api/drop/agent/jobs/{id}/result`.

| Node request | Purpose |
| --- | --- |
| `GET /api/drop/agent/jobs` | List pending backup capture, backup restore and cron webhook jobs placed on this node. |
| `POST /api/drop/agent/jobs/{job}/upload-url` | Mint a short-lived presigned S3 PUT URL pinned to the backup key, exact byte length and SHA-256 checksum. |
| `POST /api/drop/agent/jobs/{job}/download-url` | Mint a short-lived presigned S3 GET URL for an approved restore archive. |
| `POST /api/drop/agent/jobs/{job}/result` | Report job success or failure (`status_code`, `duration_ms`, `bytes`, `sha256`, `error`). |

All guest control calls travel over NibRunner's host-only Unix socket (`/run/nibrunner/guest-connections.sock`) to guest `AF_VSOCK` port `51008`, where NibRunner wakes sleeping guests natively, holds an activity lease for the request lifetime, injects the deployment's `NIBRUN_HOOK_TOKEN` bearer header and enforces a `/control/*` path allowlist. Only the control plane holds S3 bucket credentials; nodes use short-lived single-object presigned URLs. Legacy `/api/drop/agent/backup-jobs*` routes remain available for rolling compatibility with older node agents.

## Offline funding

A node advertises `versions.offlineGrantEpoch` when its local spending ledger and compute guard are ready. The epoch identifies one durable ledger. A funded desired entry carries `offlineBudgeted: true`. Its optional `grant` binds the app, deployment, node and epoch to immutable compute and S3 ceilings, prices, retention days and a UTC validity interval. The agent persists the grant before exposing the deployment to the runtime or S3 proxy. Replaying the document preserves prior spending. A funded generation without an applicable grant stops.

Reports carry cumulative `grantReceipts`. Each receipt names its grant and the compute spent and S3 commitments recorded by the node. Closure ends local spending irrevocably. The node repeats closed receipts until the control plane acknowledges their IDs in `closedGrants`. Provider settlement reconciles S3 commitments separately. See [offline deployment grants](hosting.md#offline-deployment-grants) and [daily export inputs](usage-exports.md).

The `centralRetention` capability means the node enforces the optional desired field `s3Blocked` immediately on its host-services registry. The deployment and its compute grant keep their existing identities. On a subsequent desired document the control plane can clear the block. Only the control plane manages the grace deadline and replica deletion.
