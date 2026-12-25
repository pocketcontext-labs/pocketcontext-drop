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

Apps (owner/admin inspection & deletion through Drop's operations):
  app list [--all] [--archived]      apps and retained-disk allowance
  app show APP                       one app and its secret names
  app status APP                     runtime phase: pending, running, sleeping, failed...
  app delete APP_ID --confirm-slug SLUG
                                     permanently remove an app
  secret list APP                    secret names, versions and lengths
  release list APP                   uploaded executables, newest first

Accounts and nodes (admins; Drop emails admin invitations):
  invite create EMAIL [--role user|developer|admin] [--expires-days N]
                                     invite an address; prints the sign-in URL to share
  invite list [--state all|open]     invites, newest first, with their state
  invite revoke INVITE_ID            close an open invite
  user list                          accounts with role and suspension
  user set USER_ID|EMAIL [--role user|developer] [--suspend | --unsuspend]
                                     change an account
  node list                          nodes (hosts) with state, online and capacity
  node create NAME --host-id HOST_ID add a node; prints its agent password once
  node rotate-secret NODE            replace a node's password (shown once)
  node set-state NODE active|draining|disabled
  node set-pool NODE shared|owner|none
  node delete NODE --confirm-name NAME
                                     permanently remove a disabled, empty node
  node evacuate NODE [--to TARGET] [--dry-run] [--emergency --confirm-node NAME --confirm-fenced]
                                     evacuate placed apps off a node (live maintenance or dead-node emergency)
  place APP NODE | place APP --clear put an app on a node, or take it off
  usage show APP                     an app's S3 usage, limits and estimated cost
  usage limits APP [--requests-a N] [--requests-b N] [--bytes-out B] [--stored-bytes B] [--reset]
                                     override an app's monthly soft limits
  usage collect                      read new S3 usage logs now (also every 15 minutes)
  op NAME [INPUT_JSON|-] [--idempotency-key KEY]
                                     call any operation (docs/ops.md)
  watch [--url URL] [--wake-token TOKEN] [--topic support,incidents] [--runner ...]
                                     watch admin support/incident wake events without polling
  vapid-keygen [--subject SUB] [--env]
                                     generate a P-256 VAPID keypair for Web Push notifications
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
