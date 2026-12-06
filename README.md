# Drop

PocketContext Drop: a private, invite-only service that runs people's apps (one Linux executable each) on a PocketContext-managed host. It builds on the shared library [pocketcontext-core](https://github.com/pocketcontext-labs/pocketcontext-core), pinned to an exact release in `go.mod`, and is one Go executable with nothing else needed at run time: a server on PocketBase with hosted multi-account mode (email sign-in, remote MCP with OAuth) behind a TLS-terminating proxy, a browser reader, a command-line client and an agent skill for Claude Code, Codex and Antigravity.

**[Drop 0.15.1](docs/releases/0.15.1.md)** moves S3 authorization to weighted grants on each node and retires per-request accounting from the control database. Drop covers replica S3 costs on platform-funded beta days.

**[Drop 0.13.1](docs/releases/0.13.1.md)** runs node manifest probes through a dedicated local worker so the credentialed agent can keep its strict service sandbox.

**[Drop 0.13.0](docs/releases/0.13.0.md)** moves manifest inspection to node agents and reconciles with them after a control-plane restart. Operators can enable a Litestream durability barrier and store platform credentials encrypted with AWS KMS. Previous: [Drop 0.12.0](docs/releases/0.12.0.md).

**[Drop 0.9.0](docs/releases/0.9.0.md)** hosts official Crew and Atlas apps, with owner-selected upgrades, a shared awake-time buffer and funded storage enforcement.

**[Drop 0.8.0](docs/releases/0.8.0.md)** adds shareable deployment links, verified archive imports, PocketBase and ZeroClaw recipes, an email-first login, and deletion receipts.

**[Drop 0.7.0](docs/releases/0.7.0.md)** adds deploy-time invitation checks, manifest and generic binary deployment, a shared awake-time trial, compute and S3 credit accounting, and owner-confirmed permanent deletion.

**[Drop 0.6.2](docs/releases/0.6.2.md)** lets visitors join the waitlist from the email sign-in flow. They review the waitlist terms and verify their address with a six-digit code.

**[Drop 0.6.1](docs/releases/0.6.1.md)** improves the Nodes and Users admin pages. Long host and account details fit narrow screens, and related controls align across rows.

**[Drop 0.6.0](docs/releases/0.6.0.md)** adds a verified email waitlist and separates hosted account administration from app deployment. Administrators manage access, and invited users deploy their own apps.

**[Drop 0.5.1](docs/releases/0.5.1.md)** lets Crew owners choose any size from 1× to 8×, suggests 4× for the current Crew release and shows the assigned HTTPS address with a copy button.

**[Drop 0.5.0](docs/releases/0.5.0.md)** adds the invite-only Beta deployment flow, a digest-based manifest cache and automatic placement on eligible hosts. See the [Beta release admission guide](docs/ops.md#beta-release-admission-and-deployment).

**[Drop 0.4.0](docs/releases/0.4.0.md)** keeps AWS credentials out of managed Crew guests: a node S3 proxy signs again with the app's own session and enforces limits in real time. See [host services](docs/agent.md#host-services).

**[Drop 0.3.0](docs/releases/0.3.0.md)** meters each app's S3 use from the replica bucket's access logs and inventory, with monthly soft and hard limits, a Usage tab and a Crew replica sync interval setting. See [usage metering](docs/hosting.md#usage-metering).

**[Drop 0.2.0](docs/releases/0.2.0.md)** adds private lifecycle hooks and signed workload identities for hosted Crew apps. See the [node setup](docs/hosting.md) before enabling Crew on a host.

**[Drop 0.1.0](docs/releases/0.1.0.md)** is the first release. Derived from the PocketContext family template (see [origin](docs/origin.md)), Drop serves people in hosted mode on pocketcontext-core 0.3.1: several accounts (`AccountsMulti`), email sign-in with a six-digit code, remote MCP with OAuth and a default-deny route allowlist, behind a Cloudflare Tunnel or load balancer ([Hosting](docs/hosting.md)). Drop is invite-only: every account is an admin or a user, and admins invite people by email address (the invite returns a sign-in link to share; no invite email is sent). Account operations go through one route, `POST /api/drop/op` ([Operations](docs/ops.md)), which checks the account and its role and records an event. Apps have settings (state, resources, port, executable, arguments, environment, health check), a per-user quota (3 by default) and a deployment number that goes up whenever what the app runs with changes; their secrets live only in AWS SSM, written by a server that cannot read them back. Releases are static linux/amd64 executables of at most 90 MiB, uploaded through one-time links (`drop release upload`, the reader's Releases tab with drag and drop, or `curl -fT FILE URL`) and stored once by content in S3; deploying one starts a new deployment. Assistants connect through remote MCP with two tools, `drop_read` and `drop_write`, over the same operations ([MCP](docs/mcp.md)). Admins add nodes (the hosts, each with one agent that signs in as its node) and place apps on them; the agent pulls its node's whole desired document and reports each app's phase, which people see on the app's Overview ([Agent API](docs/agent-api.md)). The host agent, `drop agent run` (root, `deploy/walter-aws/drop-agent.service`), follows that document, stages releases by sha256, reads secret versions from SSM and writes nibrunner's whole `desired.json` atomically; it preserves the existing `desired.json` when the server is unreachable and refuses to start while the file holds entries Drop did not create ([Node agent](docs/agent.md)). A local project (one account, loopback only) remains for developing the reader.

**Linux only** (amd64 and arm64). The server and its host agent run only on Linux, and people need only a browser, remote MCP and `curl` for uploads; a build for any other system refuses to run (`cmd/drop/main_other.go`). A future laptop client would be a separate pure-Go program.

## A project

```
Drop/          ← any folder; may be in a synced folder
  drop         the binary (optional here; it can live anywhere)
  drop.db      the database
  drop.json    port and project ID (no secrets)
  storage/     PocketBase file storage (unused by apps)
```

The database defaults to `drop.db` beside the binary; `--db PATH` or `DROP_DB` selects another. While the server runs, a working copy lives in the per-machine cache (`os.UserCacheDir()/pocketcontext-drop/<key>/`) together with the log and the private local key; unpacked application files live in `os.UserCacheDir()/pocketcontext-drop/app/`. The server writes a consistent copy (`VACUUM INTO` plus an atomic rename) back to `drop.db` a few seconds after changes and on `stop`, so sync clients only ever see complete files.

A database is opened only by a release that ships every schema migration it has applied. Any other database (one of a newer release or of another product) is refused on start before any migration runs and left unchanged.

## Quick start

Drop runs only in hosted mode (`serve --hosted --headless --domain HOST --mcp`). Build first (see [Build](#build)), then initialize and run a hosted control plane:

```sh
DROP_OWNER_EMAIL=owner@example.com DROP_SMTP_HOST=127.0.0.1 DROP_SMTP_PORT=1025 \
  DROP_SMTP_FROM=drop@example.com \
  bin/drop serve --hosted --headless --mcp --domain drop.example.com \
    --hosted-init --hosted-http-address 127.0.0.1:8100 --db /path/to/drop.db
```

On the control-plane host, administrative CLI commands reach the running server as its owner through its private socket:

```sh
bin/drop --db /path/to/drop.db op me
bin/drop --db /path/to/drop.db invite create friend@example.com
bin/drop --db /path/to/drop.db user list
bin/drop --db /path/to/drop.db node list
bin/drop --db /path/to/drop.db skill   # Claude Code, Codex, Antigravity
```

Output is JSON; `--pretty` indents it. Run `drop help` for every command and `drop help COMMAND` for one.

`skill` installs `skills/drop` with this computer's absolute binary path and database into `~/.claude/skills/drop`, `~/.codex/skills/drop` and `~/.gemini/antigravity/skills/drop`, skipping agents whose configuration folder is missing (`--agent` selects one, `--dir` a custom folder).

## Authentication

**Hosted** (`serve --hosted`): the owner (`DROP_OWNER_EMAIL`) and invited people sign in with their email address: the reader sends a sign-in email with a six-digit code and a link, and sessions last 30 days, renewed while the reader is in use. Each account sees only its own records; only an address with an open invite gets an account, with the invite's role (`admin`, `developer` or `user`). Password sign-in and single-use local links do not exist. See [Hosting](docs/hosting.md).

### App catalog and custom apps

The official catalog is always active. Administrators stage and publish reviewed Crew, Atlas or other catalog releases in **Releases** (`catalog.upload`, `catalog.publish`, `catalog.archive`), and customers create named apps from the catalog (`catalog.install`), choose a 1×–8× resource size (`app.resize`), and install new releases individually (`app.upgrade`).

Developers can upload or import a custom Linux executable that implements `--drop-manifest` (`developer.build_upload`, `developer.build_import`, `developer.build_create`), update releases on their custom apps (`developer.upload_link`, `developer.deploy`), and submit a GitHub commit for catalog review (`developer.submit`). Custom instances receive a generated `dev-` address whose HTTPS root opens directly; the app handles its own sign-in. When an admin publishes a new product, its catalog prefix applies to new catalog instances.

The admin **Users** page combines waiting, invited and active accounts with search, filters and pagination. See [catalog operations](docs/ops.md#official-crew-and-atlas-apps) for the staging and upgrade procedure.

## Hosted mode

```sh
drop serve --hosted --headless --mcp --domain drop.example.com [--hosted-init | --hosted-restore] \
  [--hosted-http-address IP:PORT] [--hosted-proxy-header CF-Connecting-IP|X-Forwarded-For --hosted-proxy-networks CIDR[,CIDR]]
```

Hosted mode serves plain HTTP behind a TLS-terminating proxy (default `:80`, or `--hosted-http-address`), with email sign-in configured by `DROP_OWNER_EMAIL` and `DROP_SMTP_*` (or the KMS-encrypted `smtp` platform credential, docs/hosting.md#platform-credentials), and remote MCP with OAuth at `https://HOST/mcp`. `--hosted-init` creates a new database; ordinary starts refuse a missing one. Every start reconciles with the node agents before serving desired documents, so a database restored from its replica that lost its last transactions never starts an app on a second node or reuses a deployment ID ([resume after failover](docs/hosting.md#resume-after-failover)). With `--hosted-proxy-header` and `--hosted-proxy-networks`, per-client sign-in limits key on the client the proxy reports. The hosted origin answers only the allowlist in `internal/droppolicy/routes.go` (golden table in `internal/droppolicy/testdata/`) and core's sign-in, `/up`, OAuth and MCP routes; record writes and local administration answer 404. MCP has two tools, `drop_read` and `drop_write`, which call Drop's operations with the connected account (each role sees its own enums; secrets are write-only). Plain `serve` without `--hosted` is refused; there is no local single-account mode, native public HTTPS mode or tunnel. See [Hosting](docs/hosting.md) and [MCP](docs/mcp.md).

## Data model

Hosted users deploy approved catalog releases. Developers can also deploy custom Linux executables that implement `--drop-manifest` and submit a GitHub commit for catalog review. Each account has one role (`user`, `developer` or `admin`). Invite each additional admin by email. Admins have no personal credits. Customers can switch between user and developer while retaining their apps and credits. Hosted admins, including the instance owner, manage accounts, catalog, nodes, placement and metering. Accounts (`users`) carry a role and a suspension flag. Credit accounts and retained disk determine limits; `invites` hold who may sign in; `events` record every change made through an operation. They are written only by Drop's operations and account hooks. `apps` belong to the account that created them and `app_secret_names` record each secret's name, SSM version and length, never its value. Both are written only by Drop's operations (`POST /api/drop/op`); the reader, MCP and the owner CLI (`drop app`, `drop secret`, `drop op`) use them. See [docs/data-model.md](docs/data-model.md), including how to add a collection.

## Build

Requires Linux, Go (see `go.mod`) with CGO and a C compiler, Node.js 24 and pnpm 10.33.2. GNU Make runs the targets below (`nix shell nixpkgs#gnumake` where it is missing).

```sh
make ui        # pnpm install --frozen-lockfile and build the reader into ui/dist (embedded by go build)
make build     # bin/drop
make test      # Go unit tests (including the vendored server's), launcher tests, release tests
make names     # retired-name check of the repository and bin/drop (tests/name_check.py)
make identity  # template identity check of the repository and bin/drop (tests/identity_check.py)
python3 -m venv /tmp/drop-test-mail
. /tmp/drop-test-mail/bin/activate
python -m pip install aiosmtpd==1.4.6  # loopback email verification in hosted tests
make e2e       # names, identity and the anonymous route table, then CLI, remote, hosted and sync end-to-end tests with synthetic apps
```

`GOOS=darwin go build ./cmd/drop` (or any other system) builds only `cmd/drop/main_other.go`, which exits with "Drop runs on Linux only"; CI checks that no other package is linked into such a build.

### Build tags

`build-tags.txt` is the one list of Go build tags every build, test and release uses. It is copied unchanged from pocketcontext-core: SQLite features (`sqlite_math_functions`, `sqlite_percentile` and `sqlite_fts5`), then the `ts_omit_` tags of core's tunnel, which Drop does not link. CI compares it with the copy in the pinned core release. Never add `icu`, `userauth`, `allow_uri_authority`, `secure_delete`, `vacuum_*`, `foreign_keys`, `app_armor` or `os_trace`: they weaken isolation or change storage semantics, and `internal/appconfig/sqlite_test.go` refuses them.

## Develop the reader

Run `pnpm typecheck`, `pnpm test` and `pnpm build` in `ui/` after reader changes, then `make build` to embed the updated `ui/dist`.

The browser checks use synthetic data. Build the reader and binary, then install the pinned Chromium with `(cd ui && pnpm exec playwright install chromium)`. CI runs the hosted browser tests on Linux amd64 and arm64. Local Chromium also needs its system libraries.

- `DROP_TEST_BROWSER=1 go test -count=1 -tags "$(cat build-tags.txt)" -run TestTenantReader ./tests` signs two separate Chromium contexts into the hosted public router. Each opens its own app, receives a 404 for the other account’s app and is refused the admin pages.

## Tests

| Command | Checks |
| --- | --- |
| `make test` | Go unit tests with the tags in `build-tags.txt` (route golden table, hosted multi-account startup, email sign-in, invite-only roles, operation registry/handlers/reader parity, isolation suite, limiters, restore, leak scan, MCP tools by role, `internal/appconfig`, `internal/agent`, `internal/render`), `tests/test_release.py`, `tests/test_leak_scan.py` |
| `(cd ui && pnpm typecheck && pnpm test)` | reader types and unit tests (Vitest) |
| `make names` | `tests/name_check.py`: the retired product name appears nowhere in the repository or binary |
| `make identity` | `tests/identity_check.py`: no template identity left in the repository or binary |
| `make e2e` | `tests/public_routes.py` (hosted route boundary and CLI refusals), `tests/e2e.py` (hosted server lifecycle, invites, private socket CLI, fake AWS, fake agent) and `tests/drop_e2e.py` (real `drop agent` against the hosted server) |

CI (`.github/workflows/test.yml`) runs the reader, unit, release-script, name, identity, end-to-end and browser tests on Linux amd64 (`ubuntu-24.04`) and arm64 (`ubuntu-24.04-arm`), and checks that other systems build only the refusal.

## Releasing

`scripts/release.py` and `.github/workflows/release.yml`: pushing a `vX.Y.Z` tag on `main` builds static musl binaries natively on Linux amd64 and arm64, runs the unit, name, identity and end-to-end checks against each, assembles `drop_<version>_linux_<arch>.tar.gz`, `install.sh` (from `scripts/install.sh.in`) and `checksums.txt`, publishes an immutable GitHub release, then downloads it again with the repository token, checks it against `checksums.txt` and runs the end-to-end test on the published binaries. A manual run of the workflow builds and validates without publishing. Release notes for a version, when present, come from `docs/releases/<version>.md`.

`install.sh` downloads from the release's public URLs, and verifies the selected archive:

```sh
curl -fsSL https://github.com/pocketcontext-labs/pocketcontext-drop/releases/latest/download/install.sh | sh -s -- "$HOME/Drop"
```

To download the release archives directly, use `gh release download vX.Y.Z -R pocketcontext-labs/pocketcontext-drop` and check `sha256sum -c checksums.txt`. The installer has no default folder: name it as its argument (or `DROP_INSTALL_DIR`). It verifies the archive against `checksums.txt` and installs only the executable.

## Layout

| Path | Content |
| --- | --- |
| `internal/appconfig` | the runtime on pocketcontext-core, built from `droppolicy` and `dropserver` |
| `internal/droppolicy` | `Identity`, `Text` (with the sign-in email), `Policy` (`AccountsMulti`, budget, session, OAuth scope), the hosted route allowlist and its golden table |
| `internal/dropapi` | the operations' wire contract: request, result and error shapes and the registry of operation names, roles and inputs |
| `internal/dropserver` | hooks and accounts (`AllowSignIn`, roles, invites), the operation framework (`POST /api/drop/op`) and its operations (accounts, catalog, developer builds, apps, secrets, backups, credits, usage, nodes, placements), deployments, events, idempotency keys, services (`services.go`) |
| `internal/appspec` | the app value rules shared by the operations and the renderer |
| `internal/render`, `internal/awsx` | the node's `desired.json` renderer; S3 and SSM clients and fakes |
| `internal/agent` | the node agent (`drop agent run`, `check`, `render` and `manifest-probe`; [Node agent](docs/agent.md)) |
| `internal/droptest` | hosted test server helpers: cached template DB, owner and email sign-in, invited accounts, operations, OAuth, MCP, manifest probe |
| `internal/leakscan` | test support: the secret-leak scan over databases, files, logs and answers (`tests/leak_scan.py` is the Python twin) |
| `internal/buildinfo` | version and commit stamped at build time |
| `cmd/drop` | entry point (`main.go`, Linux) and the refusal on every other system (`main_other.go`) |
| `internal/client` | hosted-only CLI commands, hosted serve options (`serve_hosted.go`), operations (`ops.go`), skill installation, the MCP adapter and its two tools (`mcp.go`, `drop_mcp.go`), help |
| `internal/dropmigrations` | compiled Go schema migrations (preserving original `.js` migration keys) |
| `ui` | browser reader (React 19, Vite) |
| `embed.go` | embeds `ui/dist` and `skills/drop` |
| `skills/drop` | skill template; `drop skill` fills in absolute paths |
| `scripts` | `release.py`, installer template, license notices |
| `tests` | `e2e.py`, `drop_e2e.py`, `fake_agent.py`, `fixtures/hello`, `public_routes.py`, `name_check.py`, `identity_check.py`, `leak_scan.py`, `test_leak_scan.py`, `test_release.py`, `tenant_reader_test.go` |
| `docs` | data model, [Operations](docs/ops.md), origin, [Hosting](docs/hosting.md), [MCP](docs/mcp.md) and [Node agent](docs/agent.md) manuals |

## License

This repository is under the [MIT license](LICENSE).
