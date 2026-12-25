package client

import (
	"fmt"
	"strings"
)

// helpEntry is the text of `help COMMAND` and `COMMAND --help`.
type helpEntry struct{ usage, text, example string }

// commandHelp has one entry for every command in the dispatch table of run
// and for the commands handled before it (help, version).
var commandHelp = map[string]helpEntry{
	"help": {"help [COMMAND]",
		"Print the command overview, or the usage, description and an example of one command. `COMMAND --help` does the same.",
		"drop help app"},
	"version": {"version", "Print the version and commit of this binary.", "drop version"},

	"serve": {"serve --hosted --headless --domain HOST --mcp [--hosted-init | --hosted-restore] [--hosted-http-address IP:PORT] [--hosted-proxy-header HEADER --hosted-proxy-networks CIDR[,CIDR]] [--fake-aws DIR] [--take-over]", "Run the hosted server in the foreground until interrupted: several accounts, email sign-in and remote MCP with OAuth on HOST, served as plain HTTP behind a TLS-terminating proxy (docs/hosting.md). It reads DROP_OWNER_EMAIL, DROP_SMTP_HOST, _PORT, _USERNAME, _PASSWORD, _FROM and _TLS (optional when the smtp platform credential is stored), and optionally DROP_APP_DOMAIN (app hostnames are SLUG.DROP_APP_DOMAIN) and DROP_KMS_KEY_ID (the KMS key of new platform credentials) from the environment. --hosted-init creates a new hosted database and refuses an existing one; ordinary hosted startup refuses a missing database. --hosted-restore invalidates copied browser, email and MCP credentials before serving a restored backup. --hosted-http-address sets the listen address (a literal IP and port, default :80). --hosted-proxy-header (X-Forwarded-For or CF-Connecting-IP) with --hosted-proxy-networks trusts that header from those proxy networks for per-client sign-in limits. Hosted mode keeps releases in S3 and secrets in SSM through the default AWS credential chain (DROP_AWS_REGION, DROP_S3_BUCKET, DROP_SSM_PREFIX; docs/aws.md); --fake-aws DIR keeps them in a local directory instead, for testing, and only with a loopback listen address. Local administration stays private.", "drop serve --hosted --headless --mcp --domain drop.example.com --hosted-http-address 127.0.0.1:8100 --hosted-proxy-header CF-Connecting-IP --hosted-proxy-networks 127.0.0.0/8"},
	"stop":  {"stop", "Write the database back and stop the running server through its private socket.", "drop stop"},
	"status": {"status",
		"Show paths, lease, write-back conflicts and whether the server runs.",
		"drop status"},
	"skill": {"skill [--agent claude-code|codex|antigravity|all] [--dir DIR]",
		"Install the agent skill with this computer's binary path and database. Agents whose configuration folder is missing are skipped.",
		"drop skill --agent claude-code"},

	"app": {"app list [--all] [--archived] [--limit N] | app show APP | app status APP | app delete APP_ID --confirm-slug SLUG",
		"Owner/admin inspection and deletion of apps through Drop's operations; APP is an app's id or slug. `app list` prints {\"apps\", \"has_more\", \"quota\"} newest first (--archived: archived apps; --all: every account's). `app show` prints {\"app\", \"secrets\"} (secret names only). `app status` prints the app's runtime status: {\"phase\", \"message\", \"deployment_id\", \"reported_deployment_id\", \"placed\", \"restart_count\", \"last_exit_code\", ...}. `app delete` permanently removes an app after confirming its exact slug. Tenant app configuration and secrets are managed by account owners in the web reader or MCP.",
		"drop app list --all"},
	"secret": {"secret list APP",
		"List an app's secret metadata (name, version, length, set_via and updated; values live only in AWS SSM and are never returned). Setting or deleting secrets belongs to the app's owner via the web reader or developer MCP.",
		"drop secret list hello-app"},
	"release": {"release list APP [--limit N]",
		"An app's releases: the Linux executables it runs. `release list` prints {\"releases\", \"has_more\", \"current_release\"} newest first, each with id, sha256, size_bytes, s3_key, note, created and current.",
		"drop release list hello-app"},
	"invite": {"invite create EMAIL [--role user|developer|admin] [--expires-days N] | invite list [--state all|open] [--limit N] | invite revoke INVITE_ID",
		"Admins only. Drop is invite-only: `invite create` invites an address (role user by default, valid 7 days, at most 30) and prints {\"invite\", \"sign_in_url\"}; Drop emails admin invitations. Share customer invitation links directly. The address's first sign-in creates its account with the invite's role. `invite list` prints {\"invites\", \"has_more\"} newest first, each with its state (open, used, revoked or expired). `invite revoke` closes an open invite. An address that already has an account or an open invite is refused (exit 4). On a hosted server of this machine the command acts as the owner through the private socket.",
		"drop invite create friend@example.com --role user"},
	"user": {"user list [--limit N] | user set USER_ID|EMAIL [--role user|developer] [--suspend | --unsuspend]",
		"Admins only. `user list` prints {\"users\", \"has_more\"} newest first, each with id, email, role, suspended, owner and signed_in. `user set` changes an account's role or suspension; suspending ends its sessions at once. Nobody changes their own role or suspension, and the owner is always an unsuspended admin.",
		"drop user set friend@example.com --suspend"},
	"node": {"node list [--limit N] | node create NAME --host-id HOST_ID [--ec2-instance-id ID] [--private-ip IP] | node rotate-secret NODE | node set-state NODE active|draining|disabled | node set-pool NODE shared|owner|none | node delete NODE --confirm-name NAME | node evacuate NODE [--to TARGET] [--dry-run] [--emergency --confirm-node NAME --confirm-fenced]",
		"Admins only. Nodes are the hosts that run apps, each with one Drop agent that signs in as its node. `node create` (alias add) adds a node with a name (2-31 lowercase letters, digits and hyphens; the agent's sign-in identity) and nibrunner's host id (hostId in reported.json) and prints {\"node\", \"password\", \"identity\", \"collection\"}: the 40-character password is shown once, for the agent's node-secret credential (docs/agent-api.md). `node rotate-secret` prints a new password the same way and ends the old one. `node set-state` makes a node active, draining (keeps its apps, takes no new ones) or disabled (its agent is locked out). `node set-pool` puts a node in a placement pool: shared (every account's new apps), owner (the instance owner's own apps first) or none (explicit placement only). `node delete` permanently removes a disabled, offline node with no placed apps or pending volume deletions/backups after confirming its exact name. `node evacuate` evacuates all placed apps from a node in one action: maintenance mode drains an online node and starts fenced moves; --emergency reassigns apps off a disabled, offline, fenced dead node (requires --confirm-node NAME and --confirm-fenced). Pass --dry-run to preview capacity first. `node list` prints {\"nodes\", \"has_more\"} by name, with state, online, desired_seq, nibrunner's capacity, allocatable and versions, and the number of apps placed.",
		"drop node create walter-aws --host-id host-0123"},
	"place": {"place APP NODE | place APP --clear",
		"Admins only. Place any account's app on an active node (by id or name), or move it to another one, and print {\"placement\", \"moved\", \"previous_node\"}; the node runs it once it has a deployed release. Moving a deployed app is two-phase: the old node stops it and confirms (its terminate hook and the end of its S3 access), and only then does the new node start it, restoring from its replica; without that confirmation within two minutes, or with a failed hook, the move aborts and the app runs on the old node again (exit 4 with move_in_progress while one is under way). Local disks are ephemeral: data without a replica stays behind. The app's disk size is fixed from its first placement. --clear removes the placement (the node stops the app and keeps its data) and prints {\"app\", \"cleared_node\"}. The node must be able to allocate the app's vCPUs and memory (exit 4 with node_too_small).",
		"drop place hello-app walter-aws"},
	"usage": {"usage show APP | usage limits APP [--requests-a N] [--requests-b N] [--bytes-out BYTES] [--stored-bytes BYTES] [--reset] | usage collect",
		"An app's S3 usage, metered from the replica bucket's server access logs and daily inventory (docs/hosting.md). `usage show` (your own apps; admins any) prints {\"app\", \"month\", \"hourly\", \"month_to_date\", \"stored\", \"limits\", \"credit_estimate\", \"exceeded\", \"metered\"}: the last 24 hours by hour, the month to date against its soft and hard limits (Class A and DELETE requests 100,000, Class B 1,000,000, bytes sent 2 GB, stored 1 GB per month; hard limits are ten times these) and an estimated credit cost (an estimate, not a bill). Past a soft limit Drop records one app.usage_exceeded event; past a hard limit it also stops the app once. `usage limits` (admins) overrides an app's soft limits and prints {\"app\", \"override\", \"limits\"}; --reset returns to the defaults. `usage collect` (admins) runs the collector once (it also runs every 15 minutes) and prints what it read.",
		"drop usage show my-crew"},
	"private-ingress": {"private-ingress --listen IP:PORT --upstream IP:PORT --app-domain DOMAIN --control-origin https://DROP [--wake-socket FILE --wake-hosts FILE]", "Run the loopback browser gateway ahead of the NibRunner HTTP hostname proxy. Use separate loopback addresses for the listener and upstream. Pass --wake-socket and --wake-hosts together to serve node-local SSE wake streams on /.well-known/drop/wake without waking sleeping microVMs. See docs/private-ingress.md.", "drop private-ingress --listen 127.0.0.1:8081 --upstream 127.0.0.1:8080 --app-domain apps.example.com --control-origin https://drop.example.com"},
	"agent": {"agent run|check [--server URL] [--host DOMAIN] [--node NAME] [--secret-file FILE] [--desired FILE] [--reported FILE] [--artifacts DIR] [--state-dir DIR] [--allowed-host-suffix .DOMAIN] [--ssm-prefix /PREFIX] [--fake-aws DIR] | agent render --input FILE|- [--previous FILE] [--allowed-host-suffix .DOMAIN] [--ssm-prefix /PREFIX] | agent host-services [--desired FILE] [--state-dir DIR] [--socket FILE] | agent manifest-probe (socket-activated node or control-plane helper)",
		"The node agent, run as root on a nibrunner host by drop-agent.service (docs/agent.md). Options override the DROP_AGENT_* variables of /etc/drop/agent.env; the node secret is read from a file (systemd LoadCredential=node-secret, or --secret-file), never from an argument or variable. `agent run` signs in as its node, follows its desired document (realtime wake-ups plus a full pull every 60 seconds), stages releases by sha256, reads secret versions from SSM, writes nibrunner's whole desired.json atomically (the previous file kept as desired.json.drop-prev) and reports every 30 seconds; it never writes desired.json when the server is unreachable or answers an error. `agent check` runs the start checks (desired.json, reported.json, sign-in, the host id, each release in S3 and each secret version in SSM), writes nothing and prints {\"ok\", \"refused\", \"node\", \"hostId\", \"checks\"}. `agent render` renders a drop.desired/v1 document offline against --previous (default DROP_AGENT_DESIRED) with secret values REDACTED and prints {\"revision\", \"contentHash\", \"changed\", \"rejected\", \"kept\", \"tombstoned\", \"document\"}. Drop owns the whole desired.json: when it holds any entry whose appId does not start with d-, run and check refuse with exit 3 and name the entries, and nothing is written; the operator removes them. --fake-aws DIR reads releases and secrets from a local directory, for testing, and only with a loopback server URL. Exit codes: 0 ok, 1 failure, 2 usage or configuration, 3 refused (operator action needed).",
		"drop agent check --pretty"},
	"op": {"op NAME [INPUT_JSON|-] [--idempotency-key KEY]",
		"Call one of Drop's operations (POST /api/drop/op) with a JSON object as input (`-` reads it from standard input) and print its result. A retry with the same --idempotency-key and input within 24 hours replays the first result instead of acting twice. Errors print the HTTP status and a stable code; HTTP 409 is exit 4. See docs/ops.md for every operation.",
		"drop op invite.list '{\"state\":\"open\"}'"},
	"watch": {"watch [--url URL | --db PATH] [--wake-token TOKEN] [--topic support,incidents] [--runner claude|codex|agy|tmux|exec] [--mcp-server NAME] [--cmd CMD] [--cwd DIR] [--allow-all] [--dry-run] [--once]",
		"Subscribe to Drop's admin wake_stream_v1 SSE doorbell (/.well-known/drop/wake) without polling and invoke a local agent runner or command whenever a support ticket or platform incident arrives. Pass --url and --wake-token (or DROP_WAKE_TOKEN) for remote Drop servers, or omit --url to mint a token through the local server's private socket.",
		"drop watch --url https://drop.example.com --wake-token pcw1.... --topic support,incidents --runner claude"},
	"vapid-keygen": {"vapid-keygen [--subject mailto:ADDR|https://URL] [--env]",
		"Generate a fresh ECDSA P-256 VAPID keypair (URL-safe base64, RFC 8292) for first-party Web Push notifications. Prints JSON by default or control.env lines with --env (DROP_VAPID_PUBLIC_KEY, DROP_VAPID_PRIVATE_KEY, DROP_VAPID_SUBJECT). Keep the private key secret.",
		"drop vapid-keygen --env --subject mailto:drop@pocketcontext.com"},
}

// printHelp prints the help of one command, or the overview for "".
func printHelp(command string) error {
	if command == "" {
		fmt.Print(Usage)
		return nil
	}
	h, ok := commandHelp[command]
	if !ok {
		return fail(2, "unknown command %q; run `drop help`", command)
	}
	fmt.Printf("usage: drop %s\n\n%s\n\nExample:\n  %s\n", h.usage, wrap(h.text, 78), h.example)
	if command != "help" && command != "version" {
		fmt.Println("\nOptions for every command: --db PATH, --pretty.")
	}
	return nil
}

// wrap folds each one-line paragraph at width; indented blocks stay as written.
func wrap(text string, width int) string {
	paragraphs := strings.Split(text, "\n\n")
	for i, p := range paragraphs {
		if strings.HasPrefix(p, " ") || strings.Contains(p, "\n") {
			continue
		}
		var lines []string
		line := ""
		for _, word := range strings.Fields(p) {
			if line != "" && len(line)+1+len(word) > width {
				lines, line = append(lines, line), ""
			}
			if line != "" {
				line += " "
			}
			line += word
		}
		paragraphs[i] = strings.Join(append(lines, line), "\n")
	}
	return strings.Join(paragraphs, "\n\n")
}

// wantsHelp reports whether the arguments ask for help (before any "--").
func wantsHelp(argv []string) bool {
	for _, arg := range argv {
		if arg == "--" {
			return false
		}
		if arg == "--help" || arg == "-h" {
			return true
		}
	}
	return false
}

// helpTopic returns the command named after `help`, skipping global options.
func helpTopic(rest []string) (string, error) {
	a, err := parseArgs(rest, nil, nil)
	if err != nil {
		return "", err
	}
	if len(a.pos) > 1 {
		return "", fail(2, "usage: drop help [COMMAND]")
	}
	if len(a.pos) == 0 {
		return "", nil
	}
	return strings.TrimSpace(a.pos[0]), nil
}
