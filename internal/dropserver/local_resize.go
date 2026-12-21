package dropserver

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/render"
)

const (
	// autoScaleDiskPercent triggers an automatic +1 tier upscale when local
	// ext4 disk usage reaches or exceeds 80%.
	autoScaleDiskPercent = 80
	// autoScaleMaxTier caps automatic disk upscaling at Drop's 8x tier (16 GiB).
	autoScaleMaxTier = 8
	// autoScaleRetryCooldown prevents thrashing if a node refuses a resize.
	autoScaleRetryCooldown = time.Hour
)

// Kept on the app in the same transaction as the desired revision. A restart
// resends the same ID to the same placement until its terminal receipt.
type localResize struct {
	ID         string `json:"id"`
	Node       string `json:"node"`
	Generation int    `json:"generation"`
	SourceMiB  int    `json:"source_mib"`
	Target     int    `json:"target"`
	Outcome    string `json:"outcome"`
	Auto       bool   `json:"auto,omitempty"`
	FromTier   int    `json:"from_tier,omitempty"`
	ReasonPct  int    `json:"reason_pct,omitempty"`
	At         int64  `json:"at,omitempty"`
}

func workspaceDiskRequest(a *core.Record) *localResize {
	var r *localResize
	_ = a.UnmarshalJSONField("local_resize", &r)
	return r
}

func pendingDiskRequest(a *core.Record) bool {
	r := workspaceDiskRequest(a)
	return r != nil && r.Outcome == "pending"
}

func resizeBusy() error {
	return Conflict(dropapi.CodeDiskLocked, "Wait for the current disk resize to finish.")
}

func nodeSupportsResize(app core.App, p *core.Record) (bool, error) {
	if p == nil {
		return false, nil
	}
	n, err := app.FindRecordById("nodes", p.GetString("node"))
	if err != nil {
		return false, err
	}
	return jsonMap(n, "versions")["localVolumeResize"] == true, nil
}

func startDiskResize(c *Ctx, a, p *core.Record, target int) (any, error) {
	if a.GetInt("deployment_seq") >= appspec.MaxDeploymentSeq {
		return nil, Conflict(dropapi.CodeDeploymentLimit, "This app has used every deployment number.")
	}
	if target*2048 < a.GetInt("disk_mib") {
		u, err := freshDiskUsage(c, a)
		if err != nil {
			return nil, err
		}
		if err = overDiskLimit(u, target*2048); err != nil {
			return nil, err
		}
	}
	preview, err := c.App.FindRecordById("apps", a.Id)
	if err != nil {
		return nil, err
	}
	preview.Set("memory_mib", target*256)
	preview.Set("vcpu", (target+3)/4)
	preview.Set("disk_mib", target*2048)
	preview.Set("beta_digest", a.GetString("official_target"))
	if err = placeApp(c, preview); err != nil {
		return nil, err
	}
	var id [16]byte
	if _, err = rand.Read(id[:]); err != nil {
		return nil, err
	}
	r := localResize{ID: hex.EncodeToString(id[:]), Node: p.GetString("node"), Generation: p.GetInt("generation"), SourceMiB: a.GetInt("disk_mib"), Target: target, Outcome: "pending"}
	a.Set("local_resize", r)
	if err = c.App.Save(a); err != nil {
		return nil, err
	}
	c.Event(Event{App: a.Id, Detail: map[string]any{"multiplier": target, "disk_resize": "pending"}})
	return dropapi.AppResult{App: c.appOut(a, nil)}, nil
}

func applyDiskReceipt(app core.App, a, p *core.Record, r *dropapi.ResizeObservation, apply bool) (bool, error) {
	if r == nil || r.DeploymentID != deploymentID(a) || r.Outcome == "pending" {
		return false, nil
	}
	req := workspaceDiskRequest(a)
	if req == nil || req.Outcome != "pending" || req.ID != r.RequestID || req.Node != p.GetString("node") || req.Generation != p.GetInt("generation") || req.SourceMiB != a.GetInt("disk_mib") {
		return false, nil
	}
	expected := req.SourceMiB
	if r.Outcome == "applied" {
		expected = req.Target * 2048
	}
	if int64(expected)*appspec.MiB != r.SizeBytes {
		return false, nil
	}
	if !apply {
		return true, nil
	}
	if r.Outcome == "applied" {
		a.Set("disk_mib", expected)
		a.Set("beta_digest", a.GetString("official_target"))
		a.Set("vcpu", (req.Target+3)/4)
		a.Set("memory_mib", req.Target*256)
		if err := bumpDeployment(app, a); err != nil {
			return false, err
		}
		resolveMemoryIncidents(app, a.Id)
	}
	req.Outcome = r.Outcome
	req.At = agentStateOf(app).clock().UTC().Unix()
	a.Set("local_resize", req)
	if err := app.Save(a); err != nil {
		return false, err
	}
	detail := map[string]any{"multiplier": req.Target}
	if req.Auto {
		detail["auto"] = true
		detail["from_multiplier"] = req.FromTier
		detail["used_percent"] = req.ReasonPct
	}
	if err := WriteEvent(app, EventRecord{ActorNode: req.Node, App: a.Id, Action: "app.resize." + req.Outcome, Detail: detail}); err != nil {
		return false, err
	}
	return true, nil
}

// maybeAutoScaleDisk automatically bumps a tiered app up by one resource tier
// (+2 GiB local disk, up to 8x / 16 GiB) when its measured local filesystem
// usage reaches autoScaleDiskPercent (80%). It is always on for tiered apps
// and strictly moves upward one step at a time with node/credit/cooldown guards.
func maybeAutoScaleDisk(app core.App, nodeID string, a, p *core.Record, u *dropapi.VolumeUsage, now time.Time) (bool, error) {
	if u == nil || u.UsedBytes == nil || u.TotalBytes <= 0 {
		return false, nil
	}
	if *u.UsedBytes*100 < u.TotalBytes*autoScaleDiskPercent {
		return false, nil
	}
	if a.GetString("official_product") == "" && !(a.GetBool("developer_private") && a.GetBool("private_tiered")) {
		return false, nil
	}
	if a.GetBool("archived") || a.GetBool("deleting") || a.GetBool("admin_suspended") || a.GetString("desired_state") == "stopped" {
		return false, nil
	}
	if p == nil || p.GetString("node") != nodeID || moving(p) {
		return false, nil
	}
	if pendingDiskRequest(a) || appHasPendingRestore(app, a.Id) {
		return false, nil
	}
	if a.GetInt("deployment_seq") >= appspec.MaxDeploymentSeq {
		return false, nil
	}
	currentDiskTier := max(1, a.GetInt("disk_mib")/2048)
	currentMemTier := max(1, a.GetInt("memory_mib")/256)
	currentTier := max(currentDiskTier, currentMemTier)
	if currentTier >= autoScaleMaxTier {
		return false, nil
	}
	target := currentTier + 1
	usedPct := min(100, int((*u.UsedBytes*100+u.TotalBytes/2)/u.TotalBytes))

	if prev := workspaceDiskRequest(a); prev != nil && prev.Auto && prev.Outcome == "refused" && prev.Target == target && now.Unix()-prev.At < int64(autoScaleRetryCooldown/time.Second) {
		return false, nil
	}

	// Do not auto-scale blocked accounts.
	state, err := balanceOf(app, a.GetString("owner"))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err == nil && creditBlocked(state) {
		return false, nil
	}

	node, err := app.FindRecordById("nodes", nodeID)
	if err != nil {
		return false, err
	}
	versions := jsonMap(node, "versions")
	if versions["localVolumeResize"] != true || node.GetString("host_state") != "ready" || node.GetString("state") != dropapi.NodeActive {
		return false, nil
	}
	preview, err := app.FindRecordById("apps", a.Id)
	if err != nil {
		return false, err
	}
	preview.Set("memory_mib", target*256)
	preview.Set("vcpu", (target+3)/4)
	preview.Set("disk_mib", target*2048)
	if fractionalQuota(preview) != 0 && versions["cpuWeight"] != true && versions["cpuQuarterQuota"] != true {
		return false, nil
	}
	if _, _, err := nodeMemoryRoom(app, node, preview); err != nil {
		var conflict *dropapi.Error
		if errors.As(err, &conflict) && conflict.Code == dropapi.CodeNodeTooSmall {
			return false, nil
		}
		return false, err
	}

	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return false, err
	}
	req := localResize{
		ID:         hex.EncodeToString(id[:]),
		Node:       nodeID,
		Generation: p.GetInt("generation"),
		SourceMiB:  a.GetInt("disk_mib"),
		Target:     target,
		Outcome:    "pending",
		Auto:       true,
		FromTier:   currentTier,
		ReasonPct:  usedPct,
		At:         now.UTC().Unix(),
	}
	a.Set("local_resize", req)
	if err := app.Save(a); err != nil {
		return false, err
	}
	if err := WriteEvent(app, EventRecord{
		ActorNode: nodeID,
		App:       a.Id,
		Action:    "app.auto_resize",
		Detail: map[string]any{
			"from_multiplier": currentTier,
			"multiplier":      target,
			"used_bytes":      *u.UsedBytes,
			"total_bytes":     u.TotalBytes,
			"used_percent":    usedPct,
		},
	}); err != nil {
		return false, err
	}
	return true, nil
}

func renderDiskRequest(a *core.Record, v *render.Volume, node string, generation int) error {
	r := workspaceDiskRequest(a)
	if r == nil || r.Outcome != "pending" {
		return nil
	}
	if r.Node != node || r.Generation != generation {
		return fmt.Errorf("resize placement changed for app %s", a.Id)
	}
	v.SizeBytes = int64(r.Target) * 2048 * appspec.MiB
	v.LocalResize = &render.LocalResize{RequestID: r.ID, FromBytes: int64(r.SourceMiB) * appspec.MiB}
	return nil
}
