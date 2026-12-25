package dropserver

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Node, placement and status operations (M7). Nodes and placements are
// admin-only: an admin adds a node (its agent's sign-in identity and a
// generated password shown once), changes its state, and places any
// account's app on it. status is every account's view of its own app's
// runtime phase; admins also see the node's name.

func init() {
	register("app.status", appStatus)
	register("node.list", nodeList)
	register("node.create", nodeCreate)
	register("node.rotate_secret", nodeRotateSecret)
	register("node.set_state", nodeSetState)
	register("node.delete", nodeDelete)
	register("node.evacuate", nodeEvacuate)
	register("placement.set", placementSet)
	register("placement.clear", placementClear)
}

var ec2InstancePattern = regexp.MustCompile(`^i-[0-9a-f]{8,17}$`)

func jsonMap(r *core.Record, field string) map[string]any {
	out := map[string]any{}
	_ = r.UnmarshalJSONField(field, &out)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

func online(state *agentState, node *core.Record, now time.Time) bool {
	seen := state.lastSeen(node)
	return !seen.IsZero() && now.Sub(seen) < dropapi.NodeOnlineSeconds*time.Second
}

func (c *Ctx) nodeOut(r *core.Record) (dropapi.Node, error) {
	return c.nodeOutWithCount(r, nil)
}

func (c *Ctx) nodeOutWithCount(r *core.Record, counts map[string]int) (dropapi.Node, error) {
	var placed int
	if counts != nil {
		placed = counts[r.Id]
	} else {
		err := c.App.DB().NewQuery(`SELECT COUNT(*) FROM placements p JOIN apps a ON a.id=p.app
 WHERE p.node={:node} AND a.deleting=0`).Bind(dbx.Params{"node": r.Id}).Row(&placed)
		if err != nil {
			return dropapi.Node{}, err
		}
	}
	state := agentStateOf(c.App)
	windowEnd := state.clock()
	history, err := nodeMemoryHistory(c.App, r.Id, windowEnd)
	if err != nil {
		return dropapi.Node{}, err
	}
	seen := state.lastSeen(r)
	heartbeat := ""
	if !seen.IsZero() {
		heartbeat = seen.UTC().Format(time.RFC3339)
	}
	pressure := nodePressureOf(c.App, r, placed, windowEnd)
	return dropapi.Node{
		ID: r.Id, Name: r.GetString("name"), HostID: r.GetString("host_id"),
		EC2InstanceID: r.GetString("ec2_instance_id"), PrivateIP: r.GetString("private_ip"),
		State: r.GetString("state"), DesiredSeq: r.GetInt("desired_seq"),
		Online: online(state, r, state.clock()), LastHeartbeat: heartbeat, LastReportAt: dateString(r, "last_report_at"),
		HostState: r.GetString("host_state"), AgentVersion: r.GetString("agent_version"),
		AcceptedRevision: r.GetString("accepted_revision"),
		BootID:           r.GetString("boot_id"), LastBootChangedAt: dateString(r, "last_boot_changed_at"),
		Capacity:         jsonMap(r, "capacity"), Allocatable: jsonMap(r, "allocatable"), Versions: jsonMap(r, "versions"),
		Pressure:         pressure,
		TunnelID: r.GetString("tunnel_id"),
		MemoryHistoryEnd: windowEnd.Unix(), MemoryHistory: history, Apps: placed, Created: dateString(r, "created"),
	}, nil
}

// findNode loads a node by id or name.
func (c *Ctx) findNode(ref string) (*core.Record, error) {
	ref = strings.TrimSpace(ref)
	if recordID.MatchString(ref) {
		if r, err := c.App.FindRecordById(dropapi.NodeCollection, ref); err == nil {
			return r, nil
		}
	}
	if dropapi.NodeNamePattern.MatchString(ref) {
		if r, err := c.App.FindFirstRecordByData(dropapi.NodeCollection, "name", ref); err == nil {
			return r, nil
		}
	}
	return nil, NotFound("Node")
}

func nodeList(c *Ctx, in *dropapi.NodeListInput) (any, error) {
	limit, offset, err := page(in.Limit, in.Offset)
	if err != nil {
		return nil, err
	}
	records, err := c.App.FindRecordsByFilter(dropapi.NodeCollection, "", "name", limit+1, offset)
	if err != nil {
		return nil, err
	}
	out := dropapi.NodeList{Nodes: []dropapi.Node{}, HasMore: len(records) > limit}
	var countRows []struct {
		Node  string `db:"node"`
		Count int    `db:"c"`
	}
	if err := c.App.DB().NewQuery(`SELECT p.node AS node, COUNT(*) AS c FROM placements p JOIN apps a ON a.id=p.app
 WHERE a.deleting=0 GROUP BY p.node`).All(&countRows); err != nil {
		return nil, err
	}
	counts := make(map[string]int, len(countRows))
	for _, row := range countRows {
		counts[row.Node] = row.Count
	}
	for i, r := range records {
		if i == limit {
			break
		}
		n, err := c.nodeOutWithCount(r, counts)
		if err != nil {
			return nil, err
		}
		out.Nodes = append(out.Nodes, n)
	}
	return out, nil
}

func (c *Ctx) nodeSecret(node *core.Record, password string) (any, error) {
	n, err := c.nodeOut(node)
	if err != nil {
		return nil, err
	}
	return dropapi.NodeSecret{Node: n, Password: password, Identity: node.GetString("name"), Collection: dropapi.NodeCollection}, nil
}

func nodeCreate(c *Ctx, in *dropapi.NodeCreateInput) (any, error) {
	if !dropapi.NodeNamePattern.MatchString(in.Name) {
		return nil, Invalid("name", "A node name is 2-31 lowercase letters, digits and hyphens, starting with a letter.")
	}
	if !dropapi.HostIDPattern.MatchString(in.HostID) {
		return nil, Invalid("host_id", "host_id is nibrunner's hostId (reported.json): 1-63 letters, digits, '_' or '-'.")
	}
	if in.EC2InstanceID != "" && !ec2InstancePattern.MatchString(in.EC2InstanceID) {
		return nil, Invalid("ec2_instance_id", "ec2_instance_id looks like i-0123456789abcdef0.")
	}
	if in.PrivateIP != "" && net.ParseIP(in.PrivateIP) == nil {
		return nil, Invalid("private_ip", "private_ip must be an IP address.")
	}
	if _, err := c.App.FindFirstRecordByData(dropapi.NodeCollection, "name", in.Name); err == nil {
		return nil, Conflict(dropapi.CodeNodeExists, "A node named "+in.Name+" exists.")
	}
	if _, err := c.App.FindFirstRecordByData(dropapi.NodeCollection, "host_id", in.HostID); err == nil {
		return nil, Conflict(dropapi.CodeNodeExists, "Another node has this host_id.")
	}
	collection, err := c.App.FindCachedCollectionByNameOrId(dropapi.NodeCollection)
	if err != nil {
		return nil, err
	}
	password := security.RandomString(dropapi.NodePasswordLength)
	node := core.NewRecord(collection)
	node.Set("name", in.Name)
	node.Set("host_id", in.HostID)
	node.Set("ec2_instance_id", in.EC2InstanceID)
	node.Set("private_ip", in.PrivateIP)
	node.Set("state", dropapi.NodeActive)
	node.Set("desired_seq", 0)
	node.SetPassword(password)
	if err := c.App.Save(node); err != nil {
		return nil, err
	}
	// The password is never in an event.
	c.Event(Event{Detail: map[string]any{"node": node.Id, "name": in.Name, "host_id": in.HostID}})
	c.AnswerAfterReplica()
	return c.nodeSecret(node, password)
}

func nodeRotateSecret(c *Ctx, in *dropapi.NodeRotateSecretInput) (any, error) {
	node, err := c.findNode(in.Node)
	if err != nil {
		return nil, err
	}
	password := security.RandomString(dropapi.NodePasswordLength)
	node.SetPassword(password) // also ends the node's current tokens
	if err := c.App.Save(node); err != nil {
		return nil, err
	}
	agentStateOf(c.App).forget(node.Id)
	c.Event(Event{Detail: map[string]any{"node": node.Id, "name": node.GetString("name")}})
	c.AnswerAfterReplica()
	return c.nodeSecret(node, password)
}

func nodeSetState(c *Ctx, in *dropapi.NodeSetStateInput) (any, error) {
	node, err := c.findNode(in.Node)
	if err != nil {
		return nil, err
	}
	switch in.State {
	case dropapi.NodeActive, dropapi.NodeDraining, dropapi.NodeDisabled:
	default:
		return nil, Invalid("state", "state must be active, draining or disabled.")
	}
	previous := node.GetString("state")
	node.Set("state", in.State)
	if in.State == dropapi.NodeDisabled && previous != dropapi.NodeDisabled {
		node.RefreshTokenKey() // a disabled node's tokens stop working now
	}
	if err := c.App.Save(node); err != nil {
		return nil, err
	}
	c.Event(Event{Detail: map[string]any{"node": node.Id, "name": node.GetString("name"), "state": in.State, "previous_state": previous}})
	n, err := c.nodeOut(node)
	if err != nil {
		return nil, err
	}
	return dropapi.NodeResult{Node: n}, nil
}

func nodeDelete(c *Ctx, in *dropapi.NodeDeleteInput) (any, error) {
	node, err := c.findNode(in.Node)
	if err != nil {
		return nil, err
	}
	name := node.GetString("name")
	if in.ConfirmName != name {
		return nil, Invalid("confirm_name", "Type the node name exactly.")
	}
	if node.GetString("state") != dropapi.NodeDisabled {
		return nil, Conflict("node_not_disabled", "Disable the node before deleting it.")
	}
	state := agentStateOf(c.App)
	if online(state, node, state.clock()) {
		return nil, Conflict("node_online", "Wait for the disabled node to go offline before deleting it.")
	}
	var count int
	if err := c.App.DB().NewQuery("SELECT COUNT(*) FROM placements WHERE node={:n} OR moving_to={:n}").
		Bind(dbx.Params{"n": node.Id}).Row(&count); err != nil {
		return nil, err
	}
	if count > 0 {
		return nil, Conflict("node_has_apps", "Move or clear every app placed on this node before deleting it.")
	}
	if err := c.App.DB().NewQuery("SELECT COUNT(*) FROM drop_volume_deletions WHERE node={:n}").
		Bind(dbx.Params{"n": node.Id}).Row(&count); err != nil {
		return nil, err
	}
	if count > 0 {
		return nil, Conflict("node_has_pending_deletions", "Wait for pending volume deletions on this node to finish before deleting it.")
	}
	if err := c.App.DB().NewQuery("SELECT COUNT(*) FROM drop_backup_jobs WHERE node={:n} AND state='pending'").
		Bind(dbx.Params{"n": node.Id}).Row(&count); err != nil {
		return nil, err
	}
	if count > 0 {
		return nil, Conflict("node_has_pending_backups", "Wait for pending backup jobs on this node to finish before deleting it.")
	}
	if _, err := c.App.DB().Delete("node_reports", dbx.HashExp{"node": node.Id}).Execute(); err != nil {
		return nil, err
	}
	if _, err := c.App.DB().Delete("drop_probe_jobs", dbx.HashExp{"node": node.Id}).Execute(); err != nil {
		return nil, err
	}
	hostID := node.GetString("host_id")
	if err := c.App.Delete(node); err != nil {
		return nil, err
	}
	state.forget(node.Id)
	c.Event(Event{Detail: map[string]any{"node": node.Id, "name": name, "host_id": hostID}})
	c.AnswerAfterReplica()
	return dropapi.NodeDeleteResult{Deleted: true, Node: node.Id, Name: name}, nil
}

type nodeRoomDelta struct {
	apps          int
	allMemory     int
	runningMemory int
	freeDiskUsed  int64
}

const (
	// sparseInitialFootprintMiB estimates the real physical disk footprint of a
	// newly evacuated thin-provisioned local-file app volume during dry-run
	// planning (NibRunner sparse ext4 volumes hold ~50-256 MiB initially).
	sparseInitialFootprintMiB int64 = 256
)

func (d *nodeRoomDelta) addApp(a *core.Record) {
	mem := a.GetInt("memory_mib")
	disk := int64(a.GetInt("disk_mib"))
	d.apps++
	d.allMemory += mem
	if a.GetString("desired_state") == appspec.StateRunning {
		d.runningMemory += mem
	}
	d.freeDiskUsed += min(disk, sparseInitialFootprintMiB)
}

func pickEvacuateTarget(c *Ctx, appRec, source, explicitTarget *core.Record, state *agentState, now time.Time, deltas map[string]nodeRoomDelta) (*core.Record, string, error) {
	checkCandidate := func(candidate *core.Record) (headroom, unreserved int, reason string, err error) {
		versions := jsonMap(candidate, "versions")
		if appRec.GetBool("developer_private") && versions[dropapi.CustomPublicIngress] != true {
			return 0, 0, "custom_ingress_unsupported", nil
		}
		if fractionalQuota(appRec) != 0 && versions["cpuWeight"] != true && versions["cpuQuarterQuota"] != true {
			return 0, 0, "cpu_quota_unsupported", nil
		}
		capCPU, capMem := nodeResources(candidate, "capacity")
		if capCPU < 0 && capMem < 0 {
			capCPU, capMem = allocatable(candidate)
		}
		if candidate.GetString("host_state") != "ready" || candidate.GetString("state") != dropapi.NodeActive || !online(state, candidate, now) || (capCPU >= 0 && capCPU < 1) || (capMem >= 0 && capMem < 1) {
			return 0, 0, "target_unavailable", nil
		}
		var delta nodeRoomDelta
		if deltas != nil {
			delta = deltas[candidate.Id]
		}
		headroom, unreserved, err = nodeMemoryRoomWithDelta(c.App, candidate, appRec, delta)
		if err != nil {
			var conflict *dropapi.Error
			if errors.As(err, &conflict) && conflict.Code == dropapi.CodeNodeTooSmall {
				return 0, 0, "no_capacity", nil
			}
			return 0, 0, "", err
		}
		return headroom, unreserved, "", nil
	}

	if explicitTarget != nil {
		_, _, reason, err := checkCandidate(explicitTarget)
		if err != nil {
			return nil, "", err
		}
		if reason != "" {
			return nil, reason, nil
		}
		return explicitTarget, "", nil
	}

	names, err := activeNodeNames(c.App)
	if err != nil {
		return nil, "", err
	}
	var best *core.Record
	bestHeadroom, bestUnreserved := -1, -1
	for _, name := range names {
		candidate, err := c.findNode(name)
		if err != nil || candidate.Id == source.Id {
			continue
		}
		headroom, unreserved, reason, err := checkCandidate(candidate)
		if err != nil {
			return nil, "", err
		}
		if reason != "" {
			continue
		}
		if best == nil || headroom > bestHeadroom || (headroom == bestHeadroom && unreserved > bestUnreserved) {
			best, bestHeadroom, bestUnreserved = candidate, headroom, unreserved
		}
	}
	if best == nil {
		return nil, "no_capacity", nil
	}
	return best, "", nil
}

func evacuateEventDetail(res dropapi.NodeEvacuateResult, explicitTarget string) map[string]any {
	detail := map[string]any{
		"node":       res.Node,
		"name":       res.NodeName,
		"node_state": res.NodeState,
		"mode":       res.Mode,
		"dry_run":    res.DryRun,
		"drained":    res.Drained,
		"summary":    res.Summary,
	}
	if explicitTarget != "" {
		detail["target_node"] = explicitTarget
	}
	if len(res.Items) == 0 {
		return detail
	}
	// Keep the audit event safely within MaxEventDetailBytes (8 KiB).
	included := make([]dropapi.NodeEvacuateItem, 0, len(res.Items))
	for _, item := range res.Items {
		candidate := append(included, item)
		detail["items"] = candidate
		raw, err := json.Marshal(detail)
		if err != nil || len(raw) > MaxEventDetailBytes-512 {
			detail["items"] = included
			detail["items_truncated"] = true
			return detail
		}
		included = candidate
	}
	detail["items"] = included
	return detail
}

func nodeEvacuate(c *Ctx, in *dropapi.NodeEvacuateInput) (any, error) {
	if strings.TrimSpace(in.Node) == "" {
		return nil, Invalid("node", "Specify a node id or name.")
	}
	source, err := c.findNode(in.Node)
	if err != nil {
		return nil, err
	}
	state := agentStateOf(c.App)
	now := state.clock()
	sourceName := source.GetString("name")
	sourceState := source.GetString("state")
	isOnline := online(state, source, now)

	mode := "maintenance"
	if in.Emergency {
		mode = "emergency"
		if in.ConfirmNode != sourceName {
			return nil, Invalid("confirm_node", "Type the source node name exactly to confirm emergency evacuation.")
		}
		if !in.ConfirmFenced {
			return nil, Invalid("confirm_fenced", "Confirm that the dead host has been powered off or fenced from S3 (confirm_fenced: true).")
		}
		if sourceState != dropapi.NodeDisabled {
			return nil, Conflict("node_not_disabled", "Disable the dead node before running emergency evacuation.")
		}
		if isOnline {
			return nil, Conflict("node_online", "Wait for the disabled node to go offline before running emergency evacuation.")
		}
		if !state.resumeOpen(c.App) {
			return nil, resumeUnavailable()
		}
	} else {
		if sourceState == dropapi.NodeDisabled {
			return nil, Conflict(dropapi.CodeNodeDisabled, "This node is disabled. After confirming the host is powered off or fenced from S3, run emergency evacuation instead.")
		}
		if !isOnline {
			return nil, Conflict("node_offline", "Live fenced moves cannot complete while the source node is offline. Wait for it to return, or fence and disable it and run emergency evacuation.")
		}
	}

	var explicitTarget *core.Record
	if strings.TrimSpace(in.TargetNode) != "" {
		explicitTarget, err = c.findNode(in.TargetNode)
		if err != nil {
			return nil, err
		}
		if explicitTarget.Id == source.Id {
			return nil, Invalid("target_node", "Target node must be different from the source node.")
		}
		if explicitTarget.GetString("state") != dropapi.NodeActive || !online(state, explicitTarget, now) || explicitTarget.GetString("host_state") != "ready" {
			return nil, Conflict(dropapi.CodeNodeUnavailable, fmt.Sprintf("Target node %s must be active, online, and ready.", explicitTarget.GetString("name")))
		}
	}

	var placementIDs []string
	if err := c.App.DB().NewQuery(`SELECT p.id FROM placements p
 JOIN apps a ON a.id = p.app
 WHERE p.node = {:node} AND a.deleting = 0
 ORDER BY a.slug ASC, p.app ASC`).Bind(dbx.Params{"node": source.Id}).Column(&placementIDs); err != nil {
		return nil, err
	}

	res := dropapi.NodeEvacuateResult{
		Node:      source.Id,
		NodeName:  sourceName,
		NodeState: sourceState,
		Mode:      mode,
		DryRun:    in.DryRun,
		Items:     []dropapi.NodeEvacuateItem{},
	}

	// For dry_run, track cumulative target RAM/disk deltas in memory (no SQLite
	// mutations or SAVEPOINTs) so capacity previews stay exact and compatible
	// with SQLite authorizer policies.
	var dryRunDeltas map[string]nodeRoomDelta
	if in.DryRun {
		dryRunDeltas = map[string]nodeRoomDelta{}
	}

	if !in.Emergency && !in.DryRun && sourceState == dropapi.NodeActive {
		source.Set("state", dropapi.NodeDraining)
		if err := c.App.Save(source); err != nil {
			return nil, err
		}
		res.Drained = true
		res.NodeState = dropapi.NodeDraining
	}

	for _, pid := range placementIDs {
		p, err := c.App.FindRecordById("placements", pid)
		if err != nil {
			return nil, err
		}
		appRec, err := c.App.FindRecordById("apps", p.GetString("app"))
		if err != nil {
			return nil, err
		}
		slug := appRec.GetString("slug")
		res.Summary.Total++

		if pendingDiskRequest(appRec) {
			res.Summary.Skipped++
			res.Items = append(res.Items, dropapi.NodeEvacuateItem{App: appRec.Id, Slug: slug, Action: "skipped", Reason: "resize_in_progress"})
			continue
		}
		if appHasPendingRestore(c.App, appRec.Id) {
			res.Summary.Skipped++
			res.Items = append(res.Items, dropapi.NodeEvacuateItem{App: appRec.Id, Slug: slug, Action: "skipped", Reason: "restore_in_progress"})
			continue
		}

		if in.Emergency {
			if appRec.GetBool("archived") {
				if in.DryRun {
					res.Summary.ClearedArchived++
					res.Items = append(res.Items, dropapi.NodeEvacuateItem{App: appRec.Id, Slug: slug, Action: "would_clear_archived"})
				} else {
					if err := c.App.Delete(p); err != nil {
						return nil, err
					}
					if err := dropReportsElsewhere(c.App, appRec.Id, ""); err != nil {
						return nil, err
					}
					if err := WriteEvent(c.App, EventRecord{
						Actor:  c.Auth.Id,
						App:    appRec.Id,
						Action: "placement.clear",
						Detail: map[string]any{"node": source.Id, "evacuated": true},
					}); err != nil {
						return nil, err
					}
					res.Summary.ClearedArchived++
					res.Items = append(res.Items, dropapi.NodeEvacuateItem{App: appRec.Id, Slug: slug, Action: "cleared_archived"})
				}
				continue
			}

			if accountsOf(c.App).hosted {
				owner, err := c.App.FindRecordById("users", appRec.GetString("owner"))
				if err != nil {
					return nil, err
				}
				if accountIsWalletlessAdmin(c.App, owner) {
					res.Summary.Skipped++
					res.Items = append(res.Items, dropapi.NodeEvacuateItem{App: appRec.Id, Slug: slug, Action: "skipped", Reason: "admin_app"})
					continue
				}
			}

			target, skipReason, err := pickEvacuateTarget(c, appRec, source, explicitTarget, state, now, dryRunDeltas)
			if err != nil {
				return nil, err
			}
			if target == nil {
				res.Summary.Skipped++
				res.Items = append(res.Items, dropapi.NodeEvacuateItem{App: appRec.Id, Slug: slug, Action: "skipped", Reason: skipReason})
				continue
			}

			if in.DryRun {
				d := dryRunDeltas[target.Id]
				d.addApp(appRec)
				dryRunDeltas[target.Id] = d
				res.Summary.Reassigned++
				res.Items = append(res.Items, dropapi.NodeEvacuateItem{
					App:            appRec.Id,
					Slug:           slug,
					Action:         "would_reassign",
					TargetNode:     target.Id,
					TargetNodeName: target.GetString("name"),
				})
			} else {
				clearMove(p)
				p.Set("node", target.Id)
				p.Set("generation", p.GetInt("generation")+1)
				if err := c.App.Save(p); err != nil {
					return nil, err
				}
				if err := dropReportsElsewhere(c.App, appRec.Id, target.Id); err != nil {
					return nil, err
				}
				if err := WriteEvent(c.App, EventRecord{
					Actor:  c.Auth.Id,
					App:    appRec.Id,
					Action: "placement.set",
					Detail: map[string]any{
						"node":               target.Id,
						"previous_node":      source.Id,
						"generation":         p.GetInt("generation"),
						"moved":              true,
						"emergency_evacuate": true,
					},
				}); err != nil {
					return nil, err
				}
				res.Summary.Reassigned++
				res.Items = append(res.Items, dropapi.NodeEvacuateItem{
					App:            appRec.Id,
					Slug:           slug,
					Action:         "reassigned",
					TargetNode:     target.Id,
					TargetNodeName: target.GetString("name"),
				})
			}
			continue
		}

		// Mode A: Live maintenance evacuation.
		if appRec.GetBool("archived") {
			res.Summary.Skipped++
			res.Items = append(res.Items, dropapi.NodeEvacuateItem{App: appRec.Id, Slug: slug, Action: "skipped", Reason: "archived"})
			continue
		}
		if moving(p) {
			res.Summary.Skipped++
			res.Items = append(res.Items, dropapi.NodeEvacuateItem{App: appRec.Id, Slug: slug, Action: "skipped", Reason: "move_in_progress"})
			continue
		}
		if accountsOf(c.App).hosted {
			owner, err := c.App.FindRecordById("users", appRec.GetString("owner"))
			if err != nil {
				return nil, err
			}
			if accountIsWalletlessAdmin(c.App, owner) {
				res.Summary.Skipped++
				res.Items = append(res.Items, dropapi.NodeEvacuateItem{App: appRec.Id, Slug: slug, Action: "skipped", Reason: "admin_app"})
				continue
			}
		}

		target, skipReason, err := pickEvacuateTarget(c, appRec, source, explicitTarget, state, now, dryRunDeltas)
		if err != nil {
			return nil, err
		}
		if target == nil {
			res.Summary.Skipped++
			res.Items = append(res.Items, dropapi.NodeEvacuateItem{App: appRec.Id, Slug: slug, Action: "skipped", Reason: skipReason})
			continue
		}

		if appRec.GetString("current_release") != "" {
			if in.DryRun {
				d := dryRunDeltas[target.Id]
				d.addApp(appRec)
				dryRunDeltas[target.Id] = d
				res.Summary.Moving++
				res.Items = append(res.Items, dropapi.NodeEvacuateItem{
					App:            appRec.Id,
					Slug:           slug,
					Action:         "would_move",
					TargetNode:     target.Id,
					TargetNodeName: target.GetString("name"),
				})
			} else {
				if err := startMove(c.App, p, target, now); err != nil {
					return nil, err
				}
				if err := WriteEvent(c.App, EventRecord{
					Actor:  c.Auth.Id,
					App:    appRec.Id,
					Action: "placement.set",
					Detail: map[string]any{
						"node":          target.Id,
						"previous_node": source.Id,
						"generation":    p.GetInt("generation"),
						"moved":         false,
						"moving":        true,
						"move_seq":      p.GetInt("move_seq"),
						"move_deadline": p.GetDateTime("move_deadline").Time().UTC().Format(time.RFC3339),
						"evacuated":     true,
					},
				}); err != nil {
					return nil, err
				}
				res.Summary.Moving++
				res.Items = append(res.Items, dropapi.NodeEvacuateItem{
					App:            appRec.Id,
					Slug:           slug,
					Action:         "moving",
					TargetNode:     target.Id,
					TargetNodeName: target.GetString("name"),
					MoveSeq:        p.GetInt("move_seq"),
				})
			}
		} else {
			if in.DryRun {
				d := dryRunDeltas[target.Id]
				d.addApp(appRec)
				dryRunDeltas[target.Id] = d
				res.Summary.Moved++
				res.Items = append(res.Items, dropapi.NodeEvacuateItem{
					App:            appRec.Id,
					Slug:           slug,
					Action:         "would_move",
					TargetNode:     target.Id,
					TargetNodeName: target.GetString("name"),
				})
			} else {
				p.Set("node", target.Id)
				p.Set("generation", p.GetInt("generation")+1)
				if err := c.App.Save(p); err != nil {
					return nil, err
				}
				if err := dropReportsElsewhere(c.App, appRec.Id, target.Id); err != nil {
					return nil, err
				}
				if err := WriteEvent(c.App, EventRecord{
					Actor:  c.Auth.Id,
					App:    appRec.Id,
					Action: "placement.set",
					Detail: map[string]any{
						"node":          target.Id,
						"previous_node": source.Id,
						"generation":    p.GetInt("generation"),
						"moved":         true,
						"evacuated":     true,
					},
				}); err != nil {
					return nil, err
				}
				res.Summary.Moved++
				res.Items = append(res.Items, dropapi.NodeEvacuateItem{
					App:            appRec.Id,
					Slug:           slug,
					Action:         "moved",
					TargetNode:     target.Id,
					TargetNodeName: target.GetString("name"),
				})
			}
		}
	}

	explicitID := ""
	if explicitTarget != nil {
		explicitID = explicitTarget.Id
	}
	c.Event(Event{Detail: evacuateEventDetail(res, explicitID)})
	return res, nil
}

func placementOf(app core.App, appID string) (*core.Record, error) {
	var records []*core.Record
	if err := app.RecordQuery("placements").AndWhere(dbx.HashExp{"app": appID}).Limit(1).All(&records); err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, nil
	}
	return records[0], nil
}

func placementOut(p, node *core.Record) dropapi.Placement {
	return dropapi.Placement{App: p.GetString("app"), Node: node.Id, NodeName: node.GetString("name"),
		Generation: p.GetInt("generation"), Updated: dateString(p, "updated"), MoveSeq: p.GetInt("move_seq")}
}

// placementOutOf maps a placement with its node and, during a move, its
// target and deadline (admins only: placement ops are admin operations).
func placementOutOf(app core.App, p *core.Record) (dropapi.Placement, error) {
	node, err := app.FindRecordById(dropapi.NodeCollection, p.GetString("node"))
	if err != nil {
		return dropapi.Placement{}, err
	}
	out := placementOut(p, node)
	if moving(p) {
		target, err := app.FindRecordById(dropapi.NodeCollection, p.GetString("moving_to"))
		if err != nil {
			return out, err
		}
		out.MovingTo, out.MovingToName = target.Id, target.GetString("name")
		out.MoveDeadline = p.GetDateTime("move_deadline").Time().UTC().Format(time.RFC3339)
	}
	return out, nil
}

// dropReportsElsewhere deletes an app's node reports from nodes other than
// keep (all of them when keep is empty): a node the app left no longer
// reports it.
func dropReportsElsewhere(app core.App, appID, keep string) error {
	q := app.DB().Delete("node_reports", dbx.HashExp{"app": appID})
	if keep != "" {
		q = app.DB().Delete("node_reports", dbx.And(dbx.HashExp{"app": appID}, dbx.Not(dbx.HashExp{"node": keep})))
	}
	_, err := q.Execute()
	return err
}

// checkPlacedAppRoom checks an owner's resize or restore. Only admins see
// node names and the resource usage of other tenants.
func checkPlacedAppRoom(app core.App, placed *core.Record) error {
	p, err := placementOf(app, placed.Id)
	if err != nil || p == nil {
		return err
	}
	if moving(p) {
		// The target's room was reserved at the app's size when it started.
		return moveInProgress()
	}
	node, err := app.FindRecordById(dropapi.NodeCollection, p.GetString("node"))
	if err != nil {
		return err
	}
	err = checkNodeRoom(app, node, placed)
	var refused *dropapi.Error
	if errors.As(err, &refused) && refused.Code == dropapi.CodeNodeTooSmall {
		return Conflict(dropapi.CodeNodeTooSmall, "The node has insufficient capacity for this app.")
	}
	return err
}

const (
	// nodeMemoryPeakCapPercent caps 24h peak awake committed RAM (including
	// VMM overhead) plus a newly placed app at 85% of guest memory capacity.
	nodeMemoryPeakCapPercent = 85
	// nodeDiskMaxUsedPercent stops new placements and disk growth once real
	// host disk usage reaches 80%, leaving >=20% physical headroom to prevent
	// ENOSPC on thin-provisioned sparse local-file volumes.
	nodeDiskMaxUsedPercent = 80
	// nodeDiskMinFreeMiB keeps a minimum physical free-space floor (16 GiB,
	// capped at 50% on tiny test disks) for transient sleep snapshots and
	// ext4 resize staging.
	nodeDiskMinFreeMiB int64 = 16 * 1024
)

// checkNodeRoom enforces a node's hard limits (RAM, real physical disk, and
// NibRunner app slots) plus the single-VM host vCPU ceiling. CPU across apps
// is shared proportionally by weight and is never summed as a placement limit.
func checkNodeRoom(app core.App, node, placed *core.Record) error {
	_, _, err := nodeMemoryRoom(app, node, placed)
	return err
}

// nodeMemoryRoom validates single-VM CPU ceiling, RAM (with peak-based
// oversubscription for on-request apps once 24h telemetry exists), real
// physical free disk (thin-provisioned local-file volumes), and NibRunner
// app slots. It returns (headroom, unreserved) MiB for node ranking.
func nodeMemoryRoom(app core.App, node, placed *core.Record) (int, int, error) {
	return nodeMemoryRoomWithDelta(app, node, placed, nodeRoomDelta{})
}

func nodeMemoryRoomWithDelta(app core.App, node, placed *core.Record, delta nodeRoomDelta) (int, int, error) {
	totalCPU, totalMemory := nodeResources(node, "capacity")
	if totalCPU < 0 && totalMemory < 0 {
		totalCPU, totalMemory = allocatable(node)
	}
	totalDiskMiB := nodeDiskMiB(node, "capacity")
	freeDiskMiB := nodeDiskMiB(node, "allocatable")
	if freeDiskMiB >= 0 {
		freeDiskMiB = max(int64(0), freeDiskMiB-delta.freeDiskUsed)
	}
	if totalCPU < 0 && totalMemory < 0 && totalDiskMiB < 0 {
		return 0, 0, nil
	}
	needVCPU := placed.GetInt("vcpu")
	needMemory := placed.GetInt("memory_mib")
	needDisk := int64(placed.GetInt("disk_mib"))
	if totalCPU >= 0 && needVCPU > totalCPU {
		return 0, 0, Conflict(dropapi.CodeNodeTooSmall, fmt.Sprintf("Node %s has %d vCPUs, fewer than the %d vCPUs this app requires.",
			node.GetString("name"), totalCPU, needVCPU))
	}
	if totalMemory >= 0 && needMemory > totalMemory {
		return 0, 0, Conflict(dropapi.CodeNodeTooSmall, fmt.Sprintf("Node %s has %d MiB guest memory, fewer than the %d MiB this app requires.",
			node.GetString("name"), totalMemory, needMemory))
	}

	var current struct {
		OnNode    int    `db:"on_node"`
		MemoryMiB int    `db:"memory_mib"`
		DiskMiB   int    `db:"disk_mib"`
		State     string `db:"desired_state"`
	}
	err := app.DB().NewQuery(`SELECT
		CASE WHEN EXISTS(SELECT 1 FROM placements WHERE app = a.id AND node = {:node}) THEN 1 ELSE 0 END AS on_node,
		a.memory_mib, a.disk_mib, a.desired_state
		FROM apps a WHERE a.id = {:app}`).
		Bind(dbx.Params{"node": node.Id, "app": placed.Id}).One(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, 0, err
	}
	alreadyOnNode := current.OnNode == 1

	var headroom, unreserved int
	if totalMemory >= 0 {
		var used struct {
			AllMemory     int `db:"all_memory"`
			RunningMemory int `db:"running_memory"`
		}
		err = app.DB().NewQuery(`SELECT
			COALESCE(SUM(MAX(a.memory_mib, reservation * 256)), 0) AS all_memory,
			COALESCE(SUM(CASE WHEN a.desired_state = 'running' THEN MAX(a.memory_mib, reservation * 256) ELSE 0 END), 0) AS running_memory
			FROM placements p JOIN (
				SELECT apps.*, CASE WHEN json_extract(NULLIF(local_resize,''),'$.outcome') = 'pending'
					THEN json_extract(local_resize,'$.target') ELSE 0 END AS reservation FROM apps
			) a ON a.id = p.app
			WHERE (p.node = {:node} OR p.moving_to = {:node}) AND p.app != {:app} AND a.archived = FALSE`).
			Bind(dbx.Params{"node": node.Id, "app": placed.Id}).One(&used)
		if err != nil {
			return 0, 0, err
		}
		used.AllMemory += delta.allMemory
		used.RunningMemory += delta.runningMemory
		unreserved = totalMemory - used.AllMemory - needMemory
		needAlwaysRunning := 0
		if placed.GetString("desired_state") == appspec.StateRunning {
			needAlwaysRunning = needMemory
		}
		if used.RunningMemory+needAlwaysRunning > totalMemory {
			return 0, 0, Conflict(dropapi.CodeNodeTooSmall, fmt.Sprintf("Node %s has room for %d MiB; its always-running apps already take %d MiB, and this app needs %d MiB.",
				node.GetString("name"), totalMemory, used.RunningMemory, needAlwaysRunning))
		}
		now := agentStateOf(app).clock()
		peakCommitted, known, err := nodeCommittedMemoryPeak(app, node.Id, now)
		if err != nil {
			return 0, 0, err
		}
		if known {
			budget := (totalMemory * nodeMemoryPeakCapPercent) / 100
			needFootprint := appspec.VMMemoryFootprintMiB(needMemory)
			shrinkingInPlace := alreadyOnNode && needMemory <= current.MemoryMiB &&
				(placed.GetString("desired_state") != appspec.StateRunning || current.State == appspec.StateRunning)
			headroom = budget - peakCommitted - needFootprint
			if !shrinkingInPlace && headroom < 0 {
				return 0, 0, Conflict(dropapi.CodeNodeTooSmall, fmt.Sprintf("Node %s peak awake memory is %d MiB of its %d MiB 85%% budget, leaving no room for this app (%d MiB with VM overhead).",
					node.GetString("name"), peakCommitted, budget, needFootprint))
			}
			if rem := totalMemory - used.RunningMemory - needAlwaysRunning; rem < headroom {
				headroom = rem
			}
		} else {
			if used.AllMemory+needMemory > totalMemory {
				return 0, 0, Conflict(dropapi.CodeNodeTooSmall, fmt.Sprintf("Node %s has room for %d MiB; its other apps already take %d MiB, and this app needs %d MiB.",
					node.GetString("name"), totalMemory, used.AllMemory, needMemory))
			}
			headroom = unreserved
		}
	}

	if totalDiskMiB > 0 && freeDiskMiB >= 0 {
		growingDisk := !alreadyOnNode || int(needDisk) > current.DiskMiB
		if growingDisk {
			usedDiskMiB := max(int64(0), totalDiskMiB-freeDiskMiB)
			usedPct := int((usedDiskMiB * 100) / totalDiskMiB)
			minFree := max(min(nodeDiskMinFreeMiB, totalDiskMiB/2), (totalDiskMiB*(100-nodeDiskMaxUsedPercent))/100)
			if usedPct >= nodeDiskMaxUsedPercent || freeDiskMiB < minFree {
				return 0, 0, Conflict(dropapi.CodeNodeTooSmall, fmt.Sprintf("Node %s real disk usage is %d%% (%d MiB free of %d MiB); rebalance apps or add a node.",
					node.GetString("name"), usedPct, freeDiskMiB, totalDiskMiB))
			}
			// Ensure enough real free space for a local resize's staged copy.
			if alreadyOnNode && int(needDisk) > current.DiskMiB && needDisk > freeDiskMiB {
				return 0, 0, Conflict(dropapi.CodeNodeTooSmall, fmt.Sprintf("Node %s has %d MiB free disk, insufficient to resize this app to %d MiB.",
					node.GetString("name"), freeDiskMiB, needDisk))
			}
		}
	}

	if !alreadyOnNode {
		if hm := agentStateOf(app).hostMetrics(node.Id); hm != nil && hm.SlotsTotal > 0 {
			placedCount, err := nodePlacedSlotCount(app, node.Id, placed.Id)
			if err != nil {
				return 0, 0, err
			}
			usedSlots := max(placedCount, hm.SlotsUsed)
			if usedSlots+delta.apps+1 > hm.SlotsTotal {
				return 0, 0, Conflict(dropapi.CodeNodeTooSmall, fmt.Sprintf("Node %s has %d/%d NibRunner app slots in use; raise max_apps or add a node.",
					node.GetString("name"), usedSlots+delta.apps, hm.SlotsTotal))
			}
		}
	}

	return headroom, unreserved, nil
}

func nodeReservedDiskMiB(app core.App, nodeID, excludeAppID string) (int64, error) {
	var row struct {
		DiskMiB int64 `db:"disk_mib"`
	}
	err := app.DB().NewQuery(`SELECT
		COALESCE(SUM(MAX(a.disk_mib, reservation * 2048) + MAX(a.memory_mib, reservation * 256)), 0) AS disk_mib
		FROM placements p JOIN (
			SELECT apps.*, CASE WHEN json_extract(NULLIF(local_resize,''),'$.outcome') = 'pending'
				THEN json_extract(local_resize,'$.target') ELSE 0 END AS reservation FROM apps
		) a ON a.id = p.app
		WHERE (p.node = {:node} OR p.moving_to = {:node}) AND p.app != {:app}
		  AND NOT EXISTS (SELECT 1 FROM drop_volume_deletions d WHERE d.node = {:node} AND d.nib = a.nib_app_id)`).
		Bind(dbx.Params{"node": nodeID, "app": excludeAppID}).One(&row)
	return row.DiskMiB, err
}

func nodePlacedSlotCount(app core.App, nodeID, excludeAppID string) (int, error) {
	var count int
	err := app.DB().NewQuery(`SELECT COUNT(*) FROM placements p JOIN apps a ON a.id = p.app
		WHERE (p.node = {:node} OR p.moving_to = {:node}) AND p.app != {:app} AND a.deleting = 0`).
		Bind(dbx.Params{"node": nodeID, "app": excludeAppID}).Row(&count)
	return count, err
}

// nodePressureOf computes a node's live capacity pressure snapshot from 24h
// awake RAM telemetry, real physical disk usage (plus informational nominal
// thin-allocated disk), scraped NibRunner slot counts, and 24h wake/start
// memory refusal counters.
func nodePressureOf(app core.App, node *core.Record, placed int, now time.Time) *dropapi.NodePressure {
	_, totalMemory := nodeResources(node, "capacity")
	if totalMemory < 0 {
		_, totalMemory = allocatable(node)
	}
	totalDiskMiB := nodeDiskMiB(node, "capacity")
	freeDiskMiB := nodeDiskMiB(node, "allocatable")
	hm := agentStateOf(app).hostMetrics(node.Id)
	wake24h, start24h := nodeRefusals24h(app, node.Id, now)
	if totalMemory <= 0 && totalDiskMiB <= 0 && hm == nil && wake24h == 0 && start24h == 0 {
		return nil
	}
	p := &dropapi.NodePressure{
		WakeRefusals24h:  wake24h,
		StartRefusals24h: start24h,
	}
	if totalMemory > 0 {
		p.MemoryCapacityMiB = totalMemory
		if peak, known, err := nodeCommittedMemoryPeak(app, node.Id, now); err == nil && known && peak >= 0 {
			p.MemoryPeakMiB = peak
			p.MemoryPeakPercent = min(100, (peak*100)/totalMemory)
		}
	}
	if totalDiskMiB > 0 {
		p.DiskCapacityMiB = totalDiskMiB
		if freeDiskMiB >= 0 {
			used := max(int64(0), totalDiskMiB-freeDiskMiB)
			p.DiskUsedMiB = used
			p.DiskUsedPercent = int(min(int64(100), (used*100)/totalDiskMiB))
		}
		if reserved, err := nodeReservedDiskMiB(app, node.Id, ""); err == nil {
			p.DiskReservedMiB = reserved
		}
	}
	if hm != nil {
		p.MemoryAvailableMiB = hm.MemoryAvailableMiB
		if hm.SlotsTotal > 0 {
			p.SlotsTotal = hm.SlotsTotal
			p.SlotsUsed = max(placed, hm.SlotsUsed)
			p.SlotsPercent = min(100, (p.SlotsUsed*100)/hm.SlotsTotal)
		}
	}
	return p
}

func placementSet(c *Ctx, in *dropapi.PlacementSetInput) (any, error) {
	app, err := c.findApp(in.App, false)
	if err != nil {
		return nil, err
	}
	if pendingDiskRequest(app) {
		return nil, resizeBusy()
	}
	if appHasPendingRestore(c.App, app.Id) {
		return nil, restoreBusy()
	}
	if accountsOf(c.App).hosted {
		owner, err := c.App.FindRecordById("users", app.GetString("owner"))
		if err != nil {
			return nil, err
		}
		if accountIsWalletlessAdmin(c.App, owner) {
			return nil, Forbidden("Only user-owned apps can be placed.")
		}
	}
	if app.GetBool("archived") {
		return nil, Conflict(dropapi.CodeAppArchived, "This app is archived. Restore it first.")
	}
	node, err := c.findNode(in.Node)
	if err != nil {
		return nil, err
	}
	if app.GetBool("developer_private") && jsonMap(node, "versions")[dropapi.CustomPublicIngress] != true {
		return nil, Conflict(dropapi.CodeNodeUnavailable, "This node does not support public routes for custom apps.")
	}
	placement, err := placementOf(c.App, app.Id)
	if err != nil {
		return nil, err
	}
	if moving(placement) {
		// One move at a time: repeating it is idempotent, anything else
		// waits until it commits or aborts.
		if placement.GetString("moving_to") != node.Id {
			return nil, moveInProgress()
		}
		result := dropapi.PlacementResult{Moving: true, PreviousNode: placement.GetString("node")}
		if result.Placement, err = placementOutOf(c.App, placement); err != nil {
			return nil, err
		}
		c.Event(Event{App: app.Id, Detail: map[string]any{"node": node.Id, "previous_node": result.PreviousNode,
			"generation": placement.GetInt("generation"), "moved": false, "moving": true, "move_seq": placement.GetInt("move_seq")}})
		return result, nil
	}
	if node.GetString("state") != dropapi.NodeActive {
		return nil, Conflict(dropapi.CodeNodeUnavailable, "Node "+node.GetString("name")+" is "+node.GetString("state")+": only an active node takes apps.")
	}
	if err := checkNodeRoom(c.App, node, app); err != nil {
		return nil, err
	}
	result := dropapi.PlacementResult{}
	switch {
	case placement == nil:
		collection, err := c.App.FindCachedCollectionByNameOrId("placements")
		if err != nil {
			return nil, err
		}
		placement = core.NewRecord(collection)
		placement.Set("app", app.Id)
		placement.Set("node", node.Id)
		placement.Set("generation", 1)
		placement.Set("created_by", c.Auth.Id)
		if err := c.App.Save(placement); err != nil {
			return nil, err
		}
	case placement.GetString("node") != node.Id && app.GetString("current_release") != "":
		// The app may run on its node: a fenced move (moves.go). The
		// placement, DNS and the target's desired document change only
		// when the source confirms the app stopped.
		result.Moving, result.PreviousNode = true, placement.GetString("node")
		if err := startMove(c.App, placement, node, agentStateOf(c.App).clock()); err != nil {
			return nil, err
		}
	case placement.GetString("node") != node.Id:
		// Without a release nothing runs on the old node: move at once.
		result.Moved, result.PreviousNode = true, placement.GetString("node")
		placement.Set("node", node.Id)
		placement.Set("generation", placement.GetInt("generation")+1)
		if err := c.App.Save(placement); err != nil {
			return nil, err
		}
	}
	if !result.Moving {
		if err := dropReportsElsewhere(c.App, app.Id, node.Id); err != nil {
			return nil, err
		}
	}
	// The disk is fixed from now on: the volume is created on the node.
	if app.GetDateTime("first_placed_at").IsZero() {
		app.Set("first_placed_at", time.Now().UTC())
		if err := c.App.Save(app); err != nil {
			return nil, err
		}
	}
	if result.Placement, err = placementOutOf(c.App, placement); err != nil {
		return nil, err
	}
	// node is the requested node, also for a move that is only starting, so
	// app.delete finds every node that may hold the app's volume.
	detail := map[string]any{"node": node.Id, "generation": placement.GetInt("generation"), "moved": result.Moved}
	if result.Moved || result.Moving {
		detail["previous_node"] = result.PreviousNode
	}
	if result.Moving {
		detail["moving"], detail["move_seq"] = true, placement.GetInt("move_seq")
		detail["move_deadline"] = placement.GetDateTime("move_deadline").Time().UTC().Format(time.RFC3339)
	}
	c.Event(Event{App: app.Id, Detail: detail})
	return result, nil
}

func placementClear(c *Ctx, in *dropapi.PlacementClearInput) (any, error) {
	app, err := c.findApp(in.App, false)
	if err != nil {
		return nil, err
	}
	if pendingDiskRequest(app) {
		return nil, resizeBusy()
	}
	if appHasPendingRestore(c.App, app.Id) {
		return nil, restoreBusy()
	}
	placement, err := placementOf(c.App, app.Id)
	if err != nil {
		return nil, err
	}
	if placement == nil {
		return nil, NotFound("Placement")
	}
	nodeID := placement.GetString("node")
	detail := map[string]any{"node": nodeID}
	if moving(placement) {
		// Clearing ends a move too: the source stops the app (a tombstone)
		// and the target never received it.
		detail["moving_to"], detail["move_seq"] = placement.GetString("moving_to"), placement.GetInt("move_seq")
	}
	if err := c.App.Delete(placement); err != nil {
		return nil, err
	}
	if err := dropReportsElsewhere(c.App, app.Id, ""); err != nil {
		return nil, err
	}
	c.Event(Event{App: app.Id, Detail: detail})
	return dropapi.PlacementClearResult{App: app.Id, ClearedNode: nodeID}, nil
}

// failurePhases are reported phases that stay as they are while a new
// deployment is pending (the node could not get to it).
var failurePhases = map[string]bool{"staging_failed": true, "secret_failed": true, "failed": true, "unhealthy": true}

func appHasPendingRestore(app core.App, appID string) bool {
	if appID == "" {
		return false
	}
	var n int
	if err := app.DB().NewQuery("SELECT EXISTS(SELECT 1 FROM drop_backup_jobs WHERE target={:a} AND kind='restore' AND state='pending')").
		Bind(dbx.Params{"a": appID}).Row(&n); err != nil {
		// Fail closed on transient DB errors so mutations never race with an in-flight restore.
		return true
	}
	return n != 0
}

func restoreBusy() error {
	return Conflict("restore_in_progress", "Wait for the backup restore to finish before changing this app.")
}

func appStatus(c *Ctx, in *dropapi.StatusInput) (any, error) {
	app, err := c.findApp(in.App, false)
	if err != nil {
		return nil, err
	}
	out, err := appStatusOf(c.App, app, c.Admin)
	if err != nil {
		return nil, err
	}
	if app.GetBool("developer_private") && out.ReportedDeploymentID == out.DeploymentID && app.GetString("owner") == c.Auth.Id {
		if placement, perr := placementOf(c.App, app.Id); perr == nil && placement != nil {
			var rows []*core.Record
			if rerr := c.App.RecordQuery("node_reports").AndWhere(dbx.HashExp{"node": placement.GetString("node"), "app": app.Id}).Limit(1).All(&rows); rerr == nil && len(rows) > 0 {
				out.LogTail = rows[0].GetString("log_tail")
			}
		}
	}
	if in.VerifyURL && out.ReportedDeploymentID == out.DeploymentID &&
		(out.Phase == "running" || out.Phase == "sleeping") {
		readinessPath := ""
		if m, _, err := appRuntimeManifest(c.App, app); err == nil {
			readinessPath = m.ReadinessPath
		}
		out.URLReady = manifestURLReady(c.Request.Context(), servicesOf(c.App).AppDomain, app.GetString("slug"), out.Hostname, readinessPath, readinessClient)
	}
	if canViewMemoryTelemetry(c) {
		out.Memory = appMemorySummaryForApp(c.App, app, agentStateOf(c.App).clock().UTC(), false)
	}
	return out, nil
}

func appStatusOf(coreApp core.App, app *core.Record, includeAdmin bool) (dropapi.Status, error) {
	out := dropapi.Status{
		App: app.Id, DesiredState: app.GetString("desired_state"), DeploymentID: deploymentID(app),
		Hostname: appHostname(app, servicesOf(coreApp).AppDomain),
	}
	placement, err := placementOf(coreApp, app.Id)
	if err != nil {
		return out, err
	}
	var node *core.Record
	if placement != nil {
		if node, err = coreApp.FindRecordById(dropapi.NodeCollection, placement.GetString("node")); err != nil {
			return out, err
		}
		out.Placed = true
		if includeAdmin {
			out.Node = node.GetString("name")
		}
		if moving(placement) {
			out.Moving = true
			if includeAdmin {
				if target, err := coreApp.FindRecordById(dropapi.NodeCollection, placement.GetString("moving_to")); err == nil {
					out.MovingTo = target.GetString("name")
				}
				out.MoveDeadline = placement.GetDateTime("move_deadline").Time().UTC().Format(time.RFC3339)
			}
		}
	}
	switch {
	case app.GetBool("archived"):
		out.Phase, out.Message = dropapi.PhaseArchived, "The app is archived."
		return out, nil
	case app.GetString("current_release") == "":
		out.Phase, out.Message = dropapi.PhaseNoRelease, "Upload and deploy a release first."
		return out, nil
	case node == nil:
		out.Phase, out.Message = dropapi.PhaseUnplaced, "Waiting for an admin to place the app on a node."
		return out, nil
	}
	out.Restoring = appHasPendingRestore(coreApp, app.Id)
	var rows []*core.Record
	if err := coreApp.RecordQuery("node_reports").AndWhere(dbx.HashExp{"node": node.Id, "app": app.Id}).Limit(1).All(&rows); err != nil {
		return out, err
	}
	state := agentStateOf(coreApp)
	if seen := state.lastSeen(node); !seen.IsZero() {
		out.LastSeen = seen.UTC().Format(time.RFC3339)
	}
	if len(rows) == 0 {
		out.Phase, out.Message = dropapi.PhasePending, "Waiting for the node to start the app."
		if out.Restoring {
			out.Message = "Restoring backup."
		}
		return out, nil
	}
	row := rows[0]
	out.Phase, out.Message = row.GetString("phase"), row.GetString("message")
	out.ReportedDeploymentID = row.GetString("deployment_id")
	out.RestartCount = row.GetInt("restart_count")
	if row.GetBool("has_exit_code") {
		code := row.GetInt("last_exit_code")
		out.LastExitCode = &code
	}
	out.LastHook = storedHook(row).ToStatus()
	out.ConvergedAt = row.GetString("converged_at")
	out.ObservedAt = dateString(row, "observed_at")
	stopped, stopReason := appEffectiveStopReason(coreApp, app)
	switch {
	case !online(state, node, state.clock()):
		out.Phase, out.Message = dropapi.PhaseUnknown, "The node has not reported for a while."
	case stopped && (out.Phase == dropapi.PhaseStopped || out.Phase == dropapi.PhaseDeploying):
		out.Phase = dropapi.PhaseStopped
		if stopReason != "" {
			out.Message = stopReason
		}
	case out.ReportedDeploymentID != out.DeploymentID && !failurePhases[out.Phase]:
		out.Phase, out.Message = dropapi.PhaseDeploying, "Rolling out deployment "+out.DeploymentID+"."
	}
	if out.Restoring {
		out.Message = "Restoring backup."
	}
	return out, nil
}
