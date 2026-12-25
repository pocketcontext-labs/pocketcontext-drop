# Node agent

`drop agent` runs as root on each nibrunner host, beside the Drop server. It is the only writer of nibrunner's `desired.json`: it signs in as its node, follows the node's desired document (`docs/agent-api.md`), stages releases, reads secret versions, renders the whole file with `internal/render` (`docs/render.md`) and reports what nibrunner runs. The code is `internal/agent`; the CLI wiring is `internal/client/agent.go`; the unit is `deploy/walter-aws/drop-agent.service`.

```
drop agent run      follow the desired document and write desired.json (the service)
drop agent check    run the start checks; writes nothing
drop agent render --input FILE|- [--previous FILE]
                    render a drop.desired/v1 document offline (secret values REDACTED)
```

`drop agent` never resolves a project, opens a database, starts a server, reads the local key or uses remote mode (`--db`, `--url` and `DROP_URL` do not apply).

## Safety rules

- **Drop owns the whole `desired.json`** (decision 12). If the file holds any entry (instance, volume or export) whose `appId` does not start with `d-`, `run` refuses to start and `check` fails, both with exit 3, naming the entries; nothing is written. The agent never deletes what it did not create: the operator removes those entries (and their volumes), lets nibrunner converge, then starts the agent. A foreign entry that appears while the agent runs stops it the same way. A file Drop cannot read as its own (checkpoints, exports, unknown fields) is refused the same way.
- **No write without a good answer.** When the server is unreachable, times out (10 s), answers an error (401 after a new sign-in, 403 `node_disabled`, 429, 5xx) or sends a malformed document, the agent leaves `desired.json` unchanged, records the failed pull in `state.json` and retries. A disabled node or a wrong (rotated) secret keeps the file and retries once a minute.
- **Wrong host.** If the server's node is for another `hostId` than the one in `desired.json` (or `reported.json`), or a report is answered 409 `host_mismatch`, the agent stops with exit 3.
- **The server never chooses paths, commands or parameters.** Every app is validated on the node (plan 7.3, `internal/render`); a release is fetched only from `releases/<sha256>` and refused unless its size and sha256 match; a secret is read only from `<DROP_SSM_PREFIX>/apps/<appId without d->/<NAME>`. A bad app fails alone.
- **Never an unstaged artifact.** When staging or a secret fails for an app, its previous entry is kept unchanged (`render.Input.Keep`), or a new app is left out; the report says `staging_failed` or `secret_failed`. Apps the server refused (`rejected`) keep their previous entries and are reported `failed`. An app that is gone becomes a stopped tombstone with its volume kept; the explicit `deleted` list from a confirmed permanent deletion alone can mark its locally known volume `absent`.
- **Secrets** live in memory (cached by deployment, parameter and version) and in `desired.json` only. They never reach `state.json`, a report, a log line or an error (errors name parameters, never values); the agent leaves free-text host and instance diagnostics on the node. The node secret is read from a file, never from an argument or an environment variable.

## Crew sign-in email

Crew generates and redeems its own code. The guest connects to vsock port 51006 and sends the existing JSON line containing the six-digit code. NibRunner identifies the VM and deployment and forwards the connection to the Drop Agent host-services socket. The agent obtains the verified recipient from the runnable deployment's `signInEmail.recipient` in `desired.json`. Email delivery works independently of S3 funding. Drop dashboard sign-in continues to use the control plane's hosted email configuration.

On nodes that deliver guest sign-in messages, give `drop-agent-host-services.service` the SMTP credential through a systemd drop-in. For an upgrade, use the same root-owned TOML and trusted CA as the existing NibRunner service:

```ini
[Service]
LoadCredential=sign-in-email.toml:/etc/nibrunner/sign-in-email.toml
```

The TOML contains `host`, `username`, `password` and `sender`. Set `port = 2465` explicitly for Drop guest sign-in email over implicit TLS. An optional `ca_file` must be readable by the host-services process. Set NibRunner's `[host_services]` socket path to the agent listener. Install and start the upgraded host service first, then switch NibRunner. After verifying delivery, remove the SMTP credential assignment from the NibRunner unit and restart it; retain the credential file for Drop Agent. To roll back, restore the assignment to NibRunner before restarting the previous runner. Existing guest binaries and their owner sessions can be reused.

A disconnected node continues to use its last desired state. Fence the source before activating a destination when exclusive delivery is required.

## Host services

With `DROP_AGENT_HOST_SERVICES=s3`, `drop agent run` gives funded managed deployments the node’s S3 proxy instead of a workload identity token. Trial deployments omit the bucket, region and host S3 binding. Funded apps' nibrunner entries carry `hostServices: {"s3": true}` and no `AWS_WORKLOAD_IDENTITY`. The agent removes their token and role files. Before writing `desired.json`, it writes `<state dir>/host-services.json` (`drop.host-services/v1`, 0600): each such app's deployment, replica bucket, region and limits from the desired document. Each report carries the proxy's counters for the app's deployment (`usage`, read from `<state dir>/host-services-usage.json`).

`drop agent host-services` is a separate process with its own unit (`deploy/drop-ax41/drop-agent-host-services.service`) and the same environment file. It listens on `DROP_HOST_SERVICES_SOCKET` (default `/run/drop-agent/host-services.sock`, 0600 in a 0700 directory). The service also loads the node secret through the same systemd credential as the main agent to reserve storage credits. It accepts only `DROP_HOST_SERVICES_PEER_UID` (nibrunnerd, default 0) through `SO_PEERCRED`. nibrunner relays each guest connection from vsock 51007 there, after one line `CONNECT <appId> <deploymentId>`. The proxy serves a deployment exactly while `host-services.json` names it (rereading the file at most once a second). Otherwise it answers 403, at the handshake and on every request. nibrunner relays only VMs it started with `hostServices.s3`, so a connection always comes from a live VM.

The agent decides each entry's lifetime from the current desired document, the previous `host-services.json` and `reported.json`, on every pull and report, with no other state:

- A running or on-request app rendered with host S3 gets its deployment's entry before `desired.json` is written. A stopped app never gains one, and a new deployment never reuses the old entry.
- An entry the desired document no longer grants (the app is stopped, removed or redeployed) stays while its VM is alive, so the terminate hook can finish the final Litestream sync. It goes once a fresh `reported.json` that has accepted the agent's last `desired.json` lists the app `stopped` (not `stopping`), runs another deployment of it, or no longer lists it. Without such a report every VM counts as alive.
- A local-only app loses its entries at once. An app whose previous `desired.json` entry is kept (staging, secret or limit failure) keeps its entries as they were.

### Moves: handoff and fence

On the source node of a move the desired entry carries `desiredState: stopped` and `handoff: <move seq>`. The agent stops the app as usual. When the VM is down by the rule above and `host-services.json` (written to disk) holds no entry for the app, each report carries `fence: {seq, hookOutcome}` for that app: `seq` is the current `handoff`, and `hookOutcome` is the instance's terminate `lastHook.outcome` (`ok`, `error`, `timeout`, `unreachable`) or `none` when no terminate hook ran (no VM was running). The fence repeats on every report while the handoff stays, follows a changed `handoff` at once and never names another seq. No fence is sent on any doubt (stale or unaccepted report, app failed or kept on the node); the control plane decides whether the move completes or aborts. A `handoff` on an app that is not stopped, or a negative one, refuses the app alone.

| Rule | Enforcement |
| --- | --- |
| Funding | Every S3 exchange, including an internal prefix listing, needs a local reservation against the deployment’s current S3 grant. An exhausted or expired grant rejects the request before forwarding. A control-plane outage leaves an issued grant usable until midnight UTC. Object GET first checks the requested length with a funded HEAD and pins the GET to the returned ETag. Each grant uses a fresh HTTP/1.1 connection. Redirects are returned to the guest, and another attempt needs a new grant. |
| Credentials | The guest holds placeholder keys. The proxy drops the guest's `Authorization`, date, token, ACL, grant, storage-class, tagging, object-lock, encryption and redirect headers. It signs again with the app's STS session, from `AssumeRoleWithWebIdentity` with a token it signs with the node key (`app_id` session tag). Sessions are cached per app until five minutes before they expire. |
| Scope | Path-style requests only. The bucket must be the app's replica bucket, and every key, list prefix, `start-after` and DeleteObjects key must start with `<appId>/`. Keys may not contain empty, `.` or `..` segments or control characters. Version IDs and copies are refused. |
| Operations | GetObject, HeadObject, PutObject, DeleteObject, DeleteObjects, ListObjectsV2 and multipart upload (create, part, complete, abort). Anything else is `NotImplemented`. |
| Payloads | A hex `x-amz-content-sha256` passes through, so S3 verifies the bytes. `UNSIGNED-PAYLOAD` and `STREAMING-UNSIGNED-PAYLOAD-TRAILER` pass through. Signed aws-chunked bodies are decoded and sent unsigned. Their trailer form is refused. `Content-Length`, `Content-MD5`, `x-amz-checksum-*`, conditional headers and `x-amz-meta-*` are kept. Uploads use `Expect: 100-continue`. |
| Rate | Token bucket per app: `limits.rps` (default 20 per second), burst `limits.burst` (default 200). `503 SlowDown` when exceeded. Each app may hold 32 connections and the node 512. |
| Size | `limits.maxObjectBytes` (default 100 MiB) per PutObject and per multipart object. Exceeding it gives `400 EntityTooLarge`. |
| Quota | `limits.storedBytesQuota` against a listing of the app's prefix, relisted every 15 minutes and kept current by the proxy's own writes. Exceeding it gives `403 QuotaExceeded`. |
| Download budget | `limits.monthlyBytesOut` per UTC month, counted on the node. Exceeding it gives `403 DownloadBudgetExceeded`. |
| Usage | Monotonic counters per deployment: read, write, list, delete and rejected requests, and bytes in and out. They are flushed every 5 seconds, and `seq` goes up with every flush that changed them. |

## The loop

1. **Start:** read `desired.json` (refuse foreign entries, learn `hostId`; a missing file is fine when `reported.json` names the host) and `state.json` (rebuilt when missing or unreadable).
2. **Sign in** as the node (`auth-with-password`), refresh every 30 minutes, sign in again on a 401 (at most every 5 seconds).
3. **Realtime:** `GET /api/realtime`, subscribe to `nodes/<id>`; reconnect with jittered backoff of 1–30 s (the hosted server closes streams after 5 minutes).
4. **Reconcile** on start, on every (re)connect, on every event whose `desired_seq` is above the one applied, when a report answers a higher `desiredSeq`, and every `DROP_AGENT_PULL_INTERVAL` (60 s):
   1. `GET /api/drop/agent/desired` (strict decoding; the envelope must name this node and host, include both the apps and rejected arrays, and match its content hash);
   2. stage each app's release into `DROP_AGENT_ARTIFACTS/<sha256>` (download to a private `.dl-*` file while hashing, refuse a size or sha256 mismatch, fsync, rename, fsync the directory; an unchanged file is trusted by size and mtime, any other one is hashed again);
   3. read each secret version from SSM;
   4. render with the node's limits (`DROP_AGENT_ALLOWED_HOST_SUFFIX`, `DROP_SSM_PREFIX`, nibrunner's reported allocatable) and the current file as the previous document;
   5. if the content hash differs from the current file's, copy the current file to `desired.json.drop-prev` and write the new one atomically (temporary file, fsync, rename, fsync the directory, mode 0600). A file that changed while rendering is not overwritten. An unchanged content (only `desiredSeq` moved) is not rewritten;
   6. update `state.json` and send a report.

   A 503 `desired_unavailable` leaves `desired.json` alone and sends a report at once: a restarted control plane serves documents only after every recent node has reported what it holds ([resume after failover](hosting.md#resume-after-failover)).
5. **Report** (`POST /api/drop/agent/report`) after each reconcile, after each finished manifest probe and every `DROP_AGENT_REPORT_INTERVAL` (30 s).
6. **Manifest probes** run one at a time beside the loop: each pull hands the document's `probes` to the probe worker, which forgets the answers of jobs that left (below).

### Manifest probes

The control plane runs no executable and needs no KVM; it hands each `--drop-manifest` inspection to one node in its desired document ([agent API](agent-api.md#manifest-probes)). The agent advertises `versions.manifestProbe` only when `DROP_AGENT_MANIFEST_PROBE` is not `false` and the root-only node helper answers its readiness query; otherwise it answers every job with `error`. For each job it checks the id, kind and release (encrypted with the job's own key, content-addressed, within 90 MiB), downloads and decrypts the object into a private file under `<DROP_AGENT_STATE_DIR>/probes` while verifying size and sha256 (never into nibrunner's artifact store), streams the digest, size and verified bytes to the local helper, which runs `nibrunnerd probe-manifest --config /etc/nibrunner/config.toml` (60 s, an isolated microVM without credentials, network or volume), deletes the file and reports `success` with the manifest (at most 16 KiB of JSON), `invalid` (NibRunner's exit code 3) or `error` with a message. Start removes files a killed agent left. The job key stays in memory: never in `state.json`, a report or a log. The helper checks that NibRunner is available, its configuration exists and KVM opens. A ready response checks those prerequisites. A successful guest inspection verifies the full path. The managed node controller installs the socket and worker units. For a standalone installation, use the [node helper units](../deploy/node-probe/) and enable `drop-node-manifest-probe.socket`. The [disposable KVM acceptance](../.github/workflows/node-manifest-kvm.yml) exercises the hardened agent and the activated worker together. A co-located control plane can use its own socket via `DROP_MANIFEST_PROBE_SOCKET`.

## Report mapping

The agent decodes only these fields of nibrunner's `reported.json`: `hostId`, `state`, `reportedAt`, `acceptedRevision`, `capacity` and `allocatable` (`vcpuCount`, `memoryMib`, `cacheBytes` only), `versions` (`agent`, `firecracker`, `guestImage`, `zerofs`, cut to 128 bytes) and per instance `appId`, `deploymentId`, `state`, `restartCount`, `lastExitCode`, `convergedAt` and `lastHook`. The last hook allows only its event, outcome, RFC 3339 time and duration in milliseconds. Guest response text is excluded. `cron` (tenant environment values), checkpoints, exports, compute, addresses and restart details are never read, so they can never be sent. A `reported.json` for another host counts as missing. When `DROP_AGENT_NIBRUNNER_METRICS_URL` is configured (default `http://127.0.0.1:9100/metrics`; set `"off"` to disable), the agent also scrapes NibRunner's loopback Prometheus endpoint (2 s timeout, 512 KiB cap) for host-only numeric counters (`nibrunner_slots`, `nibrunner_host_memory_available_bytes`, `nibrunner_wake_refusals_total{reason="no_room"}`, `nibrunner_start_refusals_total{reason="no_room"}`) and attaches them as `nibrunner.metrics` (failures are non-fatal and silently omit `metrics`).

Phase of each app the agent was given (`deploymentId` is the one nibrunner runs, empty until it runs one):

| Condition | Phase |
| --- | --- |
| the server refused it, or the node's render refused it | `failed` (with an agent-generated message) |
| its release could not be staged | `staging_failed` |
| a secret version could not be read | `secret_failed` |
| no readable `reported.json` | `unknown` ("nibrunner report unavailable") |
| `reportedAt` older than 60 s | `unknown` ("nibrunner report stale") |
| not in nibrunner's instances yet | `pending` |
| another deployment, or nibrunner has not accepted the revision written | `deploying` |
| `pending`, `starting` | `starting` |
| `running` | `running` |
| `idle` | `sleeping` |
| `unhealthy` | `unhealthy` |
| `stopping`, `stopped` | `stopped` |
| `failed` | `failed` |

**What the node holds** (for the control plane's reconciliation after a restart, read from `desired.json` and `reported.json` at every report, `addHoldings` in `internal/agent/report.go`): `desiredHash` is the server's `contentHash` of the document at `desiredSeq` (kept in `state.json` as `lastDesiredHash`); each app carries `heldDeploymentId` (its instance's `deploymentId` in `desired.json`) and `live`, which is false only when `desired.json` asks for the app stopped (or does not name it) and a fresh `reported.json` lists no instance of it that is not stopped. Every other instance of `desired.json` (the stopped tombstones, and before the first successful pull since start every instance) is added as a `tombstone: true` entry with its phase from NibRunner (`unknown` when the report is stale), `deploymentId`, `heldDeploymentId` and `live`, the ones that may still run first, within the 256 apps of a report.

Report shape (`drop.report/v1`, `internal/dropapi/agent.go`):

```json
{
  "schema": "drop.report/v1",
  "hostId": "walter-dev",
  "agentVersion": "0.1.0",
  "desiredSeq": 7,
  "acceptedRevision": "drop-7-0123456789ab",
  "nibrunner": {"state": "ready", "message": "", "reportedAt": "2026-11-20T10:00:00Z",
                "capacity": {"vcpuCount": 2, "memoryMib": 7136, "cacheBytes": 1073741824},
                "allocatable": {"vcpuCount": 1, "memoryMib": 6624, "cacheBytes": 1073741824},
                "versions": {"agent": "...", "firecracker": "...", "guestImage": "...", "zerofs": "..."}},
  "apps": [{"appId": "d-<15>", "deploymentId": "d-<15>-dep-5", "phase": "running", "message": "",
            "restartCount": 0, "lastExitCode": null, "convergedAt": "2026-11-20T09:59:00Z"}]
}
```

## State file

`<state dir>/state.json`: `DROP_AGENT_STATE_DIR`, else systemd's `$STATE_DIRECTORY`, else `/var/lib/drop-agent`, so on a host it is **`/var/lib/drop-agent/state.json`**. Mode 0600 in a 0700 directory, written atomically, pretty-printed JSON, schema `drop.agent-state/v1`. It holds metadata only — never a secret value, the node secret or a token (unit and end-to-end tests scan it) — and the agent can lose it: `desired.json` stays the truth about what runs.

```json
{
  "schema": "drop.agent-state/v1",
  "node": "walter-aws",
  "nodeId": "<node record id>",
  "hostId": "walter-dev",
  "lastSeq": 7,
  "lastRevision": "drop-7-0123456789ab",
  "lastContentHash": "<64 hex>",
  "lastDesiredHash": "<64 hex>",
  "lastPullAt": "2026-11-20T10:00:00Z",
  "lastWriteAt": "2026-11-20T09:58:00Z",
  "lastReportAt": "2026-11-20T10:00:00Z",
  "lastError": "",
  "apps": [{"appId": "d-<15>", "deploymentId": "d-<15>-dep-5", "phase": "rendered"}],
  "artifacts": {"<sha256>": {"size": 5836924, "mtimeUnixNano": 1795135487087317435}}
}
```

`apps[].phase` is the agent's own verdict at the last pull: `rendered`, `kept` (a previous entry kept; `message` says why), `staging_failed`, `secret_failed`, `failed` or `tombstoned`. `lastError` is the last pull failure (codes, appIds and parameter names only), empty after a good pull.

## Configuration

Environment (`/etc/drop/agent.env`, example `deploy/walter-aws/agent.env.example`); each variable has a `drop agent` option of the same name in lower case without the prefix (for example `--allowed-host-suffix`):

| Variable | Meaning |
| --- | --- |
| `DROP_AGENT_SERVER` | The Drop server, default `http://127.0.0.1:8100`. Remote servers require HTTPS. |
| `DROP_AGENT_HOST` | The Drop domain, sent as the `Host` header (required) |
| `DROP_AGENT_NODE` | The node's name (required) |
| `DROP_AGENT_SECRET_FILE` | The node secret file; default `$CREDENTIALS_DIRECTORY/node-secret` (systemd `LoadCredential=node-secret:/etc/drop/agent.secret`). One line, 32–256 characters, not readable by group or others |
| `DROP_AGENT_DESIRED`, `DROP_AGENT_REPORTED`, `DROP_AGENT_ARTIFACTS` | nibrunner's `desired.json`, `reported.json` and artifact store (absolute paths; on walter-aws under `/var/lib/nibrunner`) |
| `DROP_AGENT_STATE_DIR` | Where `state.json` lives (above) |
| `DROP_AGENT_ALLOWED_HOST_SUFFIX` | Every app hostname must end with it, for example `.bigconfig.space` |
| `DROP_SSM_PREFIX` | Secret parameter prefix, default `/drop` |
| `DROP_AWS_REGION`, `DROP_S3_BUCKET` | S3 and SSM through the default credential chain (`docs/aws.md`) |
| `DROP_AGENT_TUNNEL_ID` | The node's own Cloudflare Tunnel ID, sent in every report so the control plane can point the node's apps at it (optional) |
| `DROP_AGENT_PULL_INTERVAL`, `DROP_AGENT_REPORT_INTERVAL` | Seconds, default 60 (5–3600) and 30 (5–300) |
| `DROP_AGENT_MANIFEST_PROBE_SOCKET` | absolute path to the node helper socket (default `/run/drop-node-manifest-probe.sock`) |
| `DROP_AGENT_GUEST_CONTROL_SOCKET` | absolute path to NibRunner's host-only guest control socket (default `/run/nibrunner/guest-connections.sock`) |
| `DROP_AGENT_MANIFEST_PROBE` | `false` stops this node from running manifest probes (default `true`) |
| `DROP_AGENT_HOST_SERVICES` | Empty, or `s3` to give managed Crew apps the node's S3 proxy (above) |
| `DROP_HOST_SERVICES_SOCKET`, `DROP_HOST_SERVICES_PEER_UID` | `drop agent host-services`: its socket (default `/run/drop-agent/host-services.sock`) and nibrunnerd's uid (default 0) |
| `DROP_HOST_SERVICES_STS_REGION`, `DROP_HOST_SERVICES_S3_ENDPOINT`, `DROP_HOST_SERVICES_STS_ENDPOINT` | STS region (default `DROP_AWS_REGION`). The endpoint overrides are for offline tests: HTTPS, or HTTP on loopback only. The host-services process also needs `DROP_IDENTITY_ISSUER`, `DROP_IDENTITY_ROLE_ARN` and `DROP_IDENTITY_KEY_FILE`. |

`--fake-aws DIR` reads releases and secrets from the directory a `serve --fake-aws DIR` writes (`docs/aws.md`), only with a loopback server URL, for tests.

Exit codes: 0 stopped (SIGTERM or interrupt) or check passed, 1 failure, 2 usage or configuration, 3 refused (operator action needed). The unit's `RestartPreventExitStatus=3` keeps systemd from restarting into the same refusal.

## `check` and `render`

`drop agent check` prints `{"ok", "refused", "node", "hostId", "checks": [{"name", "ok", "message"}]}`: `desired.json` (foreign entries, a document Drop can take over, the host), `reported.json`, the artifacts and state directories, the node secret, sign-in, the server's desired document for this host, each placed app's release in S3 (HeadObject) and each secret version in SSM (read and discarded). On a host, run it with the service's environment and credential:

```sh
sudo systemd-run --pipe --wait --collect -p EnvironmentFile=/etc/drop/agent.env \
  -p LoadCredential=node-secret:/etc/drop/agent.secret /usr/local/bin/drop agent check --pretty
```

`drop agent render --input FILE|-` reads a `drop.desired/v1` document (as `GET /api/drop/agent/desired` returns it) and renders it against `--previous FILE` (default `DROP_AGENT_DESIRED`) with every secret value `REDACTED`. The preview also redacts previous environment values whose public value cannot be confirmed from the input. It runs offline and prints `{"revision", "contentHash", "changed", "rejected", "kept", "tombstoned", "document"}` and writes nothing.

## systemd

`deploy/walter-aws/drop-agent.service`: `Type=exec`, `ExecStart=/usr/local/bin/drop agent run`, `EnvironmentFile=/etc/drop/agent.env`, `LoadCredential=node-secret:/etc/drop/agent.secret`, `StateDirectory=drop-agent` (0700), `UMask=0077`, `Restart=always` with `RestartSec=5` and `RestartPreventExitStatus=3`, after `network-online.target`, `nibrunnerd.service` and `drop.service`. Hardening: `NoNewPrivileges`, `ProtectSystem=strict` with `ReadWritePaths=/var/lib/nibrunner`, `ProtectHome`, `PrivateTmp`, `PrivateDevices`, kernel and cgroup protection, `RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6`, a small capability bounding set and `SystemCallFilter=@system-service`. Install steps are at the top of the unit. Once it runs, nothing else writes `desired.json` (runbook rule).

## Tests

`internal/agent` unit tests drive the agent against a fake server (`fake_server_test.go`) and in-memory AWS: write, backup and staging; realtime events, reconnects and the ticker; server down, 401, 403, 429, 5xx and malformed documents leaving the file untouched; foreign entries refusing start and `check` without writing; host mismatch; staging, secret and server refusals keeping previous entries; tombstones; unchanged content skipping the write; the report mapping with `cron` stripped; no secret in `state.json`, reports or logs. `tests/drop_e2e.py` (`make e2e`, CI) runs the real binary on both sides with `--fake-aws` in a temporary folder.

### Custom app releases

Agents report `versions.customPublicIngress` when they can stage an encrypted
custom executable and serve it at its public HTTPS root. New custom apps are
placed on eligible nodes supporting this capability. An upgraded agent opens
existing custom apps on its node at their current hostname. See
[Opening custom apps](private-ingress.md) for the rolling upgrade behavior.

The node's authenticated desired document includes an app-specific release key
for its assigned encrypted executable. The key stays in agent memory. The
agent streams authenticated decryption and verifies plaintext length and
SHA-256 before publishing the executable to the host's private artifact
directory. The control plane stores ciphertext under its own SHA-256; the
public release catalog and its digest-based inspection cache never participate
in a developer upload.

## App job transport (backups, restores and cron webhooks)

The node agent subscribes to `nodes.job_seq` realtime wakeups and also polls `GET /api/drop/agent/jobs` every 15 seconds. For each job it verifies the local desired deployment and sends HTTP requests through NibRunner's host-only Unix socket (`DROP_AGENT_GUEST_CONTROL_SOCKET`, default `/run/nibrunner/guest-connections.sock`). NibRunner wakes sleeping guests natively, holds an activity lease for the duration of the transfer, forwards over guest `AF_VSOCK` port `51008` to the guest's loopback hook port, and injects `Authorization: Bearer <NIBRUN_HOOK_TOKEN>` privately on the host.

For backup captures, the agent passes `X-Drop-Max-Bytes` (up to `min(app.disk_mib, 5 GiB)`), stages the archive in an immediately unlinked temporary file while computing its SHA-256, obtains a pinned single-object presigned S3 PUT URL from the control plane, uploads directly to S3, and submits the completion report. For restores, the agent downloads directly from S3 via a presigned GET URL, verifies byte count and SHA-256 before streaming to `POST /control/restore`, and completes only after `GET /control/restore-status` confirms the job ID is applied. For cron webhooks, the agent sends `POST /control/cron` within the schedule timeout and reports status and duration.

## Offline compute admission

Provision an empty ledger once with `drop agent compute-guard init` as root.
The command prints a random epoch and refuses to overwrite existing state.
Record that epoch in the independent deployment checkpoint. Set
`DROP_AGENT_OFFLINE_GRANTS=true` and the pinned `DROP_COMPUTE_GUARD_EPOCH`
in the agent and host-services environment before enabling a compatible NibRunner.
Both processes open the existing ledger and refuse a missing or mismatched disk. Install `deploy/compute-guard/drop-compute-guard` as a root-owned executable. Set the following in the NibRunner systemd environment:

- `NIBRUNNER_COMPUTE_GUARD` is the absolute path to that executable.
- `DROP_AGENT_STATE_DIR` is the same durable directory used by the agent, normally `/var/lib/drop-agent`.
- `DROP_COMPUTE_GUARD_EPOCH` is the node's pinned ledger identity. Use `drop agent compute-guard epoch` to inspect an interrupted initial setup. Verify the active checkpoint with `drop agent compute-guard check`. Enroll a replacement disk as a new ledger through the control plane before changing the pin.

NibRunner checks the helper on startup and reports `versions.computeGuard`. Verify that capability before switching a node to grant-funded deployments. The agent durably marks each enrolled app and deployment before rendering it, including generations awaiting funds. A previously served funded deployment receives a new generation so its next VMM starts with the guard. Keep the helper configured on nodes that hold enrolled deployments.

A cold boot or snapshot restore of an enrolled VM starts a host-only systemd watchdog before executing its jailer. The watchdog commits local compute purchases in slices of at most five seconds, at one credit per compute unit-hour, rounded up to whole microcredits per slice. It can renew up to one second before the old slice ends. Sleep, stop, and boot failure can leave that bounded prepaid tail unused. Each new VMM requires fresh spending authority. Agent, NibRunner, and control-plane restarts do not restart the per-VM watchdog. An exhausted or expired grant ends that VMM. A crashed watchdog's systemd stop handler also ends it using a pidfd and verified process start time. Legacy generations have no watchdog. The grant database and the epoch pin stay on the host.
