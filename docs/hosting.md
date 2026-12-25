# Hosting

People use Drop on its hosted origin: one Drop server holds several accounts, signs people in by email and offers remote MCP with OAuth. It serves plain HTTP on a listen address behind a TLS-terminating proxy (a Cloudflare Tunnel during development, an AWS load balancer at launch). Plain `serve` without `--hosted` is the local single-account server on loopback, for developing the reader; Drop has no native public HTTPS mode.

Drop 0.1.0 uses hosted mode from pocketcontext-core 0.3.1 ("Multiple hosted accounts" in its README). Drop sets `Policy.Accounts` to `AccountsMulti`, its request budget, a 30-day session and the sign-in email in `internal/droppolicy`.

## Accounts

- **The owner** is `DROP_OWNER_EMAIL`. `--hosted-init` creates a new database with the owner as its only account; an ordinary start refuses a missing database, a database whose accounts lack the owner (an owner change needs explicit maintenance) and a local database (one holding the local account). The owner is always an admin (made so again at every start).
- **Upgrading a development database to 0.1.0.** Back up the project before starting the new binary. If the database holds multiple accounts, sign in as the original owner before upgrading and record the `id` from `GET /api/drop/me`. Supply that ID as `DROP_OWNER_ID` alongside `DROP_OWNER_EMAIL` on the first upgraded start. Core records the binding in the database. You can then remove `DROP_OWNER_ID` from the environment. A database containing only its owner binds automatically.
- **Invite-only.** Other accounts exist only when `Hooks.AllowSignIn` admits an address (`internal/dropserver/accounts.go`): it needs an open (unused, unrevoked) and unexpired invite. Any other address gets the same answer as an invited one, no email and no account.
- **Invites.** An admin invites an address in the reader's Users page (`#/admin/users`), with `drop invite create EMAIL` on the server host (the CLI reaches the hosted server through its private socket and acts as the owner) or through MCP (`drop_write` with `invite.create`). An invite has a role (`user`, `developer` or `admin`), legacy app-count metadata for older clients and lasts 7 days (1-30). Direct invite creation returns a sign-in URL (`https://HOST/#/invite?email=…`, no credential in it) that the admin can share. Direct admin invitations also queue an email. Approving a verified waitlist entry through the Waitlist page queues a welcome email automatically. The invitee signs in there with the ordinary sign-in code email; that first request creates the account with the invite's role and uses the invite up. If they never complete the sign-in, core prunes the account after 15 minutes and the invite opens again.
- **Roles.** Every account is an `admin` or a `user` (one OAuth scope, `drop`). Admins invite, revoke invites and change accounts (`user.set`: role, quota, suspension); nobody changes their own role or suspension, or the owner's. Every call is checked on the server ([Operations](ops.md)).
- **Suspension** ends the account's sessions at once and refuses its sign-ins; an account that has signed in is never deleted (`pb_hooks/account_access.js`).
- Addresses are canonical (trimmed, lower-cased ASCII); case variants are one account.
- Each account sees only its own records: the collection rules filter by owner (admins also read invites and every event), and record writes are not public routes.
- Hosted accounts all carry the same name, so the reader shows email addresses.

## Sign-in

Visitors can also join the waitlist from the sign-in form or its inbox screen. After the visitor accepts the Waitlist Terms, an unapproved address receives a six-digit verification code. A correct code confirms the waitlist entry and preserves the original join date on repeat verification. An invited or existing user receives the usual sign-in email. During deployment, Drop checks the address before sending a code and immediately reports whether it has access. Declining the waitlist stores no entry. First activation still requires acceptance of the Beta service terms.

The reader asks for an email address and sends a sign-in email with a six-digit code and a link. The code is bound to the browser or home-screen app that asked for it, works for 15 minutes and once (shared with the link), and five wrong codes end the request. The link (`/#/login?otpId=…&otp=…`) asks to confirm before it signs in, so a mail scanner cannot spend it. Every request answers the same way whether or not an email was sent, takes at least 250 ms, and is rate-limited per client address, per address and per instance. Password sign-in, `/bundle/login` and `/api/bundle/redeem` answer 404 on the hosted origin.

## Workspace sign-in pilot

Set `DROP_GUEST_IDENTITY_FILE` on a control plane to enable federated sign-in
for compatible official Crew and Atlas guests. The file is private to the
service account and contains one PKCS#8 RSA private key (`private_key`) and
its identifier (`key_id`). A legacy `clients` property is ignored.

Drop uses the app record ID as the client ID and derives the exact HTTPS root
callback from the platform-assigned hostname under `DROP_APP_DOMAIN`. It
checks ownership, app eligibility and the exact callback when issuing and
redeeming a code. The catalog supplies the guest's verification settings
during install or upgrade. On startup Drop also refreshes these settings for
eligible, settled deployments without changing their release, volume or
placement. Guests still create their local session and can deliver email codes
through the node while the issuer is offline.

## What is public

The hosted origin answers only the allowlist in `internal/droppolicy/routes.go` (golden table `internal/droppolicy/testdata/public_routes.json`): the reader, `POST /api/drop/op` and `GET /api/drop/me` ([Operations](ops.md)), `PUT /api/drop/upload/<token>` for a 32-character token (one-time release uploads, anonymous but scoped to one link; [Operations](ops.md#releases)), record reads of `apps`, `invites` and `events` (their rules decide who sees what), realtime and session renewal, the node agent's routes (`POST /api/collections/nodes/auth-with-password` and `auth-refresh`, `GET /api/drop/agent/desired`, `POST /api/drop/agent/report`; node tokens only, [Agent API](agent-api.md)), plus the routes core adds: the sign-in email routes, `/up` (for health checks, on any Host) and, with `--mcp`, `/mcp`, `/oauth/*` and `/.well-known/*`. Everything else answers 404, including the SQL and search reads (`/api/context/*`, which read whole tables and stay local), every record write, `/api/batch`, `/api/files/*`, `/_/` and all local administration. Requests for any Host other than `--domain` are refused.

## Configuration

The service reads these variables from its environment (never from the project):

| Variable | Value |
| --- | --- |
| `DROP_OWNER_EMAIL` | the owner's plain address |
| `DROP_OWNER_ID` | original owner’s account ID on the first 0.1.0 start of an existing multi-account database |
| `DROP_SMTP_FROM` | the sender address of sign-in emails |
| `DROP_SMTP_HOST`, `DROP_SMTP_PORT` | the SMTP server (Resend: `smtp.resend.com`, port `2465` with implicit TLS) |
| `DROP_SMTP_USERNAME`, `DROP_SMTP_PASSWORD` | SMTP credentials (Resend: `resend` and a send-only API key) |
| `DROP_SMTP_TLS` | `tls` (default, implicit TLS) or `starttls` |
| `DROP_KMS_KEY_ID` | optional: the KMS key (key ARN, alias ARN or `alias/NAME`) that new [platform credentials](#platform-credentials) are encrypted under; `--fake-aws DIR` defaults it to a local fake key |
| `DROP_APP_DOMAIN` | optional: the domain of app hostnames (`<slug>.<DROP_APP_DOMAIN>`, for example `bigconfig.space`), set on each app at creation; without it new apps get no hostname |
| `DROP_RELEASE_MAX_BYTES` | optional: a lower release cap in bytes (1048576 up to the default and maximum, 94371840 = 90 MiB) |
| `DROP_AWS_REGION`, `DROP_S3_BUCKET`, `DROP_SSM_PREFIX` | where releases (S3) and secrets (SSM) live, through the default AWS credential chain ([aws.md](aws.md)); `--fake-aws DIR` replaces them with a local directory for testing, only with a loopback `--hosted-http-address` |
| `DROP_REPLICA_BUCKET` | optional: the S3 replica bucket for managed apps with `s3_replica` (each app under `<app id>/`); also the bucket whose per-app request-metrics filters metering manages. Legacy alias `DROP_CREW_REPLICA_BUCKET` is accepted as a fallback. When unset, apps with `s3_replica` in `optional` run in local-only mode. |
| `DROP_USAGE_LOG_BUCKET` | optional: the bucket the replica bucket delivers its S3 server access logs and inventory to; turns [usage metering](#usage-metering) on |
| `DROP_USAGE_LOG_PREFIX` | with `DROP_USAGE_LOG_BUCKET`: the access-log partition root, ending with `/`, before `YYYY/MM/DD/` (`access-logs/ACCOUNT/REGION/REPLICA_BUCKET/`) |
| `DROP_MANIFEST_PROBE_SOCKET` | optional, only on a NibRunner host: send manifest probes to this local `drop agent manifest-probe` socket instead of the nodes ([ops](ops.md#public-manifest-interface)). Without it the control plane needs no KVM: each probe runs on an active node that advertises `manifestProbe` ([agent API](agent-api.md#manifest-probes)), and uploads that need one answer `409 probe_pending` while no such node reports |
| `DROP_USAGE_INVENTORY_PREFIX` | optional: the inventory configuration's folder, ending with `/` (`inventory/REPLICA_BUCKET/CONFIGURATION_ID/`); without it stored bytes are not metered |
| `DROP_REPLICA_SOCKET` | optional: the control socket of the Litestream process that replicates the control-plane database; turns on the [durability barrier](#durability-barrier) |
| `DROP_REPLICA_TIMEOUT` | with `DROP_REPLICA_SOCKET`: the longest one wait for the replica, a duration from `1s` to `60s` (default `5s`) |
| `DROP_CONTROL_LIVE_DB` | optional, with `DROP_REPLICA_SOCKET`: the database path Litestream follows; serve refuses to start when it is not the server's private working database |
| `POLAR_ENVIRONMENT` | optional: `sandbox` (default when Polar is configured) or `production` |
| `POLAR_API_BASE_URL` | optional: Polar API base URL (`https://sandbox-api.polar.sh/v1` for sandbox, `https://api.polar.sh/v1` for production) |
| `POLAR_API_VERSION` | optional: Polar API version sent in the `Polar-Version` request header (`YYYY-MM`, default `2027-01`) |
| `POLAR_ACCESS_TOKEN` | with Polar billing: organization access token (`polar_oat_...`) used by `billing.checkout`, `billing.withdraw` and `billing.portal` |
| `POLAR_WEBHOOK_SECRET` | with Polar billing: Standard Webhooks signing secret (`whsec_...` / `polar_whs_...`) verifying `POST /api/drop/webhooks/polar` |
| `POLAR_PRODUCT_ID_5EUR` | with Polar billing: required Polar product ID for the €5 (500 cents) credit pack; `POLAR_PRODUCT_ID_15EUR` (€15) and `POLAR_PRODUCT_ID_50EUR` (€50) are optional, or override all packs via `POLAR_PACKS` JSON |
| `DROP_USER_DISK_QUOTA_MIB` | optional: retained disk quota per non-admin account in MiB (default `10240`) |
| `DROP_RESERVED_SLUGS` | optional: comma-separated additional reserved app slugs merged with `dropapi.ReservedSlugs` |
| `DROP_EDITION` | optional: `standard` (default, self-serve Drop), `enterprise` (production post-contract Drop Enterprise: metered credits, `Usage` / `Fleet usage` UI, no demo badge or role switcher), or `enterprise_demo` (pre-contract evaluation demo: everything in `enterprise` plus corporate JIT sign-in, instant `User`/`Developer`/`Admin` role switching, and `demo_admin` guardrails; requires `DROP_ENTERPRISE_JIT_DOMAINS`). |
| `DROP_BILLING_MODE` | optional: `prepaid` (default for `standard`) or `metered` (default for `enterprise` and `enterprise_demo`). `metered` tracks pure credit consumption with no personal balance, Polar checkout, overdraft, or credit pauses. |
| `DROP_ENTERPRISE_JIT_DOMAINS` | required for `DROP_EDITION=enterprise_demo`, optional for `DROP_EDITION=enterprise`: comma-separated corporate email domains admitted for JIT 6-digit email sign-in (external domains are silently rejected even if the waitlist is disabled). |
| `DROP_ENTERPRISE_APP_LIMIT` | optional (`enterprise` / `enterprise_demo`): default personal app quota seeded on JIT corporate accounts (1–10,000; defaults to `20` in `enterprise_demo`). |
| `DROP_ENTERPRISE_ORG_NAME` | optional (`enterprise` / `enterprise_demo`): organization display name shown on the sign-in screen and Enterprise Demo header (up to 64 characters). |

The `DROP_SMTP_*` variables are optional when the SMTP account is stored as the `smtp` [platform credential](#platform-credentials): with none of them set the server starts without SMTP and sends no email (never through a local `sendmail`) until one is stored; once any of them is set, core requires and checks them all as before. A stored credential takes precedence. Keep an environment password in a root-owned environment file read by the service manager. The environment settings change only the server's memory; they are never saved into the database.

## Serve

```sh
drop serve --hosted --headless --mcp --domain drop.example.com --db /var/lib/drop/project/drop.db \
  --hosted-http-address 127.0.0.1:8100 \
  --hosted-proxy-header CF-Connecting-IP --hosted-proxy-networks 127.0.0.0/8
```

- `--hosted` requires `--headless`, `--domain HOST` and `--mcp`, and excludes `--ui-dev`, `--tcp-only` and `--port`. Every other hosted option requires `--hosted`.
- `--hosted-init` creates the database on the first start; leave it out afterwards. `--hosted-restore` (excluding `--hosted-init`) invalidates copied browser, email and MCP credentials before serving a deliberately restored backup; Drop discards unused upload links and rotates every node's token key (`Hooks.OnHostedRestore`, `internal/dropserver/restore.go`), so each agent gets a 401 and signs in again with its password. Restore keeps the stored [platform credentials](#platform-credentials): they are KMS envelopes that open only for this domain with `kms:Decrypt` on their key, so a copied backup alone does not reveal them; re-set any that were rotated after the backup was taken. Restore also clears the backup’s pending SSM deletions. A parameter may have been recreated since the backup. Inspect `SELECT parameter FROM drop_secret_deletions` in a read-only copy of the backup and reconcile its entries with the restored app declarations and the current parameter store before removing any orphaned parameter. Rotate the node passwords too (`drop node rotate-secret`) if the backup may have been copied.
- `--hosted-http-address IP:PORT` is the plain HTTP listener, a literal IP and a port (default `:80`). Bind it to loopback when the proxy runs on the same host.
- `--hosted-proxy-header` and `--hosted-proxy-networks` go together. The header is `CF-Connecting-IP` (Cloudflare Tunnel) or `X-Forwarded-For` (a load balancer; the rightmost entry is used), and the networks are the comma-separated CIDR prefixes the proxy connects from. Only then does Drop key its per-client limits on the real client; without them every request counts as the proxy's address. A prefix that would trust every peer is refused.
- Hosted mode keeps only a private local socket (for `stop`, `status`, the local key and the owner's account commands `invite`, `user` and `op`), never a loopback TCP port, so the CLI's app commands (`add`, `list`, `sql` and the others) do not run against a hosted server.
- The plain HTTP server's write timeout is 5 minutes, so long-lived streams (realtime) reconnect; idle connections close after 120 s.

### Release uploads through the proxy

Releases reach Drop as one `PUT /api/drop/upload/<token>` whose body is the executable, up to 90 MiB (`dropapi.MaxReleaseBytes`; decision 2). The proxy in front must pass that request whole:

- **Body size.** Allow request bodies of at least 92 MiB (96468992 bytes) on `PUT /api/drop/upload/*`: the 90 MiB cap plus headroom. Drop itself accepts public bodies up to 92 MiB (`Policy.PublicBodyLimit`) and answers 413 `release_too_large` above the release cap. Cloudflare (tunnel or proxied DNS) limits request bodies to 100 MB on the Free and Pro plans, which is why the cap is 90 MiB; never raise `DROP_RELEASE_MAX_BYTES` above it (Drop refuses to). An AWS Application Load Balancer has no request body limit. nginx needs `client_max_body_size 92m;` (its default is 1 MiB), and Caddy `request_body { max_size 92MB }` if a limit is set.
- **Time.** The upload must finish within the server's 5-minute read timeout (about 2.5 Mbit/s for a full 90 MiB release); keep the proxy's own request and idle timeouts at least as long (an ALB's idle timeout defaults to 60 s, which a steady upload never hits).
- **Path and method.** A path-filtering proxy must pass `PUT` to `/api/drop/upload/*` with the request unbuffered or buffered whole; do not strip `Expect: 100-continue` (curl sends it, and Drop answers a refused link before reading the body).
- **Logs.** The token in the path is a credential until the link is used or expires (15 minutes). Drop logs the route as `/api/drop/upload/[redacted]`; keep the proxy's access log from recording the path too (or keep that log private).


### Development: Cloudflare Tunnel

Drop's development instance runs behind the existing `crew-dev` tunnel: an ingress rule `drop-dev.bigconfig.space → http://127.0.0.1:8100` before the catch-all, and proxied `drop-dev` and `*.bigconfig.space` DNS records. Cloudflare limits request bodies to 100 MB, which is why releases are capped at 90 MiB.

```sh
drop serve --hosted --headless --mcp --domain drop-dev.bigconfig.space --db /var/lib/drop/project/drop.db \
  --hosted-http-address 127.0.0.1:8100 --hosted-proxy-header CF-Connecting-IP --hosted-proxy-networks 127.0.0.0/8
```

### Launch: load balancer

Behind an AWS Application Load Balancer, listen on `0.0.0.0:8100`, use `--hosted-proxy-header X-Forwarded-For` and list the load balancer's subnets in `--hosted-proxy-networks`, and restrict the security group to the load balancer.

## Check

1. `curl -fsS https://HOST/up` answers 200.
2. `curl -s -o /dev/null -w '%{http_code}' https://HOST/api/context/schema` answers 404.
3. `https://HOST/.well-known/oauth-protected-resource` names `https://HOST/mcp`, and an anonymous `POST https://HOST/mcp` answers 401.
4. Sign in as the owner in a browser with the emailed code; the Users link appears.
5. On the host, `drop --db /var/lib/drop/project/drop.db invite list` answers `{"invites": [], …}` (run as the service user, so it finds the server's private socket).
6. A release upload passes the proxy: as an admin or developer, request a one-time upload link (`catalog.upload` or `developer.build_upload`) and `curl -fT ./hello URL` with a linux/amd64 executable (build `tests/fixtures/hello`) answers 200; an 80 MiB executable must pass as well.

## Usage metering

With `DROP_USAGE_LOG_BUCKET` and `DROP_USAGE_LOG_PREFIX` set, `drop serve` runs the usage collector a minute after it starts and then every 15 minutes; `drop usage collect` (as the owner on the server host, through the private socket) runs it once. Each run:

1. lists the access-log objects of the last three UTC days (`<DROP_USAGE_LOG_PREFIX>YYYY/MM/DD/`; S3 delivers logs late and out of order, which is why the cursor is the set of processed keys), reads each object not yet processed with a strict parser (malformed lines are counted and skipped) and adds its records to `app_usage_hourly` together with the object's cursor row in one transaction, so a crash or restart never counts an object twice. Only keys whose first segment is a Drop app id count; requests S3 refused (401, 403) count only as denied. An object S3 delivers more than two days late is not read;
2. reads the newest inventory report under `DROP_USAGE_INVENTORY_PREFIX` once into `app_usage_daily`;
3. reconciles the replica bucket's per-app request-metrics filters (CloudWatch `AWS/S3` request metrics, filter id = app id), when `DROP_REPLICA_BUCKET` (or legacy `DROP_CREW_REPLICA_BUCKET`) is set;
4. checks every app's month against its limits ([Operations](ops.md#usage)): soft alerts are events; a hard limit also stops the app once.

The server reads only the log bucket (`s3:ListBucket`, `s3:GetObject`) and changes only the replica bucket's metrics configurations (`s3:PutMetricsConfiguration`, which also authorizes their deletion, `s3:GetMetricsConfiguration`, `s3:ListBucketMetricsConfigurations`); it never reads replica objects. It stores counts only: no requester, address or request id from a log reaches the database or the server log. In a test, `--fake-aws DIR` reads logs from `DIR/usage/logs/<key>` and keeps filters in `DIR/usage/metrics/` (still with the variables above).

#### Retiring per-app request metrics

Before retiring the filters, match an active small app’s first-level prefix and UTC day in both the Storage Lens Advanced expanded-prefix activity export and the payer’s CUR split-allocation export. Verify uploaded and downloaded bytes in Lens and storage and Tier 1/2 request costs in CUR. An S3 inventory entry alone cannot establish either export’s coverage. Enable activity metrics and expanded-prefix export for the replica bucket and configure Billing and Cost Management publishing at prefix depth 1. The payer must enable Amazon S3 split allocation and include split data and resource IDs in CUR. Compare the resulting figures and monitoring costs over complete billing days. [AWS prefix reporting setup](https://docs.aws.amazon.com/AmazonS3/latest/userguide/storage-lens-cost-and-usage-reports.html)

Once both reports are verified, set `DROP_USAGE_REQUEST_METRICS=off` on the control plane and restart it. This stops both operations and the periodic collector from managing per-app request metrics. Existing S3 configurations continue to emit metrics until removed. List the replica bucket's metrics configurations, match both ID and prefix against the managed apps, then remove those configurations. A rollback to the default `on` restores reconciliation. Access log and version inventory collection continue independently.

### drop-ax41

The stack `drop-ax41-workloads` (`deploy/drop-ax41/workload-identity.yml`) delivers the replica bucket's partitioned access logs and a daily all-versions CSV inventory to the log bucket, and `access-drop-ax41` (`access.yml`) gives the server's IAM user the metering policy. Add to the server's environment (`/etc/drop/server.env`, beside `DROP_REPLICA_BUCKET=pocketcontext-drop-ax41-replicas-224391044680`):

```sh
DROP_USAGE_LOG_BUCKET=pocketcontext-drop-ax41-logs-224391044680
DROP_USAGE_LOG_PREFIX=access-logs/224391044680/eu-north-1/pocketcontext-drop-ax41-replicas-224391044680/
DROP_USAGE_INVENTORY_PREFIX=inventory/pocketcontext-drop-ax41-replicas-224391044680/daily-all-versions/
```

`DROP_AWS_REGION=eu-north-1` (in `/etc/drop/aws.env`) is the region of both buckets. Restart the server, then check:

1. The server log says `usage metering on`.
2. `drop --db /var/lib/drop/project/drop.db usage collect` answers `objects_listed` > 0 and `errors: []` (an `AccessDenied` error names the missing permission). `filters_created` counts the Crew apps that had no filter yet; `aws s3api list-bucket-metrics-configurations --bucket pocketcontext-drop-ax41-replicas-224391044680` lists one per Crew app.
3. `drop ... usage show SLUG` shows the app's last hours. The first inventory appears the day after the configuration was created.

## Remote MCP

See [MCP](mcp.md).

### Set up workload identity once per node

The host S3 proxy signs two-minute RS256 assertions in memory and exchanges them for an app-scoped STS session for authorized requests. At startup the Drop agent removes legacy role and token files from its managed app directories. Previously issued STS sessions retain their AWS expiry.

Use the operator's AWS profile and region. From the repository root, deploy the stack in two stages. IAM validates the published discovery document when creating the provider.

1. Run `aws cloudformation deploy --stack-name drop-workloads --template-file deploy/walter-aws/workload-identity.yml --capabilities CAPABILITY_IAM`. Obtain IssuerURL, IssuerBucket and ReplicaBucket from the stack outputs.
2. On the node, create a root-only directory and a new PKCS8 RSA signing key. Keep the private key on the node. Use a fresh filename when rotating keys.

   ```sh
   sudo install -d -m 0700 /etc/drop/workload-identity /etc/nibrunner/workload-identity
   sudo sh -ec 'umask 077; test ! -e /etc/drop/workload-identity/key.pem; openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:3072 -out /etc/drop/workload-identity/key.pem'
   sudo /usr/bin/python3 deploy/walter-aws/publish-issuer.py "$ISSUER_URL" "$PUBLIC_DIR" /etc/drop/workload-identity/key.pem
   ```

3. Upload the two public documents with the operator profile. The export utility uses Python cryptography on the operator host. The agent signs in Go.

   ```sh
   aws s3 cp "$PUBLIC_DIR/keys.json" "s3://$ISSUER_BUCKET/keys.json" --content-type application/json --cache-control 'public,max-age=60'
   aws s3 cp "$PUBLIC_DIR/openid-configuration" "s3://$ISSUER_BUCKET/.well-known/openid-configuration" --content-type application/json --cache-control 'public,max-age=60'
   curl -fsS "$ISSUER_URL/keys.json" | cmp - "$PUBLIC_DIR/keys.json"
   curl -fsS "$ISSUER_URL/.well-known/openid-configuration" | cmp - "$PUBLIC_DIR/openid-configuration"
   aws cloudformation deploy --stack-name drop-workloads --template-file deploy/walter-aws/workload-identity.yml --capabilities CAPABILITY_IAM --parameter-overrides EnableRole=true
   ```

4. Configure the agent environment with `DROP_IDENTITY_ISSUER` (IssuerURL), `DROP_IDENTITY_ROLE_ARN` (SharedRole) and `DROP_IDENTITY_KEY_FILE` (the private key path). The default audience is `sts.amazonaws.com`. Upgrade the control plane first, then install the same release’s agent and host-services units on every storage-capable node. Both services need the node secret and node connection configuration. The host-services unit loads `node-secret` from `/etc/drop/agent.secret`. Restart both units and verify a funded request and a denied zero-credit request before enabling new apps. Set `DROP_REPLICA_BUCKET` (or legacy `DROP_CREW_REPLICA_BUCKET`) to ReplicaBucket and `DROP_AWS_REGION` to its region on the Drop server. Reload systemd and restart the affected services. The release storage bucket and replica bucket serve different purposes.
5. The proxy exchanges the assertion for a shared-role session and signs requests on the host. The signed subject and app_id principal tag identify the same app. The role allows ListBucket with an app-prefixed request and object operations under that prefix. Confirm access to its own prefix and denied access to the root and another prefix.
6. For signing-key rotation export both the old and new keys in one invocation. Publish that combined JWKS, verify the public document and allow cache propagation. Switch the proxy’s key path and restart its service. Verify STS accepts the new key, then wait until every old assertion has expired before publishing a JWKS containing only the new key.

## Placement pools

Put a node in Drop's shared placement pool with `node.set_pool` (`drop node set-pool NODE shared`, or Pool in the reader's Nodes page). A node in no pool takes only explicit `placement.set`. Only include hosts with the required Crew services. Nodes run with host SMT active (NibRunner's `[host_security] allow_active_smt = true`), because Drop admits every executable it deploys: catalog releases are reviewed, and custom apps come only from developer accounts that admins invite. SMT is not a reason to keep a node off this list. To reserve a node for the instance owner's own apps, put it in the `owner` pool instead. Only apps owned by the instance's bound owner account can use this pool. Each node must belong to at most one pool. Drop checks the node's current active/online/ready status and hard RAM and disk limits inside the placement transaction. CPU is a proportional cgroup weight (`1×–8×` → `cpu.weight` `100–800`), never summed across apps as a placement cap; Drop checks only that an app's guest vCPU count fits the host's total vCPU count. For RAM, always-running apps must fit within total guest memory capacity; once 24-hour guest memory telemetry is present, Drop allows controlled oversubscription of `on-request` apps while keeping the 24-hour peak awake VMM-committed memory plus the new app (with VMM overhead) within 85% of total guest capacity, and prefers the eligible node with the most remaining peak headroom (falling back to static unreserved memory before telemetry arrives). For disk, Drop enforces `capacity.cacheBytes` minus a 24 GiB reserve (snapshots plus max-tier resize staging) across all placed apps on the node (including stopped and archived volumes and worst-case sleep snapshots), and checks `allocatable.cacheBytes` before allocating or growing a volume. Retries keep an existing volume on its node. An unavailable host produces a retryable capacity error (`no_capacity`) and preserves the app and uploaded release.

Before enabling new invited-account activation, publish the owner-approved Terms of Service and Privacy Policy at distinct HTTPS URLs. Set `DROP_TERMS_URL`, `DROP_PRIVACY_URL` and `DROP_TERMS_VERSION` on the server and restart it. The hosted reader obtains all three from the public auth-mode response each time it opens. The same reader build works with a new approved version. The PocketContext-operated service ships immutable legal versions on its own HTTPS origin: `2026-11-26` (original Beta terms) and `2026-12-05` (`/#/legal/2026-12-05/terms` and `/#/legal/2026-12-05/privacy`, adding Polar Merchant of Record billing, 3-year end-of-year credit validity, German B2C statutory withdrawal notice and model form, and Polar GDPR transfer disclosures). These pages open before sign-in. Use a new immutable version for a changed document. An incomplete configuration closes new invited-account activation (`activation_closed`). Returning verified accounts and the instance owner retain their sign-in flow.

### Production control plane on EC2

Since 29 November 2026 the production control plane runs on a single ARM64 EC2 instance in Stockholm. The deployment repository owns its systemd units, CloudFormation stacks and recovery scripts. Its operator runbook describes the active replica prefix, the single-writer fence, the verified cold restore and rollback. The EC2 instance profile supplies AWS credentials. SMTP and DNS are stored as domain-bound KMS envelopes. Nodes inspect manifests through their dedicated local helpers. AX41 continues serving its assigned apps and retains its fenced control-plane copy. [EC2 deployment runbook](https://github.com/pocketcontext-labs/drop-ec2/blob/main/guest/README.md)

### Previous AX41 control-plane replica configuration

The optional host service in `deploy/drop-ax41/drop-control-litestream.service` runs Litestream 0.5.18 as the Drop service user. It follows PocketContext Core's private working database while Drop serves. The project database is periodically replaced by atomic snapshot and is unsuitable as the replication source.

Deploy the updated `deploy/drop-ax41/access.yml` to the existing `access-drop-ax41` stack with its admin credentials and existing parameters. Its retained, encrypted and versioned control-plane bucket is separate from the app replica bucket. Only the server receives the new object permissions. Install the upstream Litestream 0.5.18 Linux amd64 executable as `/usr/local/bin/litestream` (executable SHA-256 `f2d452c1527be81f06d5f135655b81b0e8d9a338cb4c2825cf2243134bc2dbd6`). Install the shipped nonsecret YAML, readable by the Drop service user, as `/usr/local/share/drop/control-litestream.yml` and the unit under `/etc/systemd/system/`. Set the following in root-owned `/etc/drop/control-replica.env`, mode 0600, substituting the actual account and verified private working path for the running project.

```ini
AWS_REGION=eu-north-1
DROP_CONTROL_LIVE_DB=/var/lib/drop/.cache/pocketcontext-drop/4dc82c906e280ddd/live/data.db
DROP_CONTROL_REPLICA_URL=s3://pocketcontext-drop-control-ax41-ACCOUNT/control
```

Run `systemctl daemon-reload` and `systemctl enable --now drop-control-litestream.service`. For a scratch restore, run the following as the service user with the same environment as the replication unit. The restored database contains private account data. Keep the scratch directory private and remove it after the drill.

```sh
set -eu
umask 077
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
litestream sync -wait -socket "$DROP_REPLICA_SOCKET" "$DROP_CONTROL_LIVE_DB"
litestream restore -config /usr/local/share/drop/control-litestream.yml -o "$scratch/drop.db" "$DROP_CONTROL_LIVE_DB"
python3 - "$scratch/drop.db" <<'PYTHON'
import sqlite3
import sys
from pathlib import Path

uri = Path(sys.argv[1]).as_uri() + "?mode=ro"
with sqlite3.connect(uri, uri=True) as db:
    if db.execute("PRAGMA integrity_check").fetchall() != [("ok",)]:
        raise SystemExit("SQLite integrity check failed")
print("SQLite integrity check passed")
PYTHON
```

For disaster recovery, fence the old Drop writer and its Litestream service. Restore into an empty project with a fresh private cache and verify integrity. To resume from the newest replica after a host loss, start normally (without `--hosted-restore`): every start reconciles with the nodes before serving desired documents ([resume after failover](#resume-after-failover)); disable a node lost with the host so the barrier can open. Follow the hosted restore procedure above, including SSM reconciliation and a first start with `--hosted-restore`, when restoring an older point in time or a replica that may have been copied. Before enabling replication on the recovered instance, configure the new working path and a fresh replica prefix under `control/` to preserve the previous history.

Run `deploy/drop-ax41/test-control-replica.py` after `make build` with Python, `aiosmtpd`, Moto's server extra and Litestream 0.5.18 on PATH to exercise the same configuration against loopback S3. It runs the server with the durability barrier on and Litestream's own interval stretched to an hour, so the restored database proves that the barrier's sync requests uploaded the commits.

The shipped configuration uses `sync-interval: 1s`: Litestream uploads changes about every second, which bounds what a host loss can lose and keeps the barrier's own sync requests small.

### Durability barrier

Litestream replicates asynchronously, so a database restored after a host loss can miss its last seconds. Where a commit leads to something outside the database that a restore cannot take back, the barrier waits, after the commit and before that effect, until Litestream has uploaded the commit. Turn it on by giving `drop.service` the replication unit's socket, with the drop-in `deploy/drop-ax41/drop-replica-barrier.conf` installed as `/etc/systemd/system/drop.service.d/replica-barrier.conf`:

```ini
[Service]
Environment=DROP_REPLICA_SOCKET=/run/drop-control-litestream/litestream.sock
Environment=DROP_REPLICA_TIMEOUT=5s
```

Optionally also set `DROP_CONTROL_LIVE_DB` to the value in `/etc/drop/control-replica.env`, so serve refuses to start on a mismatch. Run `systemctl daemon-reload` and restart `drop.service` (the replication unit restarts with it). The log shows `drop: durability barrier on`. Without `DROP_REPLICA_SOCKET` there is no barrier and no dependency on Litestream: tests and local development behave as before.

The server speaks Litestream 0.5.18's control protocol itself (`internal/replica`): `POST /sync` over the Unix socket with `{"path": <working database>, "wait": true, "timeout": <s>}`, the request `litestream sync -wait` sends. It sends core's private working database path and accepts only a 200 answer whose `status` is `synced` or `no_change` and whose `replicated_txid` is at least its `txid`. This is Litestream's control API, not a versioned contract: check it, with the operator test above, before changing the Litestream version. The barrier never waits inside a transaction, so other writes go on. Concurrent waiters share one sync request: a waiter joins the next request that has not started yet, so the request that releases it always started after its commit.

The barrier covers:

| Where | What waits |
| --- | --- |
| `secret.set` | the answer, after the SSM put and the committed version pin |
| `secret.delete` | the answer and the SSM delete, after the committed removal and its cleanup entry |
| `node.create`, `node.rotate_secret` | the answer carrying the node's password |
| `app.delete` | the answer accepting the deletion |
| Any replayed idempotent answer | the replay |
| `PUT /api/drop/upload/<token>` | the answer, after the link is spent and the release recorded |
| `GET /api/drop/agent/desired` | the desired document, so a node acts on deployments, moves and volume deletions only once the replica holds them |
| `GET /api/drop/agent/backup-jobs` | the job list, when it holds a capture or restore job |
| Secret cleanup worker | each round of queued SSM deletes |
| App cleanup worker | each round of S3 replica, release and SSM purges |
| Backup maintenance | each round of expired backup purges |
| Mail worker | each message (waitlist codes and links, admin invitations, restore notices) |
| DNS sync | each round of record changes, after reading the placements |

Deployments, placements, moves and their commits in agent reports need no barrier of their own: a node learns of them only through its desired document, and DNS only through the sync. Per-app metrics filters are reconciled from the database by the collector and need none. Core's sign-in codes and links are core's own and outside the barrier.

When a wait fails (Litestream stopped, the socket missing, an error answer, or the timeout), the server performs no effect and answers a retriable error:

| Case | Result |
| --- | --- |
| Operation answers | 503 `replica_unavailable`; the change is committed locally and replicates later. A replay with the same key waits again. `node.create` and `node.rotate_secret` store no result: rotate the node's secret again (a retried `node.create` answers `node_exists`). |
| `secret.set` | The new SSM version exists and the database pins it locally. After a host loss the restored database pins the previous version, which SSM still holds (SSM keeps a parameter's last 100 versions). Setting the secret again is safe. |
| `secret.delete` | The value stays in SSM and the cleanup entry stays queued; the cleanup worker deletes it after a successful wait (within a minute). Until then `secret.set` of the same name answers 503 `replica_unavailable` instead of deleting inside its transaction. After a host loss the restored database still declares the secret, and SSM still holds it. |
| Desired document | 503 `desired_unavailable`; the node keeps what runs and retries. |
| Upload | 503 `replica_unavailable`; the link is spent. After a host loss the restore has it unused, and `--hosted-restore` invalidates it; the stored bytes are content-addressed and harmless. |
| Workers | The round is skipped; queued work stays and runs on the next round. A message gets its lease back without spending an attempt. |

The SSM put of `secret.set` stays inside the writer transaction, before the version pin commits: moving it out would not change these outcomes, because a put is additive (a new version) and an unreferenced version is never read. Only deletes destroy data, and they always run after a successful wait.

A wait costs one Litestream sync: a local WAL read plus one S3 upload of the new pages (expected tens to a few hundred milliseconds to S3 in eu-north-1; about 10 ms against a local file replica). It is logged as `Drop slow replica barrier` (`what`, `ms`) above 500 ms and `Drop replica barrier failed` (`what`, `ms`, `error`) on failure, never with an input; the operation's total time stays in `Drop slow operation`. While Litestream is down, every covered operation answers 503 and nodes keep what runs, so restart the replication unit, or remove the drop-in, before longer Litestream maintenance.

### Private Beta S3 pricing

Normal replica S3 traffic is included within each app's node proxy limits (rate, object size, stored-bytes quota and monthly download budget) and monthly usage collector limits. Access logs and inventory continue to measure traffic, stored versions and quotas. Separate app backup storage accrues daily charges against the account's credit balance and overdraft allowance.

### App backup storage

Set `DROP_BACKUP_BUCKET` on the control plane to the dedicated encrypted, versioned bucket for downloadable app backups. The AX41 access stack defines this bucket and exports its name as `WorkspaceBackupBucket`. Deploy the updated access stack before configuring the variable. The node uses its authenticated connection to Drop to transfer archives. Guest workload roles need no access to the backup bucket. Keep the bucket separate from guest replicas, application releases, and the control database replica.

A verified Crew archive accrues charges for its stored byte-seconds until the end of its seven-day retention period. Drop fixes the storage rate in microcredits per GiB-month when the archive becomes available. It uses the actual days in each UTC calendar month, carries fractional microcredits per account and settles daily plus a final partial day. Credits lists these debits under **Backup storage**. Replica inventory meters app-prefixed objects separately. The dedicated backup bucket uses the `backups/` prefix.

Enabling backups and starting a capture require spendable credits. Disabling the policy cancels pending captures. A ready archive remains downloadable through its original expiry even if the source app is deleted or the balance runs out. Charges are capped at spendable credits, and adding funds resumes billing from the top-up time.

## Platform credentials

The control plane can keep its own credentials for outside services in its database, so a replacement machine (an EC2 instance with gp3) needs nothing beyond an IAM instance role, a Litestream restore of the database and a minimal environment (owner, domain, region and buckets, `DROP_KMS_KEY_ID`). The names are `smtp` (the sign-in email account: host, port, username, password, from, tls) and `dns` (the Cloudflare zone ID and API token of [per-app DNS](#per-app-dns-records)). Admins store them with `platform_credential.set` ([Operations](ops.md#platform-credentials)).

- **Envelope encryption.** The database is replicated to S3 by Litestream and copied into backups, so a plaintext value there would turn every replica into a key to the mail account and the zone. Each value gets its own 256-bit data key from KMS `GenerateDataKey` under `DROP_KMS_KEY_ID`, is sealed in process with AES-256-GCM, and only the ciphertext, the wrapped data key, the key ARN and the encryption context are stored ([Data model](data-model.md#platform-credentials)). The encryption context is `{"drop:purpose": "platform-credential", "drop:credential": NAME, "drop:domain": HOST}` (HOST is `--domain`); the GCM authenticated data also carries the version, so an envelope never opens under another name, instance or version. Changing `--domain` therefore makes stored values unreadable: store them again.
- **Use.** At start (after core's hosted setup) the server decrypts every stored value with KMS `Decrypt` through the default credential chain (the instance role), keeps it in memory only and logs `Drop uses a stored platform credential` with the name and version. A stored value takes precedence over the environment (`DROP_SMTP_*`, `DROP_DNS_ZONE_ID` and `DROP_DNS_TOKEN_FILE`), which stays the fallback: an instance with nothing stored behaves exactly as before. A value that does not open (KMS unreachable, access denied, another domain's envelope) is logged with its name and AWS error code, retried every minute, and meanwhile the environment configuration (if any) stays in use; `platform_credential.list` shows it as `pending`. Setting or deleting a value takes effect at once, without a restart. A stored `dns` value is used only with `DROP_APP_DOMAIN`.
- **App secrets are unaffected.** They stay in SSM, written by a server that cannot read them ([AWS](aws.md#secrets-in-ssm)).
- **AWS access itself is never stored.** The server uses the SDK's default credential chain; on EC2 that is the instance profile, so `/etc/drop/control-aws.env` (an IAM user's access key) is not needed there. `deploy/control-plane-role.yml` is the instance role's policy as a template ([AWS](aws.md#control-plane-instance-role)).
- **Restore.** `--hosted-restore` keeps the stored values (see [Serve](#serve)). Moving the control plane to a new machine is a restore of the same database for the same domain, so the values open there as soon as the new instance's role may decrypt them.
- **Moving AX41's values in.** On the running server, as root: write the JSON to a root-only temporary file and run `drop --db /var/lib/drop/project/drop.db op platform_credential.set - < FILE` (the value never appears on a command line), then `op platform_credential.list` shows `in_use: database`; remove the file. After both are stored, the `DROP_SMTP_*` variables and the DNS token credential can be removed from the unit.

## Per-app DNS records

Every node can run its own Cloudflare Tunnel, which routes the app domain to the node's private gateway (drop-node sets it up). The agent reports the tunnel ID (`DROP_AGENT_TUNNEL_ID`), and the control plane keeps one proxied CNAME per placed app, `<hostname>` to `<tunnel-id>.cfargotunnel.com`, so any node can serve any app and a move changes the record. Turn it on with:

| Variable | Value |
|---|---|
| `DROP_DNS_ZONE_ID` | The Cloudflare zone of `DROP_APP_DOMAIN` (32 hex characters) |
| `DROP_DNS_TOKEN_FILE` | A file holding a Cloudflare API token with Zone DNS Edit on that zone, for example a systemd credential (`LoadCredential=dns-token:…`, `DROP_DNS_TOKEN_FILE=%d/dns-token`) |

Both need `DROP_APP_DOMAIN`. Instead of the two variables, the zone and token can be the stored `dns` [platform credential](#platform-credentials), which takes precedence. The server syncs after every successful change (a placement, move, archive or deletion shows in DNS within seconds) and every 30 seconds. It touches only CNAME records whose comment is `drop-managed`, never takes over a name that already has another record, and leaves other records in the zone alone, so a wildcard can keep serving apps on nodes without a tunnel during a migration. Afterwards, keep the wildcard pointed at a tunnel route that answers 404 (for example the control plane's tunnel without an app route) instead of deleting it: a new app's record can take a few seconds after placement, and without a wildcard an early visitor's resolver caches the missing name for the zone's negative TTL (1800 s on Cloudflare). Apps that are archived, unplaced or on a node that is disabled or reports no tunnel lose their record. A failed read of the database or the zone changes nothing.

An app runs on exactly one node, because its microVM is the single writer of its SQLite database. A move therefore stops the app on the old node before the new node starts it. Cloudflare's edges can keep resolving the old tunnel for up to about five minutes, so during that window some requests reach the old node and get 503 (measured: about four minutes). A new app can likewise get the wildcard's 404 until its record settles. Drop accepts this window by design. It does not run an app on two nodes, forward between nodes or keep a standby to hide it. The token stays in memory and never reaches a log, an event or an error.

## Moves

An app runs on exactly one node, and its microVM is the single writer of its SQLite database, so a move is two-phase and the control plane decides every step. NibRunner and the agent only apply their desired documents and report (`internal/dropserver/moves.go`; wire fields `DesiredApp.Handoff` and `AppReport.Fence` in [Agent API](agent-api.md)).

1. **Start.** `placement.set` to another node, for a placed app with a release, checks the target as for a placement (active, room) and starts a move: `placements.node` stays the source, `moving_to` names the target, `move_seq` goes up by one and `move_deadline` is two minutes ahead (`dropapi.MoveTimeoutSeconds`). The source's desired entry turns `stopped` with `handoff` = `move_seq` (the rest of the entry unchanged); the target receives nothing for the app, but its room is reserved. DNS stays on the source.
2. **Fence.** The source's agent stops the VM through NibRunner (terminate hook), keeps the app's S3 access until NibRunner reports the VM stopped, then cuts it and reports `fence {seq, hookOutcome}` in the app's entry.
3. **Commit.** A fence from the source for the current `move_seq` with `hookOutcome` `ok` (or `none`: no VM was running), before the deadline and while the target is still active, commits in the report's transaction: `node` becomes the target, `generation` goes up, the move fields clear, other nodes' reports are deleted, a `placement.moved` event is written (`actor_node` the source) and both nodes' `desired_seq` go up. The DNS sync runs right after the commit. The target then starts the app and restores its data from the app's replica.
4. **Abort.** Anything else aborts and the app stays on the source, whose entry returns to its normal desired state: a fence for the current seq with outcome `error`, `timeout` or `unreachable` (the newest writes may exist only on the source's disk), a fence after the deadline, a target that is no longer active, or no fence by the deadline (a background loop checks every 5 seconds). Each abort writes `placement.move_aborted` with its reason. `move_seq` is kept, so a late fence never matches a later attempt; fences with another seq, from another node or for an app that is not moving are ignored.

A restarted server does not time out moves until its [resume barrier](#resume-after-failover) opens, and a node that reports running an app placed elsewhere keeps the app stopped on its placed node; after a restore from the replica that lost a move's commit, the target's report adopts the move instead of aborting it.

One move runs at a time per app: repeating it is idempotent and a different `placement.set` answers 409 `move_in_progress` until it commits or aborts. A move from a node that cannot report (disabled, offline) always aborts at the deadline. `placement.clear` during a move removes the placement: the source stops the app as a tombstone and the target never received it. The source keeps its volume after a commit, as after any move.

To evacuate every app from a node in one step — either live maintenance (draining an online node and starting fenced moves) or dead-node emergency recovery after fencing — use [`node.evacuate`](ops.md#nodes-and-placements) (`drop node evacuate`). For a confirmed dead host, follow the [Dead Node Emergency Runbook](runbooks/dead-node-emergency.md).

## Resume after failover

Litestream replicates the control-plane database asynchronously (every 1–10 s), so a database restored after a host loss can lack its last committed transactions while the node agents and NibRunner keep acting on them: a move's commit (the target already runs the app), a deployment (a node runs its deployment ID), desired documents the agents already applied. The server treats the nodes as a second source of truth on every start, whether after an ordinary restart or a restore, with no option to set (`internal/dropserver/resume.go`):

1. **Barrier.** At start the server notes every node that is not disabled and whose stored heartbeat is at most one hour older than the newest one. Until each of them has reported, the desired route answers 503 `desired_unavailable` (the agents keep what runs and report at once) and no move times out. A node that will never report again (for example one lost with the control plane's host) holds the barrier until an admin disables it (`drop node set-state NODE disabled`); disable it only when its host is down, because its VMs would otherwise keep running. When the barrier opens every node's `desired_seq` goes up once, so every agent pulls at once. On an ordinary restart this takes one report interval (30 s at most).
2. **Desired seqs.** A node that reports a `desiredSeq` above its stored one, or the same seq with another `desiredHash`, gets a `desired_seq` above it: the server never issues a seq the agent has already applied.
3. **Deployment numbers.** A deployment number a node reports holding above the app's own becomes the app's floor (`drop_deployment_floors`); the next deployment goes above it. A deployment issued while the barrier is closed, before the node that ran the lost one reported, is issued again above the floor when the barrier opens. A deployment ID therefore never names two contents (NibRunner would keep the old release running under a reused ID).
4. **Never two writers.** An app a node reports it may still run (`live`) although it is not placed there is a holding (`drop_node_holdings`); while another enabled node holds an app, its placed node receives it `stopped`, until the holder reports it down. This also covers an app cleared and placed on another node while its old node still stops it.
5. **Adoption.** While the barrier is closed, a node that applied a document the database lost and runs an app placed elsewhere, or moving to it, proves the move committed: when the app's placement history names the node and the placed node has not reported the app running, the placement follows the node (`placement.adopted`, generation + 1, DNS follows). Without that history the app stays stopped on its placed node until the holder, which no longer receives it, has stopped it.

Only a node named by an app's placement history, or a node ahead of the database while the barrier is closed, can take a holding or raise a floor, so a node cannot stop or renumber apps it never ran outside a restart.

What the nodes cannot tell is lost with the transactions and must be repeated by hand after a restore from the replica: operations of the last seconds before the host loss, including a `node.rotate_secret` (the agent then reports a refused sign-in: rotate again and install the new password), a suspension, a role change or an invite. A consumed one-time upload link may work once more until it expires. `--hosted-restore` remains the deliberate restore of an older backup, with its credential invalidation and catalog stops (Serve). For dead-node app evacuation after a node loss, see the [Dead Node Emergency Runbook](runbooks/dead-node-emergency.md).

## Slow operations

An operation that takes longer than 500 ms writes `Drop slow operation` with its name (`op`) and duration (`ms`) to the server log, PocketBase's log database (`auxiliary.db` in the project's private cache). It never records the input or the caller.

### Offline deployment grants

The control plane issues grants to funded eligible deployments independently of daily S3 billing exports. Configure
`DROP_OFFLINE_GRANT_RETENTION_DAYS` (1–3660) and the replica barrier. Each funded
PUT or multipart part reserves one request, bounded egress and the new version's
bytes for that many days. Completing a multipart upload also reserves the
final version. The proxy signs its exact size, using the client's declared
size or S3's authenticated part sizes. Choose the retention horizon for the account's storage
policy. This setting does not delete objects or versions.

Enable `DROP_AGENT_OFFLINE_GRANTS=true` for the node agent and host services.
Place a funded app on a node whose NibRunner reports compute guard readiness,
with S3 through host services. During the upgrade, verify a fresh agent report and grant for each funded placement. Zero-credit trials continue
under their existing trial policy.

Within a UTC day the control plane splits available microcredits evenly between
compute and S3 (an odd microcredit goes to S3). Within each pool it weights the
eligible apps by their recorded execution units across the account's nodes. Only
uncommitted funds enter a new allocation. At rollover, apps waiting for
another node to close yesterday's grant still count in the weight denominator.
Their shares stay available for later issuance. A node reporting first cannot
take those shares. A published grant remains bound to
its node ledger and deployment even after a resize or move. Once the old node
reports its grant closed, a replacement generation can use available funds.
When the control plane is unreachable each node can use its current unexpired
grant through regional STS and S3. The agent reconciles cumulative receipts on
reconnect. A replacement node ledger has a distinct identity. Losing the old
ledger leaves its outstanding grant held pending recovery.

For example, five free credits shared by apps at 1×, 1× and 3× give each 1× app 0.5 compute credits and 0.5 S3 credits. The 3× app gets 1.5 of each. This allocation is the same with all three apps on one host or each on a different host. If a node loses contact just before midnight UTC, its remaining authorization can expire within minutes. It needs a fresh grant to resume spending.

Drop covers S3 usage on platform-funded days. Each hold limits the app’s spending, and the customer ledger records compute independently. The absence of a billing export does not authorize a deletion order. For the daily projection, see [Daily S3 usage export inputs](usage-exports.md).

On node recovery, keep the spending ledger and its epoch together. Restoring an older copy of a ledger under its previous epoch can replay money that the node already spent. Fence a lost node, initialize its replacement with a fresh epoch, and reconcile the old commitments from available receipts and provider evidence. Replaying an unchanged desired document against the current ledger is safe.

### Central replica retention

Set `DROP_OFFLINE_GRANT_RETENTION_DAYS=7` and `DROP_S3_RETENTION_GRACE` on the control plane. The grace setting is a positive duration, for example `168h` for seven days. Leaving it unset disables new retention decisions. Deploy node support first. The agent advertises `centralRetention` and enforces the control plane’s S3 block even for a running VM. Compute continues under its own grant. An offline node can spend outstanding authority until its UTC expiry. The node never orders retention deletion.

Use the same replica bucket for grant funding, inventory and cleanup. Verify the all-versions inventory, daily exports, SMTP, replica barrier and the control-plane role's scoped version-deletion permissions. The workload stack parameter `CentralReplicaRetention=true` removes the fixed expiry of noncurrent replica versions. Apply it before enabling this policy so S3 keeps funded versions. The bucket still cleans up abandoned multipart uploads and expired delete markers. A change to this bucket-wide lifecycle affects existing apps, including apps awaiting enrollment.

Drop quotes the next week from the latest all-versions inventory, using current and noncurrent bytes and the app’s weighted share of available S3 credits. A renewal creates a storage-only hold. Daily provider settlement determines the charge. Missing inventory or inventory older than 72 hours postpones the decision. The control plane checks due renewals each minute, on funding, and before issuing node grants.

When renewal fails, Drop suspends replica access, shows the state in Credits, and emails the account owner. The grace clock starts with successful mail delivery. The announced deadline also protects the prepaid lifetime of any write allowed by the last issued grant. A sufficient top-up during grace restores access. After the deadline Drop checks the inventory, funding and outstanding writes again. A node with an outstanding write grant from before suspension must report its closure. The control plane commits and replicates its deletion order before purging the exact app replica prefix, including noncurrent versions and delete markers. Once deletion is ordered, retries finish it. A subsequent top-up can fund new replica data. This policy applies only to replica storage. Local disks, release objects and separately billed backup archives follow their own policies.
