// Replica retention and all irreversible decisions belong to the control plane.
package dropserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/mail"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/mailer"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/usage"
)

func retentionBlocked(app core.App, id string) (bool, error) {
	var blocked bool
	err := app.DB().NewQuery("SELECT EXISTS(SELECT 1 FROM drop_retention WHERE app={:a} AND state!='funded')").Bind(dbx.Params{"a": id}).Row(&blocked)
	return blocked, err
}

func runRetention(ctx context.Context, app core.App) {
	s := servicesOf(app)
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if err := maintainRetention(ctx, app, s, time.Now().UTC()); err != nil && ctx.Err() == nil {
			app.Logger().Error("Replica retention maintenance failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func maintainRetention(ctx context.Context, app core.App, s Services, now time.Time) error {
	if err := releasePlatformHolds(app, now); err != nil {
		return err
	}
	if s.RetentionGrace <= 0 || s.OfflineRetentionDays != 7 || s.Replica == nil || s.CrewReplicaBucket == "" || s.CrewReplicaBucket != s.UsageConfig.ReplicaBucket {
		return nil
	}
	// Only a genuinely issued node grant starts this policy for an enrolled app.
	err := waitExec(app, `INSERT OR IGNORE INTO drop_retention(app,owner,bucket,due)
 SELECT g.app,g.owner,{:bucket},MIN(g.ends)+604800 FROM drop_offline_grants g
 JOIN drop_export_enrollment e ON e.app=g.app AND e.owner=g.owner JOIN apps a ON a.id=g.app AND a.owner=g.owner
 WHERE g.node!='retention' AND g.platform_funded=0 AND g.s3_cap>0 GROUP BY g.app,g.owner`, dbx.Params{"bucket": s.CrewReplicaBucket})
	if err != nil {
		return err
	}
	var ids []string
	if err := app.DB().NewQuery("SELECT app FROM drop_retention WHERE bucket={:bucket} AND due<={:now} ORDER BY app").Bind(dbx.Params{"bucket": s.CrewReplicaBucket, "now": now.Unix()}).Column(&ids); err != nil {
		return err
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := maintainReplica(ctx, app, s, id, now)
		if err != nil {
			app.Logger().Error("App replica retention failed", "app", id, "error", err)
		}
	}
	return nil
}

type retentionRow struct {
	Owner     string
	State     string
	Deadline  int64
	Completed int64
	Due       int64
}

func maintainReplica(ctx context.Context, app core.App, s Services, id string, now time.Time) error {
	var cmd retentionCommand
	p := dbx.Params{"a": id, "now": now.Unix()}
	err := app.RunInTransaction(func(tx core.App) error {
		return decideRetention(tx, s, id, now, true, &cmd)
	})
	action, owner, nib, deadline := cmd.action, cmd.owner, cmd.nib, cmd.deadline
	if err != nil || action == "" {
		return err
	}
	if err = awaitReplica(ctx, app, "retention "+action); err != nil {
		return err
	}
	switch action {
	case "notify":
		user, err := app.FindRecordById("users", owner)
		if err != nil {
			return err
		}
		from := app.Settings().Meta
		message := &mailer.Message{From: mail.Address{Name: from.SenderName, Address: from.SenderAddress}, To: []mail.Address{{Address: user.Email()}}, Subject: "Drop replica storage needs credits", Text: fmt.Sprintf("S3 reads and writes for app %s are suspended. Seven days of retention require %.6f S3 credits. This app currently has %.6f available for renewal. Add enough credits before %s UTC. After that deadline Drop can permanently delete the app's S3 replicas, including older versions. Compute is billed separately.", nib, float64(cmd.quote)/1e6, float64(cmd.available)/1e6, time.Unix(deadline, 0).UTC().Format("2006-01-02 15:04:05"))}
		if err = app.NewMailClient().Send(message); err != nil {
			return err
		}
		p["deadline"] = deadline
		return waitExec(app, "UPDATE drop_retention SET state='grace',deadline={:deadline} WHERE app={:a} AND state='notice'", p)
	case "delete":
		purger, ok := s.Releases.(awsx.AppPurger)
		if !ok {
			return fmt.Errorf("replica deletion unavailable")
		}
		call, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if err = purger.PurgeReplica(call, s.CrewReplicaBucket, nib); err != nil {
			return err
		}
		return waitExec(app, "UPDATE drop_retention SET state='deleted',completed={:now} WHERE app={:a} AND state='deleting'", p)
	}
	return nil
}

type retentionCommand struct {
	action, owner, nib string
	deadline           int64
	quote, available   int64
}

// Grant issuance invokes the same funding decision before distributing the
// wallet. Only the maintenance worker can commit a deletion order.
func decideRetention(tx core.App, s Services, id string, now time.Time, allowDelete bool, cmd *retentionCommand) error {
	p := dbx.Params{"a": id, "b": s.CrewReplicaBucket, "now": now.Unix()}
	var r retentionRow
	err := tx.DB().NewQuery(`SELECT r.owner,r.state,r.deadline,r.completed,r.due FROM drop_retention r JOIN apps a ON a.id=r.app AND a.owner=r.owner
   WHERE r.app={:a} AND r.bucket={:b} AND NOT a.deleting AND NOT a.archived`).Bind(p).One(&r)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.Due > now.Unix() {
		return nil
	}
	owner := r.Owner
	cmd.owner = owner
	a, err := tx.FindRecordById("apps", id)
	if err != nil {
		return err
	}
	nib := a.GetString("nib_app_id")
	cmd.nib = nib
	if nib != "d-"+id {
		return fmt.Errorf("unexpected replica identity")
	}
	// During a platform-funded interval no customer renewal or purge is due.
	day := now.UTC().Truncate(24 * time.Hour)
	sponsored, err := platformFundsGrant(tx, id, owner, day)
	if err != nil {
		return err
	}
	if sponsored {
		if r.State == "notice" || r.State == "grace" {
			// Sponsorship cancels a customer renewal that has not reached a
			// committed delete order. Old fences cannot survive a resumed grant.
			if err := waitExec(tx, "UPDATE drop_retention SET state='funded',deadline=0 WHERE app={:a}", p); err != nil {
				return err
			}
			if err := waitExec(tx, "DELETE FROM drop_retention_fences WHERE app={:a}", p); err != nil {
				return err
			}
			return syncDesiredSeqs(tx)
		}
		return nil
	}
	if r.State == "deleting" {
		ready, err := retentionBillingEvidence(tx, s.CrewReplicaBucket, id, day)
		if err == nil && ready {
			cmd.action = "delete"
		}
		return err
	}
	wallet, err := balanceOf(tx, owner)
	if err != nil {
		return err
	}
	if r.State == "deleted" {
		if wallet.Balance <= wallet.Reserved {
			return nil
		}
		p["due"] = now.UTC().Truncate(24*time.Hour).AddDate(0, 0, 7).Unix()
		if err := waitExec(tx, "UPDATE drop_retention SET state='funded',due={:due},deadline=0 WHERE app={:a}", p); err != nil {
			return err
		}
		return syncDesiredSeqs(tx)
	}
	price, err := creditSettings(tx)
	if err != nil {
		return err
	}
	amount, known, err := retentionQuote(tx, s.CrewReplicaBucket, id, now, r.Completed, price)
	if err != nil || !known {
		return err
	}
	available, err := renewalShare(tx, id, owner, now, wallet)
	if err != nil {
		return err
	}
	if amount == 0 || (wallet.Pending == 0 && available >= amount) {
		start := now.UTC().Truncate(24 * time.Hour)
		if amount > 0 {
			if err = reserveRetention(tx, id, owner, start, price, amount); err != nil {
				return err
			}
		}
		p["due"] = start.AddDate(0, 0, 7).Unix()
		if err = waitExec(tx, "UPDATE drop_retention SET state='funded',deadline=0,due={:due} WHERE app={:a}", p); err != nil {
			return err
		}
		if r.State != "funded" {
			if err = waitExec(tx, "DELETE FROM drop_retention_fences WHERE app={:a}", p); err != nil {
				return err
			}
			return syncDesiredSeqs(tx)
		}
		return nil
	}
	// Never translate missing daily reports or temporarily reserved collateral
	// into a notice or purge order. Top-ups above can still resume access.
	ready, err := retentionBillingEvidence(tx, s.CrewReplicaBucket, id, day)
	if err != nil || !ready || wallet.Pending != 0 {
		return err
	}
	// Delayed provider settlement may return enough collateral to renew.
	// Do not equate a temporarily reserved balance with confirmed exhaustion.
	var unresolved int64
	err = tx.DB().NewQuery(`SELECT coalesce(sum((CASE WHEN closed=0 THEN s3_cap ELSE s3_spent END)-s3_charged),0) FROM drop_offline_grants
         WHERE owner={:o} AND settled=0`).Bind(dbx.Params{"o": owner}).Row(&unresolved)
	if err != nil {
		return err
	}
	if unresolved > 0 {
		potential := wallet
		potential.Reserved -= unresolved
		recoverable, err := renewalShare(tx, id, owner, now, potential)
		if err != nil {
			return err
		}
		if recoverable >= amount {
			return nil
		}
	}
	if r.State == "funded" {
		// Freeze the last possible write window from any previously issued authority.
		var safe int64
		err := tx.DB().NewQuery(`SELECT coalesce(max(ends+86400*json_extract(body,'$.retentionDays')),0) FROM drop_offline_grants WHERE app={:a} AND s3_cap>0`).Bind(p).Row(&safe)
		if err != nil {
			return err
		}
		if err = waitExec(tx, `INSERT OR IGNORE INTO drop_retention_fences SELECT app,id FROM drop_offline_grants WHERE app={:a} AND closed=0 AND s3_cap>0`, p); err != nil {
			return err
		}
		p["safe"] = safe
		if err = waitExec(tx, "UPDATE drop_retention SET state='notice',deadline={:safe} WHERE app={:a}", p); err != nil {
			return err
		}
		if err = syncDesiredSeqs(tx); err != nil {
			return err
		}
		r.State = "notice"
		r.Deadline = safe
	}
	if r.State == "notice" {
		cmd.quote, cmd.available = amount, available
		cmd.action = "notify"
		cmd.deadline = max(r.Deadline, now.Add(s.RetentionGrace).Add(time.Second-time.Nanosecond).Unix())
		return nil
	}
	if allowDelete && r.State == "grace" && now.Unix() >= r.Deadline && wallet.Pending == 0 {
		// A disconnected grant can still have an outstanding write.
		var unsafe bool
		if err := tx.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM drop_retention_fences f JOIN drop_offline_grants g ON g.id=f.grant_id WHERE f.app={:a} AND NOT g.closed)`).Bind(p).Row(&unsafe); err != nil {
			return err
		}
		if unsafe {
			return nil
		}
		// This transaction orders deletion. Top-ups before commit take precedence.
		if err := waitExec(tx, "UPDATE drop_retention SET state='deleting' WHERE app={:a}", p); err != nil {
			return err
		}
		cmd.action = "delete"
	}
	return nil
}

// The most recently completed UTC day must cover this app in both reports.
func retentionBillingEvidence(tx core.App, bucket, id string, day time.Time) (bool, error) {
	var evidence bool
	err := tx.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM drop_daily_prefix_costs r
 JOIN drop_daily_exports e USING(bucket,day) WHERE r.bucket={:b} AND r.prefix='d-'||{:a} AND r.day={:day} AND r.has_lens=1 AND r.has_cur=1)`).
		Bind(dbx.Params{"a": id, "b": bucket, "day": day.AddDate(0, 0, -1).Format(time.DateOnly)}).Row(&evidence)
	return evidence, err
}

func retentionQuote(tx core.App, bucket, id string, now time.Time, completed int64, price dropapi.CreditSettings) (int64, bool, error) {
	p := dbx.Params{"a": id, "b": bucket}
	// Only recent complete inventory can justify a renewal or an unfunded decision.
	var stored usage.Stored
	var day string
	err := tx.DB().NewQuery(`SELECT day,current_bytes,noncurrent_bytes FROM drop_retention_inventory WHERE bucket={:b} AND app={:a}`).Bind(p).Row(&day, &stored.CurrentBytes, &stored.NoncurrentBytes)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	observed, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return 0, false, err
	}
	if observed.After(now) || now.Sub(observed) > 72*time.Hour || observed.Unix() < completed {
		return 0, false, nil
	}
	cost := dropapi.StorageCost(usage.Counts{}, stored, 28, price)
	cost.Mul(cost, big.NewRat(7, 1))
	ceil := new(big.Int).Sub(cost.Denom(), big.NewInt(1))
	ceil.Add(ceil, cost.Num()).Quo(ceil, cost.Denom())
	if !ceil.IsInt64() {
		return 0, false, fmt.Errorf("retention quote out of range")
	}
	return ceil.Int64(), true, nil
}

func renewalShare(tx core.App, id, owner string, now time.Time, wallet creditAccount) (int64, error) {
	// Share new S3 collateral by the account's recorded billing units.
	var roster []struct {
		App   string
		Units int
	}
	err := tx.DB().NewQuery(`SELECT e.app,max(1,coalesce(x.units,1)) units FROM drop_export_enrollment e JOIN apps a ON a.id=e.app AND a.owner=e.owner
   LEFT JOIN drop_credit_executions x ON x.app=a.id AND x.deployment=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER)
   WHERE e.owner={:o} AND NOT a.archived AND NOT a.deleting`).Bind(dbx.Params{"o": owner}).All(&roster)
	if err != nil {
		return 0, err
	}
	weights := map[string]int{}
	for _, v := range roster {
		weights[v.App] = v.Units
	}

	// Put today's central holds back in the allocation basis. The first
	// app's renewal must not reduce a peer's proportional share.
	var todays, own int64
	err = tx.DB().NewQuery(`SELECT coalesce(sum(s3_spent-s3_charged),0),coalesce(sum(CASE WHEN app={:a} THEN s3_spent-s3_charged ELSE 0 END),0) FROM drop_offline_grants
 WHERE owner={:o} AND node='retention' AND settled=0 AND starts={:day}`).Bind(dbx.Params{"a": id, "o": owner, "day": now.UTC().Truncate(24 * time.Hour).Unix()}).Row(&todays, &own)
	if err != nil {
		return 0, err
	}
	free := max(0, wallet.Balance-wallet.Reserved)
	share := allocateOfflineGrants(free+todays, weights)[id][1]
	return min(free, max(0, share-own)), nil
}
func reserveRetention(tx core.App, id, owner string, start time.Time, price dropapi.CreditSettings, amount int64) error {
	body, err := json.Marshal(map[string]any{"retentionDays": 6, "pricing": price})
	if err != nil {
		return err
	}
	// A closed, storage-only hold reconciles through the ordinary daily exporter.
	params := dbx.Params{"a": id, "o": owner, "d": start.Unix(), "q": amount, "body": string(body)}
	if err = waitExec(tx, `INSERT INTO drop_offline_grants(id,owner,app,node,deployment,epoch,starts,ends,compute_cap,s3_cap,s3_spent,closed,body)
       VALUES(lower(hex(randomblob(16))),{:o},{:a},'retention','retention','control',{:d},{:d}+86400,0,{:q},{:q},1,{:body})`, params); err != nil {
		return err
	}
	return nil
}

func renewDueRetention(tx core.App, owner string, now time.Time) error {
	s := servicesOf(tx)
	if s.RetentionGrace > 0 && s.Replica != nil && s.CrewReplicaBucket != "" && s.CrewReplicaBucket == s.UsageConfig.ReplicaBucket {
		var due []string
		if err := tx.DB().NewQuery("SELECT app FROM drop_retention WHERE owner={:o} AND due<={:now} ORDER BY app").Bind(dbx.Params{"o": owner, "now": now.Unix()}).Column(&due); err != nil {
			return err
		}
		for _, id := range due {
			if err := decideRetention(tx, s, id, now, false, &retentionCommand{}); err != nil {
				return err
			}
		}
	}
	return nil
}

// Keep the origin of the quote with the measurement. An inventory from a
// different bucket, or an older delivery, cannot authorize data removal.
func recordRetentionInventory(tx core.App, bucket, id, day string, stored usage.Stored) error {
	return waitExec(tx, `INSERT INTO drop_retention_inventory VALUES({:b},{:a},{:day},{:current},{:older})
 ON CONFLICT(bucket,app) DO UPDATE SET day=excluded.day,current_bytes=excluded.current_bytes,noncurrent_bytes=excluded.noncurrent_bytes
 WHERE excluded.day>=drop_retention_inventory.day`, dbx.Params{"b": bucket, "a": id, "day": day, "current": stored.CurrentBytes, "older": stored.NoncurrentBytes})
}
