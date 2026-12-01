package dropserver

import (
	"fmt"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const microcredits int64 = 1_000_000

func init() {
	register("credits.accounts", creditsAccounts)
	register("credits.get", creditsGet)
	register("credits.buy", creditsBuy)
	register("credits.adjust", creditsAdjust)
	register("credits.configure", creditsConfigure)
}

func creditSettings(app core.App) (dropapi.CreditSettings, error) {
	var s dropapi.CreditSettings
	err := app.DB().NewQuery("SELECT euro_micros_per_credit,pack,cap,starting,markup_ppm,eur_per_usd_ppm FROM drop_credit_settings WHERE id=1").One(&s)
	return s, err
}

type creditAccount struct {
	Pending  int64 `db:"pending" json:"pending_compute_seconds"`
	ResetAt  int64 `db:"reset_at" json:"-"`
	Reserved int64 `db:"reserved" json:"reserved"`
	FundedAt int64 `db:"funded_at" json:"-"`
	Balance  int64 `db:"balance" json:"balance"`
	Paid     bool  `db:"paid" json:"paid"`
	Trial    int64 `db:"trial_seconds" json:"trial_seconds"`
}

// creditReservedSQL is correlated to the account in the outer query.
const creditReservedSQL = `COALESCE((SELECT SUM((CASE WHEN closed=0 THEN compute_cap-compute_spent ELSE 0 END)
	+ (CASE WHEN settled=0 THEN (CASE WHEN closed=1 THEN s3_spent ELSE s3_cap END)-s3_charged ELSE 0 END)) FROM drop_offline_grants WHERE owner=drop_credit_accounts.owner AND settled=0),0)`

func balanceOf(app core.App, owner string) (creditAccount, error) {
	var a creditAccount
	err := app.DB().NewQuery(`SELECT balance,paid,trial_seconds,funded_at,
	COALESCE((SELECT SUM(seconds) FROM drop_credit_pending_compute WHERE owner={:o}),0) AS pending,
	COALESCE((SELECT at FROM drop_credit_resets WHERE owner={:o}),0) AS reset_at,
	` + creditReservedSQL + ` AS reserved FROM drop_credit_accounts WHERE owner={:o}`).Bind(dbx.Params{"o": owner}).One(&a)
	return a, err
}

type creditEntry struct {
	ID      int64  `db:"id" json:"id"`
	Kind    string `db:"kind" json:"kind"`
	Delta   int64  `db:"delta" json:"delta"`
	App     string `db:"app" json:"app"`
	Created int64  `db:"created" json:"created"`
}
type creditApp struct {
	RetentionState    string `db:"retention_state" json:"retention_state,omitempty"`
	RetentionDeadline int64  `db:"retention_deadline" json:"retention_deadline,omitzero"`
	ID                string `db:"id" json:"id"`
	Name              string `db:"name" json:"name"`
	Rate              int64  `db:"rate" json:"rate"`
	Compute           int64  `db:"compute" json:"compute"`
	S3                int64  `db:"s3" json:"s3"`
	Backup            int64  `db:"backup_storage" json:"backup_storage"`
}

func creditsGet(c *Ctx, in *dropapi.CreditViewInput) (any, error) {
	owner := in.Account
	if owner == "" {
		owner = c.Auth.Id
	}
	if owner != c.Auth.Id && !c.Admin {
		return nil, NotFound("Account")
	}
	if account, err := c.App.FindRecordById("users", owner); err != nil || hostedAdmin(c.App, account) {
		return nil, NotFound("Account")
	}
	state, err := balanceOf(c.App, owner)
	if err != nil {
		return nil, err
	}
	s, err := creditSettings(c.App)
	if err != nil {
		return nil, err
	}
	entries := []creditEntry{}
	limit := in.Limit
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 100 {
		return nil, Invalid("limit", "Choose between 1 and 100 entries.")
	}
	params := dbx.Params{"o": owner, "before": in.Before, "self": owner == c.Auth.Id,
		"kind": in.Kind, "q": strings.TrimSpace(strings.ToLower(in.Query)), "limit": limit + 1}
	err = c.App.DB().NewQuery(`WITH visible AS (SELECT id,kind,delta,
 CASE WHEN {:self} OR (NOT EXISTS(SELECT 1 FROM apps a WHERE a.id=l.app AND a.developer_private=1)
 AND NOT EXISTS(SELECT 1 FROM drop_app_deletions d WHERE d.app=l.app AND d.developer_private=1)) THEN l.app ELSE '' END AS app,
 created FROM drop_credit_ledger l WHERE owner={:o} AND ({:before}=0 OR id<{:before}) AND ({:kind}='' OR kind={:kind}))
 SELECT v.* FROM visible v LEFT JOIN apps a ON a.id=v.app
 WHERE {:q}='' OR instr(lower(v.app),{:q})>0 OR instr(lower(a.name),{:q})>0 OR instr(lower(a.slug),{:q})>0 OR instr(lower(v.kind),{:q})>0
 OR instr(CASE v.kind WHEN 's3' THEN 'storage' WHEN 'backup_storage' THEN 'backup storage' WHEN 'compute' THEN 'app runtime' ELSE '' END,{:q})>0
 ORDER BY v.id DESC LIMIT {:limit}`).Bind(params).All(&entries)
	if err != nil {
		return nil, err
	}
	hasMore := len(entries) > limit
	if hasMore {
		entries = entries[:limit]
	}
	apps := []creditApp{}
	err = c.App.DB().NewQuery(`SELECT a.id,a.name,coalesce(r.state,'') retention_state,CASE WHEN r.state='grace' THEN r.deadline ELSE 0 END retention_deadline,
 CASE WHEN m.awake=1 AND a.archived=0 AND a.desired_state<>'stopped' THEN m.units ELSE 0 END AS rate,
 COALESCE(-SUM(CASE WHEN l.kind='compute' THEN l.delta END),0) AS compute,
 COALESCE(-SUM(CASE WHEN l.kind='s3' THEN l.delta END),0) AS s3,
 COALESCE(-SUM(CASE WHEN l.kind='backup_storage' THEN l.delta END),0) AS backup_storage
 FROM apps a LEFT JOIN drop_retention r ON r.app=a.id AND r.owner=a.owner LEFT JOIN placements p ON p.app=a.id LEFT JOIN drop_credit_meter m ON m.app=a.id AND m.node=p.node AND m.deployment=a.nib_app_id||'-dep-'||CAST(a.deployment_seq AS INTEGER) LEFT JOIN drop_credit_ledger l ON l.app=a.id AND l.owner=a.owner
 WHERE a.owner={:o} AND ({:self} OR a.developer_private=0) GROUP BY a.id ORDER BY a.name,a.id`).Bind(dbx.Params{"o": owner, "self": owner == c.Auth.Id}).All(&apps)
	if err != nil {
		return nil, err
	}
	return map[string]any{"account": owner, "state": state, "settings": s, "entries": entries, "apps": apps, "has_more": hasMore}, nil
}
func creditsConfigure(c *Ctx, s *dropapi.CreditSettings) (any, error) {
	if s.Pack < 1 || s.Pack > s.Cap || s.Cap > 1_000_000 || s.Starting < 0 || s.Starting > s.Cap || s.EuroMicrosPerCredit < 1 || s.EuroMicrosPerCredit > 1_000_000 || s.MarkupPPM < 1 || s.MarkupPPM > 10_000_000 || s.EURPerUSDPPM < 1 || s.EURPerUSDPPM > 10_000_000 {
		return nil, Invalid("settings", "Choose positive credit values and a pack and initial grant within the cap.")
	}
	_, err := c.App.DB().Update("drop_credit_settings", dbx.Params{"pack": s.Pack, "cap": s.Cap, "starting": s.Starting, "markup_ppm": s.MarkupPPM, "eur_per_usd_ppm": s.EURPerUSDPPM, "euro_micros_per_credit": s.EuroMicrosPerCredit}, dbx.HashExp{"id": 1}).Execute()
	return s, err
}
func creditsBuy(c *Ctx, _ *dropapi.MeInput) (any, error) {
	s, err := creditSettings(c.App)
	if err != nil {
		return nil, err
	}
	return creditChange(c, c.Auth.Id, "purchase", s.Pack*microcredits, s.Cap*microcredits)
}
func creditsAdjust(c *Ctx, in *dropapi.CreditAdjustment) (any, error) {
	if account, err := c.App.FindRecordById("users", in.Account); err != nil || hostedAdmin(c.App, account) {
		return nil, NotFound("Account")
	}
	s, err := creditSettings(c.App)
	if err != nil {
		return nil, err
	}
	delta := in.Microcredits
	if target := in.TargetMicrocredits; target != nil {
		if delta != 0 || *target < 0 || *target > s.Cap*microcredits {
			return nil, Invalid("target_microcredits", "Choose a balance between zero and the credit cap.")
		}
		state, err := balanceOf(c.App, in.Account)
		if err != nil {
			return nil, err
		}
		delta = *target - state.Balance
	}
	return creditChange(c, in.Account, "adjustment", delta, s.Cap*microcredits)
}
func creditChange(c *Ctx, owner, kind string, delta, cap int64) (any, error) {
	if c.creditKey == "" {
		return nil, Invalid("idempotency_key", "Supply a unique idempotency key for this transaction.")
	}
	state, err := balanceOf(c.App, owner)
	if err != nil {
		return nil, err
	}
	var found int
	if err := c.App.DB().NewQuery("SELECT COUNT(*) FROM drop_credit_ledger WHERE source={:s}").Bind(dbx.Params{"s": c.creditKey}).Row(&found); err != nil {
		return nil, err
	}
	if found > 0 {
		return nil, Conflict(dropapi.CodeIdempotencyConflict, "This credit transaction was already applied.")
	}
	if delta == 0 || delta < -(state.Balance-state.Reserved) {
		return nil, Invalid("microcredits", "The adjustment must change the balance and leave it at or above zero.")
	}
	if delta > 0 && delta > cap-state.Balance {
		return nil, Conflict("credit_cap", fmt.Sprintf("This transaction would exceed the balance cap of %d credits.", cap/microcredits))
	}
	if err := appendCredit(c.App, owner, "", kind, c.creditKey, delta); err != nil {
		return nil, err
	}
	if kind == "purchase" {
		if _, err := c.App.DB().NewQuery("INSERT INTO drop_credit_resets(owner,at) VALUES({:o},{:at}) ON CONFLICT(owner) DO UPDATE SET at=excluded.at").Bind(dbx.Params{"o": owner, "at": agentStateOf(c.App).clock().Unix()}).Execute(); err != nil {
			return nil, err
		}
		if _, err := c.App.DB().Update("drop_credit_accounts", dbx.Params{"trial_seconds": 0}, dbx.HashExp{"owner": owner}).Execute(); err != nil {
			return nil, err
		}
	}
	if state.Balance == 0 && delta > 0 {
		// Only a zero-to-funded transition cuts off previously unfunded time.
		_, err := c.App.DB().Update("drop_credit_accounts", dbx.Params{"funded_at": agentStateOf(c.App).clock().Unix()}, dbx.HashExp{"owner": owner}).Execute()
		if err != nil {
			return nil, err
		}
	}
	if err := settleWalletChange(c.App, owner, state); err != nil {
		return nil, err
	}
	if delta > 0 {
		if err := renewDueRetention(c.App, owner, agentStateOf(c.App).clock().UTC()); err != nil {
			return nil, err
		}
	}
	c.Event(Event{SubjectUser: owner, Detail: map[string]any{"microcredits": delta}})
	return balanceOf(c.App, owner)
}
func appendCredit(tx core.App, owner, app, kind, source string, delta int64) error {
	_, err := tx.DB().Insert("drop_credit_ledger", dbx.Params{"owner": owner, "app": app, "kind": kind, "source": source, "delta": delta}).Execute()
	return err
}

func creditsAccounts(c *Ctx, in *dropapi.CreditAccountListInput) (any, error) {
	limit, offset, err := page(in.Limit, in.Offset)
	if err != nil {
		return nil, err
	}
	type summary struct {
		ID        string `db:"id" json:"id"`
		Email     string `db:"email" json:"email"`
		Balance   int64  `db:"balance" json:"balance"`
		Purchases int64  `db:"purchases" json:"purchases"`
	}
	rows := []summary{}
	query := strings.ToLower(strings.TrimSpace(in.Query))
	if len(query) > 254 {
		return nil, Invalid("query", "Search by email or account ID (up to 254 bytes).")
	}
	err = c.App.DB().NewQuery(`SELECT p.id,p.email,p.balance,COALESCE((SELECT sum(l.delta) FROM drop_credit_ledger l
	 WHERE l.owner=p.id AND l.kind='purchase'),0) AS purchases
	 FROM (SELECT u.id,u.email,c.balance FROM users u JOIN drop_credit_accounts c ON c.owner=u.id
	 WHERE u.role!='admin' AND ({:q}='' OR instr(lower(u.email),{:q})>0 OR instr(lower(u.id),{:q})>0)
	 ORDER BY u.email,u.id LIMIT {:l} OFFSET {:o}) p ORDER BY p.email,p.id`).Bind(dbx.Params{"l": limit + 1, "o": offset, "q": query}).All(&rows)
	if err != nil {
		return nil, err
	}
	return map[string]any{"accounts": rows[:min(limit, len(rows))], "has_more": len(rows) > limit}, nil
}

// NibRunner reapplies guest storage configuration on a new deployment.
// Preserve the release, data volume, address and the owner's desired state.
func changeStorageMode(tx core.App, owner string, funded bool) error {
	_, err := tx.DB().NewQuery(`UPDATE apps SET deployment_seq=deployment_seq+1,
		billing_deferred_seq=CASE WHEN {:funded} AND desired_state='on-request' THEN deployment_seq+1 ELSE 0 END
		WHERE owner={:o} AND current_release<>'' AND crew_enrollment<>'' AND archived=0`).Bind(dbx.Params{"o": owner, "funded": funded}).Execute()
	if err != nil {
		return err
	}
	return syncDesiredSeqs(tx)
}

func settleWalletChange(tx core.App, owner string, before creditAccount) error {
	if before.Pending > 0 {
		if err := settlePendingCompute(tx, owner); err != nil {
			return err
		}
	}
	after, err := balanceOf(tx, owner)
	if err != nil {
		return err
	}
	resume := creditBlocked(before) && !creditBlocked(after)
	storageChanged := (before.Balance == 0) != (after.Balance == 0)
	if resume {
		if err := resumeCreditHolds(tx, owner, storageChanged); err != nil {
			return err
		}
	}
	if storageChanged {
		if err := changeStorageMode(tx, owner, after.Balance > 0); err != nil {
			return err
		}
	} else if resume {
		if err := syncDesiredSeqs(tx); err != nil {
			return err
		}
	}
	if !creditBlocked(before) && creditBlocked(after) {
		return enforceCredits(tx, owner, after)
	}
	return nil
}

// releaseRetiredStorageHolds finishes the upgrade for wallets whose legacy S3
// holds delayed compute accounting. The migration recorded one entry per wallet.
// Removing that entry and settling deferred compute commit together.
func releaseRetiredStorageHolds(app core.App) error {
	const prefix = "retired-s3-hold:"
	return app.RunInTransaction(func(tx core.App) error {
		var holds []struct {
			Name string `db:"name"`
			Held int64  `db:"held"`
		}
		err := tx.DB().NewQuery("SELECT name,CAST(value AS INTEGER) AS held FROM drop_usage_state WHERE name GLOB 'retired-s3-hold:*'").All(&holds)
		if err != nil {
			return err
		}
		for _, h := range holds {
			owner := strings.TrimPrefix(h.Name, prefix)
			before, err := balanceOf(tx, owner)
			if err != nil {
				return err
			}
			before.Reserved += h.Held
			if err := settleWalletChange(tx, owner, before); err != nil {
				return err
			}
			if _, err := tx.DB().Delete("drop_usage_state", dbx.HashExp{"name": h.Name}).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
}
