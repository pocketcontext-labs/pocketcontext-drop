package client

import (
	"encoding/json"
	"strconv"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-core/appserver"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appconfig"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Drop's operations (POST /api/drop/op): accounts, invites, apps, nodes,
// placements, usage and the generic `op` command. They run against a hosted
// server on this machine through its private socket, as the owner.

// newOpsClient signs in to the project's hosted server as its owner through
// the private socket.
func newOpsClient(p *appserver.Project) (*Client, error) {
	info, err := appserver.Health(p)
	if err != nil || !info.Hosted {
		if err != nil {
			return nil, fail(1, "no hosted Drop server is running for %s: %v", p.DB, err)
		}
		return nil, fail(1, "the Drop server for %s is not running in hosted mode", p.DB)
	}
	httpClient, err := appserver.LocalHTTPClient(p, 30*time.Second)
	if err != nil {
		return nil, fail(1, "%v", err)
	}
	httpClient.CheckRedirect = noRedirect
	c := &Client{Base: p.URL(), DB: p.DB, http: httpClient}
	key, err := appserver.ReadKey(p)
	if err != nil {
		return nil, fail(1, "%v", err)
	}
	status, data, err := c.send("POST", "/api/bundle/token", nil, map[string]string{appconfig.Identity.LocalKeyHeader: key}, "", nil)
	if err != nil {
		return nil, err
	}
	token, _ := dig(data, "token").(string)
	if status != 200 || token == "" {
		return nil, fail(1, "owner sign-in on the hosted server failed (HTTP %d): %s", status, message(data))
	}
	c.token = token
	return c, nil
}

// Op calls one operation with its typed input and returns its result. An
// error answer becomes a failure (exit 4 for HTTP 409) that shows its code.
func (c *Client) Op(op string, input any, idempotencyKey string) (any, error) {
	req, err := dropapi.Build(op, input, idempotencyKey)
	if err != nil {
		return nil, fail(2, "%v", err)
	}
	return c.sendOp(req)
}

// RawOp calls an operation with an input given as JSON text.
func (c *Client) RawOp(op string, input []byte, idempotencyKey string) (any, error) {
	if _, ok := dropapi.Lookup(op); !ok {
		return nil, fail(2, "unknown operation %q", op)
	}
	if idempotencyKey != "" && !dropapi.IdempotencyKeyPattern.MatchString(idempotencyKey) {
		return nil, fail(2, "--idempotency-key is 1-128 letters, digits, '.', '_', ':' or '-'")
	}
	var object map[string]any
	if len(input) > 0 && json.Unmarshal(input, &object) != nil {
		return nil, fail(2, "the input must be one JSON object")
	}
	return c.sendOp(dropapi.Request{Op: op, Input: json.RawMessage(input), IdempotencyKey: idempotencyKey})
}

func (c *Client) sendOp(req dropapi.Request) (any, error) {
	status, data, err := c.send("POST", dropapi.Route, req, nil, "", nil)
	if err != nil {
		return nil, err
	}
	if status == 200 {
		return dig(data, "result"), nil
	}
	code, _ := dig(data, "code").(string)
	text := message(data)
	if field, ok := dig(data, "data", "field").(string); ok && field != "" {
		text += " (field " + field + ")"
	}
	exit := 1
	if status == 409 {
		exit = 4
	}
	return nil, fail(exit, "%s: HTTP %d %s: %s", req.Op, status, code, text)
}

// runOps runs invite, user, app, secret, release and op.
func runOps(c *Client, command string, a *args) (any, error) {
	sub := ""
	if len(a.pos) > 0 {
		sub = a.pos[0]
	}
	switch command {
	case "app":
		return runApp(c, sub, a)
	case "secret":
		return runSecret(c, sub, a)
	case "release":
		return runRelease(c, sub, a)
	case "node":
		return runNode(c, sub, a)
	case "place":
		return runPlace(c, a)
	case "usage":
		return runUsage(c, sub, a)
	}
	switch command + " " + sub {
	case "invite create":
		if err := a.need(2, "invite create EMAIL [--role user|developer|admin] [--expires-days N]"); err != nil {
			return nil, err
		}
		in := dropapi.InviteCreateInput{Email: a.pos[1], Role: dropapi.Role(a.flags["role"])}
		days, err := a.intFlag("expires-days", 0)
		if err != nil {
			return nil, err
		}
		in.ExpiresDays = days
		return c.Op("invite.create", in, "")
	case "invite list":
		if err := a.need(1, "invite list [--state all|open] [--limit N]"); err != nil {
			return nil, err
		}
		limit, err := a.intFlag("limit", 0)
		if err != nil {
			return nil, err
		}
		return c.Op("invite.list", dropapi.InviteListInput{State: a.flags["state"], Limit: limit}, "")
	case "invite revoke":
		if err := a.need(2, "invite revoke INVITE_ID"); err != nil {
			return nil, err
		}
		return c.Op("invite.revoke", dropapi.InviteRevokeInput{Invite: a.pos[1]}, "")
	case "user list":
		if err := a.need(1, "user list [--limit N]"); err != nil {
			return nil, err
		}
		limit, err := a.intFlag("limit", 0)
		if err != nil {
			return nil, err
		}
		return c.Op("user.list", dropapi.UserListInput{Limit: limit}, "")
	case "user set":
		if err := a.need(2, "user set USER_ID|EMAIL [--role user|developer] [--suspend | --unsuspend]"); err != nil {
			return nil, err
		}
		in := dropapi.UserSetInput{User: a.pos[1]}
		if a.has("role") {
			role := dropapi.Role(a.flags["role"])
			in.Role = &role
		}
		if a.bools["suspend"] && a.bools["unsuspend"] {
			return nil, fail(2, "choose --suspend or --unsuspend")
		}
		if a.bools["suspend"] || a.bools["unsuspend"] {
			suspended := a.bools["suspend"]
			in.Suspended = &suspended
		}
		if in.Role == nil && in.Suspended == nil {
			return nil, fail(2, "usage: drop user set USER_ID|EMAIL [--role user|developer] [--suspend | --unsuspend]")
		}
		return c.Op("user.set", in, "")
	}
	if command == "op" {
		if len(a.pos) < 1 || len(a.pos) > 2 {
			return nil, fail(2, "usage: drop op NAME [INPUT_JSON|-] [--idempotency-key KEY]")
		}
		var input []byte
		if len(a.pos) == 2 {
			var err error
			if input, err = readArg(a.pos[1], "the input"); err != nil {
				return nil, err
			}
		}
		return c.RawOp(a.pos[0], input, a.flags["idempotency-key"])
	}
	usage := map[string]string{"invite": "invite create|list|revoke ...", "user": "user list|set ..."}[command]
	return nil, fail(2, "usage: drop %s", usage)
}

func runApp(c *Client, sub string, a *args) (any, error) {
	switch sub {
	case "list":
		if err := a.need(1, "app list [--all] [--archived] [--limit N]"); err != nil {
			return nil, err
		}
		limit, err := a.intFlag("limit", 0)
		if err != nil {
			return nil, err
		}
		return c.Op("app.list", dropapi.AppListInput{All: a.bools["all"], Archived: a.bools["archived"], Limit: limit}, "")
	case "show":
		if err := a.need(2, "app show APP"); err != nil {
			return nil, err
		}
		return c.Op("app.get", dropapi.AppGetInput{App: a.pos[1]}, "")
	case "status":
		if err := a.need(2, "app status APP"); err != nil {
			return nil, err
		}
		return c.Op("app.status", dropapi.StatusInput{App: a.pos[1]}, "")
	case "rename":
		if err := a.need(3, "app rename APP NAME"); err != nil {
			return nil, err
		}
		return c.Op("app.rename", dropapi.AppRenameInput{App: a.pos[1], Name: a.pos[2]}, "")
	case "delete":
		usage := "app delete APP_ID --confirm-slug SLUG"
		if err := a.need(2, usage); err != nil {
			return nil, err
		}
		if !a.has("confirm-slug") {
			return nil, fail(2, "usage: drop %s", usage)
		}
		return c.Op("app.delete", dropapi.AppDeleteInput{App: a.pos[1], ConfirmSlug: a.flags["confirm-slug"]}, "")
	}
	return nil, fail(2, "usage: drop app list|show|status|rename|delete ...")
}

func runSecret(c *Client, sub string, a *args) (any, error) {
	if sub == "list" {
		if err := a.need(2, "secret list APP"); err != nil {
			return nil, err
		}
		return c.Op("secret.list", dropapi.SecretListInput{App: a.pos[1]}, "")
	}
	return nil, fail(2, "usage: drop secret list APP")
}

// runNode runs `drop node` (admins): nodes are the hosts that run apps.
func runNode(c *Client, sub string, a *args) (any, error) {
	switch sub {
	case "list":
		if err := a.need(1, "node list [--limit N]"); err != nil {
			return nil, err
		}
		limit, err := a.intFlag("limit", 0)
		if err != nil {
			return nil, err
		}
		return c.Op("node.list", dropapi.NodeListInput{Limit: limit}, "")
	case "create", "add":
		usage := "node create NAME --host-id HOST_ID [--ec2-instance-id ID] [--private-ip IP]"
		if err := a.need(2, usage); err != nil {
			return nil, err
		}
		if !a.has("host-id") {
			return nil, fail(2, "usage: drop %s", usage)
		}
		return c.Op("node.create", dropapi.NodeCreateInput{Name: a.pos[1], HostID: a.flags["host-id"],
			EC2InstanceID: a.flags["ec2-instance-id"], PrivateIP: a.flags["private-ip"]}, "")
	case "rotate-secret":
		if err := a.need(2, "node rotate-secret NODE"); err != nil {
			return nil, err
		}
		return c.Op("node.rotate_secret", dropapi.NodeRotateSecretInput{Node: a.pos[1]}, "")
	case "set-state":
		if err := a.need(3, "node set-state NODE active|draining|disabled"); err != nil {
			return nil, err
		}
		return c.Op("node.set_state", dropapi.NodeSetStateInput{Node: a.pos[1], State: a.pos[2]}, "")
	case "set-pool":
		if err := a.need(3, "node set-pool NODE shared|owner|none"); err != nil {
			return nil, err
		}
		pool := a.pos[2]
		if pool == "none" {
			pool = ""
		}
		return c.Op("node.set_pool", dropapi.NodeSetPoolInput{Node: a.pos[1], Pool: pool}, "")
	case "delete":
		usage := "node delete NODE --confirm-name NAME"
		if err := a.need(2, usage); err != nil {
			return nil, err
		}
		if !a.has("confirm-name") {
			return nil, fail(2, "usage: drop %s", usage)
		}
		return c.Op("node.delete", dropapi.NodeDeleteInput{Node: a.pos[1], ConfirmName: a.flags["confirm-name"]}, "")
	case "evacuate":
		usage := "node evacuate NODE [--to TARGET] [--dry-run] [--emergency --confirm-node NAME --confirm-fenced]"
		if err := a.need(2, usage); err != nil {
			return nil, err
		}
		in := dropapi.NodeEvacuateInput{
			Node:          a.pos[1],
			TargetNode:    a.flags["to"],
			DryRun:        a.bools["dry-run"],
			Emergency:     a.bools["emergency"],
			ConfirmNode:   a.flags["confirm-node"],
			ConfirmFenced: a.bools["confirm-fenced"],
		}
		return c.Op("node.evacuate", in, "")
	}
	return nil, fail(2, "usage: drop node list|create|rotate-secret|set-state|set-pool|delete|evacuate ...")
}

// runPlace runs `drop place` (admins): put an app on a node, or clear it.
func runPlace(c *Client, a *args) (any, error) {
	if a.bools["clear"] {
		if err := a.need(1, "place APP --clear"); err != nil {
			return nil, err
		}
		return c.Op("placement.clear", dropapi.PlacementClearInput{App: a.pos[0]}, "")
	}
	if err := a.need(2, "place APP NODE | place APP --clear"); err != nil {
		return nil, err
	}
	return c.Op("placement.set", dropapi.PlacementSetInput{App: a.pos[0], Node: a.pos[1]}, "")
}

// runUsage runs `drop usage`: an app's S3 usage, an admin's limit overrides
// and a one-off collector run.
func runUsage(c *Client, sub string, a *args) (any, error) {
	usage := "usage show APP | usage limits APP [--requests-a N] [--requests-b N] [--bytes-out BYTES] [--stored-bytes BYTES] [--reset] | usage collect"
	switch sub {
	case "show":
		if err := a.need(2, "usage show APP"); err != nil {
			return nil, err
		}
		return c.Op("usage.get", dropapi.UsageGetInput{App: a.pos[1]}, "")
	case "limits":
		if err := a.need(2, "usage limits APP [--requests-a N] [--requests-b N] [--bytes-out BYTES] [--stored-bytes BYTES] [--reset]"); err != nil {
			return nil, err
		}
		in := dropapi.UsageSetLimitsInput{App: a.pos[1], Reset: a.bools["reset"]}
		for flag, into := range map[string]**int64{"requests-a": &in.RequestsA, "requests-b": &in.RequestsB, "bytes-out": &in.BytesOut, "stored-bytes": &in.StoredBytes} {
			if !a.has(flag) {
				continue
			}
			n, err := strconv.ParseInt(a.flags[flag], 10, 64)
			if err != nil {
				return nil, fail(2, "--%s must be a whole number", flag)
			}
			*into = &n
		}
		return c.Op("usage.set_limits", in, "")
	case "collect":
		if err := a.need(1, "usage collect"); err != nil {
			return nil, err
		}
		return c.Op("usage.collect", dropapi.UsageCollectInput{}, "")
	}
	return nil, fail(2, "usage: drop %s", usage)
}
