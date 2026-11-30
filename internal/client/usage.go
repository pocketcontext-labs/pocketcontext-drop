package client

// Usage is the help text.
const Usage = `drop — PocketContext Drop in one binary

People use Drop on its hosted origin (serve --hosted: several accounts, email
sign-in, remote MCP).

The project is the database file (default: drop.db beside this binary,
or --db PATH, or DROP_DB), the storage/ folder and drop.json beside it.

Server:
  serve --hosted --headless --domain HOST --mcp [--hosted-init | --hosted-restore]
        [--hosted-http-address IP:PORT]
        [--hosted-proxy-header HEADER --hosted-proxy-networks CIDR[,CIDR]] [--fake-aws DIR]
                       hosted mode: plain HTTP behind a TLS-terminating proxy
                       for HOST, email sign-in for the owner (DROP_OWNER_EMAIL,
                       DROP_SMTP_*) and invited people, remote MCP with OAuth
  stop                 write back the database and stop the server
  status               show paths, lease and whether the server runs
  skill [--agent claude-code|codex|antigravity|all] [--dir DIR]
                       install the agent skill with this computer's paths

Apps (through Drop's operations; APP is an app's id or slug):
  app list [--all] [--archived]      apps and retained-disk allowance
  app show APP                       one app and its secret names
  app set APP [--name NAME] [--vcpu N] [--memory MIB] [--disk MIB] ...
                                     change settings; a new deployment when
                                     what the app runs with changes
  app env APP KEY=VALUE|-KEY ...     set or remove plain environment variables
  app start|stop|archive|restore APP
  app status APP                     runtime phase: pending, running, sleeping, failed...
  secret list APP                    secret names, versions and lengths
  secret set APP NAME                store a secret value read from standard
                                     input (kept in SSM, never shown again)
  secret delete APP NAME             remove a secret
  release list APP                   uploaded executables, newest first

Accounts and nodes (admins; Drop emails admin invitations):
  invite create EMAIL [--role user|developer|admin] [--quota N] [--expires-days N]
                                     invite an address; prints the sign-in URL to share
  invite list [--state all|open]     invites, newest first, with their state
  invite revoke INVITE_ID            close an open invite
  user list                          accounts with role, quota and suspension
  user set USER_ID|EMAIL [--role user|developer] [--quota N] [--suspend | --unsuspend]
                                     change an account
  node list                          nodes (hosts) with state, online and capacity
  node create NAME --host-id HOST_ID add a node; prints its agent password once
  node rotate-secret NODE            replace a node's password (shown once)
  node set-state NODE active|draining|disabled
  node set-pool NODE beta|owner|none
  place APP NODE | place APP --clear put an app on a node, or take it off
  usage show APP                     an app's S3 usage, limits and estimated cost
  usage limits APP [--requests-a N] [--requests-b N] [--bytes-out B] [--stored-bytes B] [--reset]
                                     override an app's monthly soft limits
  usage collect                      read new S3 usage logs now (also every 15 minutes)
  op NAME [INPUT_JSON|-] [--idempotency-key KEY]
                                     call any operation (docs/ops.md)
  On a hosted server of this machine these act as the owner through the
  private socket.

Node agent (root on a nibrunner host, drop-agent.service; docs/agent.md):
  agent run            follow this node's desired document and write
                       nibrunner's desired.json; report every 30 seconds
  agent check          run the start checks; writes nothing
  agent render --input FILE|- [--previous FILE]
                       render a drop.desired/v1 document offline (secrets REDACTED)
  private-ingress      run the loopback browser gateway for custom apps

Run ` + "`drop help COMMAND`" + ` or ` + "`drop COMMAND --help`" + ` for usage, details and an example.
Options for every command: --db PATH, --pretty.
Exit codes: 0 ok, 1 HTTP or transport error, 2 usage, 3 agent refused
(operator action needed), 4 HTTP 409.
`
