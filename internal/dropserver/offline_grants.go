package dropserver

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const grantEpochCapability = "offlineGrantEpoch"

type grantPlacement struct {
	App           string `db:"app"`
	Node          string `db:"node"`
	Nib           string `db:"nib"`
	Deployment    string `db:"deployment"`
	Epoch         string `db:"epoch"`
	Units         int    `db:"units"`
	Blocked       bool   `db:"blocked"`
	SupportsBlock bool   `db:"supports_block"`
	AlreadyIssued bool   `db:"issued"`
}

// issueOwnerGrants runs inside a single write transaction. An unreturned
// assignment stays pinned even if the placement has moved or changed tier.
func issueOwnerGrants(tx core.App, owner string, now time.Time, retention int64) error {
	if err := renewDueRetention(tx, owner, now); err != nil {
		return err
	}
	state, err := balanceOf(tx, owner)
	if err != nil {
		return err
	}
	// Closing a prior grant frees reserved balance; settle any deferred compute
	// seconds that were held only while the wallet was fully reserved so new
	// grants are not blocked until the next credit purchase or daily settlement.
	if state.Pending != 0 && state.Balance > state.Reserved {
		if err := settleWalletChange(tx, owner, state); err != nil {
			return err
		}
		state, err = balanceOf(tx, owner)
		if err != nil {
			return err
		}
	}
	if state.Pending != 0 || state.Balance == 0 {
		return nil
	}
	var rows []grantPlacement
	if err := tx.DB().NewQuery(`SELECT a.id app,p.node,a.nib_app_id nib,e.deployment,e.units,
	COALESCE(json_extract(n.versions,'$.offlineGrantEpoch'),'') epoch,
 coalesce(json_extract(n.versions,'$.centralRetention'),0) supports_block,
	EXISTS(SELECT 1 FROM drop_offline_grants g WHERE g.app=a.id AND g.closed=0) blocked,
	EXISTS(SELECT 1 FROM drop_offline_grants g WHERE g.app=a.id AND g.node=p.node AND g.deployment=e.deployment AND g.starts={:day}) issued
	FROM apps a JOIN placements p ON p.app=a.id JOIN nodes n ON n.id=p.node JOIN drop_credit_executions e
	ON e.app=a.id AND e.deployment=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER)
	WHERE a.owner={:owner} AND a.archived=0 AND a.current_release!='' AND a.desired_state!='stopped'
	AND e.offline_mode=1 AND n.state!='disabled' AND p.moving_to=''
	ORDER BY a.id`).Bind(dbx.Params{"owner": owner, "day": now.UTC().Truncate(24 * time.Hour).Unix()}).All(&rows); err != nil {
		return err
	}
	weights := map[string]int{}
	for _, r := range rows {
		if r.AlreadyIssued {
			continue
		}
		// Keep a temporarily unavailable node's weight in the denominator.
		// Each ready node can still receive its own share.
		weights[r.App] = r.Units
	}
	shares := allocateOfflineGrants(max(0, state.Balance-state.Reserved), weights)
	if len(shares) == 0 {
		return nil
	}
	pricing, err := creditSettings(tx)
	if err != nil {
		return err
	}
	start := now.UTC().Truncate(24 * time.Hour).Unix()
	for _, r := range rows {
		amount, ok := shares[r.App]
		if !ok || r.Blocked || amount == [2]int64{} || !dropapi.GrantIDPattern.MatchString(r.Epoch) {
			continue
		}
		blocked, err := retentionBlocked(tx, r.App)
		if err != nil {
			return err
		}
		if blocked && !r.SupportsBlock {
			amount[1] = 0
		}
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return err
		}
		g := dropapi.OfflineGrant{ID: hex.EncodeToString(id[:]), Node: r.Node, Epoch: r.Epoch, App: r.Nib, Deployment: r.Deployment, Starts: start, Ends: start + 86400, Compute: amount[0], S3: amount[1], ComputeUnits: int64(r.Units), RetentionDays: retention, Pricing: pricing}
		if err := g.Validate(r.Node, r.Epoch, r.Nib, r.Deployment); err != nil {
			return err
		}
		body, err := json.Marshal(g)
		if err != nil {
			return err
		}
		sponsored, err := platformFundsGrant(tx, r.App, owner, time.Unix(start, 0).UTC())
		if err != nil {
			return err
		}
		if _, err := tx.DB().Insert("drop_offline_grants", dbx.Params{"platform_funded": sponsored, "id": g.ID, "owner": owner, "app": r.App, "node": r.Node, "deployment": r.Deployment, "epoch": r.Epoch, "starts": g.Starts, "ends": g.Ends, "compute_cap": g.Compute, "s3_cap": g.S3, "body": string(body)}).Execute(); err != nil {
			return err
		}
	}
	return nil
}

func reconcileGrantReceipts(tx core.App, node string, rs []dropapi.GrantReceipt) error {
	if len(rs) > dropapi.MaxReportApps {
		return Invalid("grantReceipts", "Too many grant receipts.")
	}
	closedOwners := map[string]struct{}{}
	for _, r := range rs {
		var row struct {
			Owner      string `db:"owner"`
			App        string `db:"app"`
			Compute    int64  `db:"compute_spent"`
			S3         int64  `db:"s3_spent"`
			ComputeCap int64  `db:"compute_cap"`
			S3Cap      int64  `db:"s3_cap"`
			Closed     bool   `db:"closed"`
		}
		params := dbx.Params{"id": r.ID, "node": node}
		err := tx.DB().NewQuery("SELECT owner,app,compute_spent,s3_spent,compute_cap,s3_cap,closed FROM drop_offline_grants WHERE id={:id} AND node={:node}").Bind(params).One(&row)
		if errors.Is(err, sql.ErrNoRows) {
			return Forbidden("Unknown deployment grant.")
		}
		if err != nil {
			return err
		}
		if r.Compute < 0 || r.S3 < 0 || r.Compute > row.ComputeCap || r.S3 > row.S3Cap || row.Closed && (r.Compute > row.Compute || r.S3 > row.S3) || r.Closed && (r.Compute < row.Compute || r.S3 < row.S3) {
			return Invalid("grantReceipts", "Invalid cumulative grant receipt.")
		}
		if row.Closed || !r.Closed && r.Compute <= row.Compute && r.S3 <= row.S3 {
			continue
		}
		if r.Compute > row.Compute {
			if err := appendCredit(tx, row.Owner, row.App, "compute", fmt.Sprintf("grant:%s:%d", r.ID, r.Compute), row.Compute-r.Compute); err != nil {
				return err
			}
		}
		params["compute"], params["s3"], params["closed"] = max(row.Compute, r.Compute), max(row.S3, r.S3), r.Closed
		if _, err := tx.DB().NewQuery("UPDATE drop_offline_grants SET compute_spent={:compute},s3_spent={:s3},closed={:closed} WHERE id={:id} AND node={:node}").Bind(params).Execute(); err != nil {
			return err
		}
		if r.Closed {
			closedOwners[row.Owner] = struct{}{}
		}
	}
	for owner := range closedOwners {
		before, err := balanceOf(tx, owner)
		if err != nil {
			return err
		}
		if before.Pending > 0 && before.Balance > before.Reserved {
			if err := settleWalletChange(tx, owner, before); err != nil {
				return err
			}
		}
	}
	return nil
}

// Convert funded deployments on the owner's whole roster before allocating any
// one node's share. Zero-balance trial generations retain their compute meter.
func prepareGrantDelivery(app core.App, node string, now time.Time, retention int64) error {
	// Retry a complete transaction when a promotion lacks a storage grant.
	// Core owns transaction boundaries, including rollbacks.
	deferred := map[string][]string{}
	errDeferred := errors.New("retry grant allocation without deferred promotions")
	for {
		err := app.RunInTransaction(func(tx core.App) error {
			if retention <= 0 {
				if err := repairMeteredCrewStorage(tx, node); err != nil {
					return err
				}
				return markMeteredDeliveries(tx, node)
			}
			var owners []string
			if err := tx.DB().NewQuery(`SELECT DISTINCT a.owner FROM apps a JOIN placements p ON p.app=a.id WHERE p.node={:node}`).
				Bind(dbx.Params{"node": node}).Column(&owners); err != nil {
				return err
			}
			for _, owner := range owners {
				waiting, err := prepareOwnerGrants(tx, owner, now, retention, deferred[owner])
				if err != nil {
					return err
				}
				if len(waiting) != 0 {
					deferred[owner] = append(deferred[owner], waiting...)
					return errDeferred
				}
			}
			return markMeteredDeliveries(tx, node)
		})
		if !errors.Is(err, errDeferred) {
			return err
		}
	}
}

// A workspace remains on its metered local generation when the transaction
// cannot grant S3 to its replacement. Other apps can still receive grants
// when the caller retries with the waiting workspaces excluded.
func prepareOwnerGrants(tx core.App, owner string, now time.Time, retention int64, deferred []string) ([]string, error) {
	if deferred == nil {
		deferred = []string{}
	}
	encoded, err := json.Marshal(deferred)
	if err != nil {
		return nil, err
	}
	p := dbx.Params{"owner": owner, "deferred": string(encoded)}
	var candidates []string
	if err := tx.DB().NewQuery(`SELECT a.id FROM apps a JOIN placements p ON p.app=a.id
		JOIN drop_credit_accounts c ON c.owner=a.owner
		JOIN drop_credit_executions e ON e.app=a.id AND e.deployment=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER)
		WHERE a.owner={:owner} AND c.balance>0 AND e.offline_mode<>1
		AND a.crew_enrollment<>'' AND NOT a.required_s3 AND NOT a.archived AND NOT a.deleting
		AND a.desired_state!='stopped' AND p.moving_to=''
		AND a.id NOT IN (SELECT value FROM json_each({:deferred}))`).Bind(p).Column(&candidates); err != nil {
		return nil, err
	}
	if err := allocateOwnerGrants(tx, p, owner, now, retention); err != nil {
		return nil, err
	}
	var waiting []string
	for _, id := range candidates {
		a, err := tx.FindRecordById("apps", id)
		if err != nil {
			return nil, err
		}
		eligible, err := replicaEligible(tx, a)
		if err != nil {
			return nil, err
		}
		if !eligible {
			waiting = append(waiting, id)
		}
	}
	return waiting, nil
}

func allocateOwnerGrants(tx core.App, p dbx.Params, owner string, now time.Time, retention int64) error {
	// A running metered VM started without a compute guard. Give every
	// previously delivered metered deployment a new generation so the
	// runner installs the guard before executing its replacement.
	var started []string
	if err := tx.DB().NewQuery(`SELECT a.id FROM apps a JOIN placements p ON p.app=a.id
	JOIN drop_credit_executions e ON e.app=a.id AND e.deployment=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER)
	JOIN drop_credit_accounts c ON c.owner=a.owner WHERE a.owner={:owner} AND c.balance>0 AND e.offline_mode=0
	AND a.archived=0 AND a.desired_state!='stopped' AND p.moving_to=''
		AND a.id NOT IN (SELECT value FROM json_each({:deferred}))`).Bind(p).Column(&started); err != nil {
		return err
	}
	for _, id := range started {
		a, err := tx.FindRecordById("apps", id)
		if err != nil {
			return err
		}
		if err := bumpDeployment(tx, a); err != nil {
			return err
		}
		if a.GetString("desired_state") == "on-request" {
			a.Set("billing_deferred_seq", a.GetInt("deployment_seq"))
		}
		if err := tx.Save(a); err != nil {
			return err
		}
	}
	if _, err := tx.DB().NewQuery(`UPDATE drop_credit_executions AS e SET offline_mode=1
	WHERE offline_mode=-1 AND EXISTS(SELECT 1 FROM apps a JOIN placements p ON p.app=a.id
	JOIN drop_credit_accounts c ON c.owner=a.owner
	WHERE a.owner={:owner} AND c.balance>0 AND a.id=e.app
	AND e.deployment=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER)
	AND a.archived=0 AND a.desired_state!='stopped' AND p.moving_to=''
		AND a.id NOT IN (SELECT value FROM json_each({:deferred})))`).Bind(p).Execute(); err != nil {
		return err
	}
	if err := issueOwnerGrants(tx, owner, now, retention); err != nil {
		return err
	}
	return nil
}

// Older control planes offered S3 to metered Crew generations after funding.
// Give those generations a new ID so the runner reapplies local storage.
func repairMeteredCrewStorage(tx core.App, node string) error {
	if servicesOf(tx).CrewReplicaBucket == "" {
		return nil
	}
	p := dbx.Params{"node": node}
	var ids []string
	if err := tx.DB().NewQuery(`SELECT a.id FROM apps a JOIN placements p ON p.app=a.id
		JOIN drop_credit_accounts c ON c.owner=a.owner
		JOIN drop_credit_executions e ON e.app=a.id AND e.deployment=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER)
		WHERE p.node={:node} AND p.moving_to='' AND a.crew_enrollment<>'' AND a.archived=0 AND NOT a.deleting
		AND NOT a.required_s3 AND c.balance>0 AND e.offline_mode=0
		AND NOT EXISTS(SELECT 1 FROM drop_credit_local_deploy l WHERE l.app=a.id AND l.seq=a.deployment_seq)`).
		Bind(p).Column(&ids); err != nil {
		return err
	}
	for _, id := range ids {
		a, err := tx.FindRecordById("apps", id)
		if err != nil {
			return err
		}
		if err := bumpDeployment(tx, a); err != nil {
			return err
		}
		if a.GetString("desired_state") == "on-request" {
			a.Set("billing_deferred_seq", a.GetInt("deployment_seq"))
		}
		if err := tx.Save(a); err != nil {
			return err
		}
	}
	return waitExec(tx, `INSERT INTO drop_credit_local_deploy(app,seq)
		SELECT a.id,a.deployment_seq FROM apps a JOIN placements p ON p.app=a.id
		WHERE p.node={:node} AND p.moving_to='' AND a.crew_enrollment<>'' AND a.current_release<>'' AND NOT a.required_s3
		AND NOT EXISTS(SELECT 1 FROM drop_credit_local_deploy l WHERE l.app=a.id AND l.seq=a.deployment_seq)
		ON CONFLICT(app) DO UPDATE SET seq=excluded.seq`, p)
}

func markMeteredDeliveries(tx core.App, node string) error {
	_, err := tx.DB().NewQuery(`UPDATE drop_credit_executions AS e SET offline_mode=0 WHERE offline_mode=-1 AND EXISTS(
	SELECT 1 FROM apps a JOIN placements p ON p.app=a.id WHERE a.id=e.app AND p.node={:n}
	AND e.deployment=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER))`).Bind(dbx.Params{"n": node}).Execute()
	return err
}

func attachDeploymentGrant(app core.App, bare, node, epoch string, d *dropapi.DesiredApp) error {
	var mode int
	params := dbx.Params{"a": bare, "d": d.DeploymentID, "n": node, "e": epoch}
	err := app.DB().NewQuery("SELECT offline_mode FROM drop_credit_executions WHERE app={:a} AND deployment={:d}").Bind(params).Row(&mode)
	if errors.Is(err, sql.ErrNoRows) || err == nil && mode != 1 {
		return nil
	}
	if err != nil {
		return err
	}
	if !dropapi.GrantIDPattern.MatchString(epoch) {
		d.DesiredState = "stopped"
		d.DeferUntilRequest = false
		return nil
	}
	d.OfflineBudgeted = true
	var body string
	err = app.DB().NewQuery("SELECT body FROM drop_offline_grants WHERE app={:a} AND node={:n} AND deployment={:d} AND epoch={:e} AND closed=0").Bind(params).Row(&body)
	if errors.Is(err, sql.ErrNoRows) {
		d.DesiredState = "stopped"
		d.DeferUntilRequest = false
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(body), &d.Grant)
}

func offlineGeneration(app core.App, bare, deployment string) (bool, error) {
	var managed bool
	err := app.DB().NewQuery("SELECT EXISTS(SELECT 1 FROM drop_credit_executions WHERE app={:a} AND deployment={:d} AND offline_mode=1)").Bind(dbx.Params{"a": bare, "d": deployment}).Row(&managed)
	return managed, err
}
